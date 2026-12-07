// Package guides serves the integration guides of spec §11.7: how to point
// pip, uv, poetry, curl and the rest at this instance, generated with the
// instance's own URLs. The formats declare their guides as templates; this
// package renders them for a request, lists them, and lets the client matrix
// pull one snippet by identifier, rendered exactly as users see it.
package guides

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/zone33hq/kissmirror/internal/config"
)

// Data is what a guide is rendered with: the instance as the client sees it,
// and the repo the guide is for.
type Data struct {
	Host     string       // scheme://host[:port], no trailing slash
	Repo     *config.Repo // the repo the guide is for
	Insecure bool         // plain http: pip needs trusted-host, uv allow-insecure-host
	Pinned   bool         // the repo pins names to an internal upstream: lead with the single-index setup
	// DefaultRepo is the configuration's oci.default_repo, "" for none. The
	// oci guides need it: the default repo owns the bare /v2/<name> and is
	// never a prefix of a path (OCI spec §4.1), so a reference to it names
	// the host alone, where any other repo's names the repo.
	DefaultRepo string
	// Lookup finds another repo of the configuration by name, nil when it
	// has none; it is nil itself when the guide is rendered without a
	// configuration (a format's own tests), which a guide reads as "every
	// repo it may name is listed". The apt guides need it: the Debian and
	// Ubuntu guides point a system's security and ports lines at companion
	// repos that exist only when listed (defaults spec §8), and must leave a
	// line on its upstream rather than name a repo that answers 404.
	Lookup func(name string) *config.Repo
	// Token is the credential the "with a token" snippets carry (auth spec
	// §11): the secret itself on the token creation page, "" everywhere
	// else, where the snippets print the <TOKEN> placeholder.
	Token string
	// TunnelURL is the URL a client names as its HTTPS proxy, for a tunnel
	// repo's guides (tunnel spec §10): https:// when tls is set, else
	// http://, the host of Host and the port of tunnel.listen. "" when the
	// configuration has no tunnel listener, or the guide is rendered without
	// one (DataForHost has no configuration to read it from).
	TunnelURL string
}

// Snippet is one unit of a guide: something to copy, run by the client
// matrix under its identifier (spec §11.7 and §13.1).
type Snippet struct {
	ID    string // stable identifier, unique within a guide: "pip.conf", "uv.env", ...
	Title string
	Lang  string // "ini", "toml", "bash", "dockerfile", "yaml", "groovy": a hint for display
	Body  string // rendered for Data
}

// Guide is one rendered guide: one environment of one repo.
type Guide struct {
	Format   string // "pypi", "raw"
	Env      string // "pip", "uv", ...
	Title    string
	Purpose  string    // one line
	Snippets []Snippet // in the order to show them
	Check    string    // how to see that traffic goes through KissMirror
	Pitfalls []string
}

// Template renders a guide for one environment. A format ships one per
// environment it supports (spec §11.7).
type Template interface {
	Env() string
	Title() string
	Render(d Data) (Guide, error)
}

// RepoScoped is what a template implements when it applies to some repos of
// its format only: raw's upload guide is for hosted raw repos (Plan P ruling
// R18). A template without it applies to every repo of its format.
type RepoScoped interface {
	ForRepo(r *config.Repo) bool
}

// ErrNotForRepo is Render's answer for a scoped template and a repo it does
// not accept: the guide does not exist for that repo.
var ErrNotForRepo = errors.New("guides: that guide is not for this repo")

// applies reports whether t is a guide of repo; a nil repo (a guide rendered
// without one) is accepted, as every repo was before scoping.
func applies(t Template, repo *config.Repo) bool {
	s, ok := t.(RepoScoped)
	return !ok || repo == nil || s.ForRepo(repo)
}

// Entry is one line of the guides index.
type Entry struct {
	Repo, Format, Env, Title string
}

// Registry holds the templates of every format.
type Registry struct {
	mu    sync.RWMutex
	byFmt map[string][]Template
}

func New() *Registry { return &Registry{byFmt: map[string][]Template{}} }

// Add registers a template for a format. Registering an environment twice
// for one format is a programming error.
func (r *Registry) Add(format string, t Template) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, have := range r.byFmt[format] {
		if have.Env() == t.Env() {
			panic(fmt.Sprintf("guides: %s/%s registered twice", format, t.Env()))
		}
	}
	r.byFmt[format] = append(r.byFmt[format], t)
}

// Envs lists the environments of a format, in registration order, scoped
// ones included: what the client matrix walks. What one repo offers is
// RepoEnvs.
func (r *Registry) Envs(format string) []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, 0, len(r.byFmt[format]))
	for _, t := range r.byFmt[format] {
		out = append(out, t.Env())
	}
	return out
}

// RepoEnvs lists the environments of a repo, in registration order: those
// of its format that apply to it.
func (r *Registry) RepoEnvs(repo *config.Repo) []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, 0, len(r.byFmt[repo.Format]))
	for _, t := range r.byFmt[repo.Format] {
		if applies(t, repo) {
			out = append(out, t.Env())
		}
	}
	return out
}

