package server

import (
	"net"
	"net/http"
	"strings"

	"github.com/jonhicks/kissmirror/internal/format"
)

// The routing of OCI spec §4: /v2/ to the oci repos, path aliases, and the
// listeners an oci repo may have of its own.

// routeOCI dispatches a request under /v2/ (§4.1). Rule 1: a first segment
// that names an enabled oci repo other than the default picks that repo,
// whose format is given /v2/ followed by the rest. Rule 2: anything else
// goes, as it came, to the default repo; with none configured it is a 404,
// like an unknown repo.
//
// The default repo is exempt from rule 1 because rule 2 already reaches it,
// and because its name may well be a namespace of its own upstream: the
// built-in default is called docker, and Docker Hub keeps docker/dockerfile,
// docker/buildx-bin and docker/compose under docker/. Under rule 1 those
// would lose their namespace, and a dockerd that uses the mirror would fall
// back to Docker Hub on the 404 without a word.
//
// A format sees one shape, /v2/<name>/..., whichever rule chose it: that is
// what lets dockerd's bare mirror form and every client that carries a repo
// prefix share one handler.
func (s *Server) routeOCI(w http.ResponseWriter, r *http.Request, rt routes) {
	rest := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/v2"), "/")
	first, after, _ := strings.Cut(rest, "/")
	if h := rt.oci[first]; h != nil && first != rt.defaultName {
		if !s.admitRepo(w, r, first, true) {
			return
		}
		dispatched(r)
		// The escaped form is dropped with the prefix: the format reads the
		// decoded path, and the name grammar refuses anything that needed
		// escaping. The prefix itself goes with the request, for the URLs
		// the format writes back to the client.
		h.ServeHTTP(w, format.WithPrefix(withPath(withoutCredentials(r), "/v2/"+after, ""), "/v2/"+first))
		return
	}
	if rt.defaultOCI != nil {
		// The probe is the listener's question, not the default repo's
		// (auth spec §6.3); everything else under rule 2 is the default
		// repo's content.
		if rest == "" {
			if !s.admitProbe(w, r, rt.ociNames) {
				return
			}
		} else if !s.admitRepo(w, r, rt.defaultName, true) {
			return
		}
		dispatched(r)
		rt.defaultOCI.ServeHTTP(w, withV2Slash(withoutCredentials(r)))
		return
	}
	http.NotFound(w, r)
}

// listenerRouter is the router of a repo's own listener (§4.4): the whole of
// /v2/ is that repo, with no rule 1, since Nexus's connector-port clients
// name images without any repo prefix; everything else, the reserved paths,
// the dashboard and the other repos included, is a 404.
func (s *Server) listenerRouter(repo string, h http.Handler) http.Handler {
	probe := []string{repo}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if p != "/v2" && !strings.HasPrefix(p, "/v2/") {
			http.NotFound(w, r)
			return
		}
		if p == "/v2" || p == "/v2/" {
			if !s.admitProbe(w, r, probe) {
				return
			}
		} else if !s.admitRepo(w, r, repo, true) {
			return
		}
		dispatched(r)
		h.ServeHTTP(w, withV2Slash(withoutCredentials(r)))
	})
}

// withV2Slash gives /v2 its trailing slash, which is the probe's path: a
// client that leaves it out is asking the same question.
func withV2Slash(r *http.Request) *http.Request {
	if r.URL.Path == "/v2" {
		return withPath(r, "/v2/", "")
	}
	return r
}

// pathAlias is one alias of §4.4: a URL prefix that stands for /<repo>.
type pathAlias struct {
	prefix, repo string
}

// alias returns the alias that covers p, whole segments only. The
// configuration has made sure that no alias is the prefix of another, so at
// most one matches.
func (rt routes) alias(p string) (pathAlias, bool) {
	for _, a := range rt.aliases {
		if p == a.prefix || strings.HasPrefix(p, a.prefix+"/") {
			return a, true
		}
	}
	return pathAlias{}, false
}

// rewrite replaces the alias by /<repo>, in the path and in its escaped
// form. An alias is made of characters that need no escaping, so the
// escaped form starts with it too.
func (a pathAlias) rewrite(r *http.Request) *http.Request {
	raw := ""
	if rp := r.URL.RawPath; rp != "" && strings.HasPrefix(rp, a.prefix) {
		raw = "/" + a.repo + strings.TrimPrefix(rp, a.prefix)
	}
	return withPath(r, "/"+a.repo+strings.TrimPrefix(r.URL.Path, a.prefix), raw)
}

// withPath returns a shallow copy of r with another path, the way
// http.StripPrefix makes one. rawPath is the escaped form, "" when the path
// stands for itself.
func withPath(r *http.Request, path, rawPath string) *http.Request {
	r2 := new(http.Request)
	*r2 = *r
	u := *r.URL
	u.Path, u.RawPath = path, rawPath
	r2.URL = &u
	return r2
}

// repoListener is the listener of one oci repo (§4.4).
type repoListener struct {
	repo, addr string
	handler    http.Handler
	srv        *http.Server
	ln         net.Listener
}

// RepoAddr is the bound address of a repo's own listener, empty when the
// repo has none or before Listen. It is what the log line at start prints,
// and how a test finds a port the kernel chose.
func (s *Server) RepoAddr(repo string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, rl := range s.repoListeners {
		if rl.repo == repo && rl.ln != nil {
			return rl.ln.Addr().String()
		}
	}
	return ""
}

// closeRepoListeners stops the repo listeners at once, dropping what they
// are serving: what a cancelled Serve and a failed public listener ask for.
func (s *Server) closeRepoListeners() {
	for _, rl := range s.repoListeners {
		rl.srv.Close()
	}
}