// Render renders the guide of one environment of a format for d.Repo. A
// scoped template that does not apply to d.Repo is ErrNotForRepo.
func (r *Registry) Render(format, env string, d Data) (Guide, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, t := range r.byFmt[format] {
		if t.Env() == env {
			if !applies(t, d.Repo) {
				return Guide{}, fmt.Errorf("%w: %s/%s, %s", ErrNotForRepo, format, env, d.Repo.Name)
			}
			g, err := t.Render(d)
			if err != nil {
				return Guide{}, fmt.Errorf("guides: %s/%s: %w", format, env, err)
			}
			g.Format, g.Env, g.Title = format, env, t.Title()
			return g, nil
		}
	}
	return Guide{}, fmt.Errorf("guides: no guide %s/%s", format, env)
}

// Snippet renders one snippet of one guide of a repo, by identifier: what the
// client matrix runs.
func (r *Registry) Snippet(env, id string, d Data) (Snippet, error) {
	if d.Repo == nil {
		return Snippet{}, fmt.Errorf("guides: no repo")
	}
	g, err := r.Render(d.Repo.Format, env, d)
	if err != nil {
		return Snippet{}, err
	}
	for _, s := range g.Snippets {
		if s.ID == id {
			return s, nil
		}
	}
	return Snippet{}, fmt.Errorf("guides: %s/%s has no snippet %q", d.Repo.Format, env, id)
}

// List is the guides index: every environment of every enabled repo that
// applies to it, by repo name then registration order.
func (r *Registry) List(cfg *config.Config) []Entry {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var out []Entry
	for _, repo := range cfg.Repos {
		for _, t := range r.byFmt[repo.Format] {
			if !applies(t, repo) {
				continue
			}
			out = append(out, Entry{Repo: repo.Name, Format: repo.Format, Env: t.Env(), Title: t.Title()})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Repo < out[j].Repo })
	return out
}

// forwardedHostRE is what a reverse proxy may legitimately put in
// X-Forwarded-Host: a host name or an IP literal, with an optional port.
// Letters, digits, ".", "-", ":", "[" and "]" and nothing else — no space, no
// ";", no "/", no quote — so that a junk header can never turn a guide's
// `trusted-host` line or its URLs into something else. Anything the pattern
// refuses falls back to the request's own Host, as X-Forwarded-Proto already
// falls back to http/https.
var forwardedHostRE = regexp.MustCompile(`^[A-Za-z0-9.\-:\[\]]{1,255}$`)

// Trusted reports whether the connection's own address — the request's
// RemoteAddr, with or without its port — is a reverse proxy whose
// X-Forwarded-* headers may be believed. config.Config.TrustsProxy is the
// implementation the server and this package pass around; a nil Trusted
// trusts nobody, which is the default of spec §11.5.
type Trusted func(remote string) bool

// HostFrom is the instance as the client sees it: the request's Host, or
// what a reverse proxy in front says (X-Forwarded-Host, X-Forwarded-Proto).
//
// The headers decide only when the connection came from a trusted proxy
// (`trusted_proxies`). The listener is anonymous, so from anyone else they
// are a stranger's opinion about what URLs this instance should tell users
// to configure — a copy-and-paste redirection of a whole organisation's
// installers. What a trusted proxy sends is still checked against what the
// headers are allowed to hold, because a proxy can pass a client's header on.
func HostFrom(r *http.Request, trusted Trusted) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	host := r.Host
	if trusted != nil && trusted(r.RemoteAddr) {
		if p := strings.ToLower(strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0])); p == "http" || p == "https" {
			scheme = p
		}
		if h := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Host"), ",")[0]); forwardedHostRE.MatchString(h) {
			host = h
		}
	}
	return scheme + "://" + host
}

// DataFor is the Data of a repo of cfg for a request.
func DataFor(r *http.Request, repo *config.Repo, cfg *config.Config, trusted Trusted) Data {
	return DataForConfig(HostFrom(r, trusted), repo, cfg)
}

// DataForConfig is DataForHost for a repo of cfg, with cfg's oci.default_repo
// and its repos to look the others up in: what the instance publishes, on the
// guides endpoint, on the dashboard and through `kissmirror client-config`.
func DataForConfig(host string, repo *config.Repo, cfg *config.Config) Data {
	d := DataForHost(host, repo, cfg.OCI.DefaultRepo)
	d.Lookup = cfg.Repo
	d.TunnelURL = TunnelURL(host, cfg)
	return d
}

// TunnelURL is the proxy URL of the tunnel listener for a client that reached
// the instance at host (tunnel spec §5.2, §10). The scheme is the listener's,
// which shares the instance's tls; the host is the one the client already
// uses, because tunnel.listen is often ":3128", which is no address to paste;
// the port is tunnel.listen's.
func TunnelURL(host string, cfg *config.Config) string {
	if cfg.Tunnel.Listen == "" {
		return ""
	}
	_, port, err := net.SplitHostPort(cfg.Tunnel.Listen)
	if err != nil || port == "" {
		return ""
	}
	u, err := url.Parse(host)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	scheme := "http"
	if cfg.TLS.Enabled() {
		scheme = "https"
	}
	return scheme + "://" + net.JoinHostPort(u.Hostname(), port)
}

// DataForHost is DataFor without a request: what `kissmirror client-config`
// and the dashboard render with, where the host comes from --host, from
// `listen` or from the page's request.
func DataForHost(host string, repo *config.Repo, defaultRepo string) Data {
	host = strings.TrimSuffix(host, "/")
	pinned := false
	for _, up := range repo.Upstreams {
		if len(up.Names) > 0 {
			pinned = true
		}
	}
	return Data{Host: host, Repo: repo, Insecure: strings.HasPrefix(host, "http://"), Pinned: pinned, DefaultRepo: defaultRepo}
}
