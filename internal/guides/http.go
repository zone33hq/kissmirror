package guides

import (
	_ "embed"
	"html/template"
	"io"
	"net/http"
	"strings"

	"github.com/jonhicks/kissmirror/internal/config"
)

// Path is where the guides are served (spec §11.7). The handler matches the
// whole request path, so that the links it writes need no other prefix.
const Path = "/_guides/"

//go:embed pages.tmpl
var pagesTmpl string

// pages holds the index and the guide page. Like the dashboard, they embed
// their CSS and their few lines of script and load nothing from anywhere:
// an instance in an air gap renders them whole (spec §11.7).
var pages = template.Must(template.New("pages").Parse(pagesTmpl))

// contentSecurityPolicy says what the page may load: its own inline style and
// script, and nothing else. It is the machine-readable form of "works in an
// air gap", and it is what would catch an external resource slipping in.
const contentSecurityPolicy = "default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; base-uri 'none'; form-action 'none'"

// indexPage and its parts are what the index template is rendered with.
type indexPage struct{ Repos []indexRepo }

type indexRepo struct {
	Name, Format string
	Envs         []indexEnv
}

type indexEnv struct{ Env, Title, URL string }

// guidePage is what the guide template is rendered with.
type guidePage struct {
	Repo     string
	IndexURL string
	Guide    Guide
}

// Handler serves GET /_guides/ (the index) and GET /_guides/<repo>/<env>
// (one guide), rendered for the host the client used. The configuration is
// also where the trusted proxies come from, so that a forwarded host reaches
// a guide only from a peer the operator named.
func Handler(reg *Registry, cfg *config.Config) http.Handler {
	trusted := Trusted(cfg.TrustsProxy)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		rest, ok := strings.CutPrefix(r.URL.Path, Path)
		if !ok {
			// /_guides without the trailing slash: the index lives at Path.
			if r.URL.Path == strings.TrimSuffix(Path, "/") {
				http.Redirect(w, r, Path, http.StatusMovedPermanently)
				return
			}
			notFound(w)
			return
		}
		switch rest = strings.Trim(rest, "/"); {
		case rest == "":
			render(w, "index", buildIndex(reg, cfg))
		default:
			repoName, env, found := strings.Cut(rest, "/")
			repo := cfg.Repo(repoName)
			if !found || env == "" || strings.Contains(env, "/") || repo == nil {
				notFound(w)
				return
			}
			g, err := reg.Render(repo.Format, env, DataFor(r, repo, cfg.OCI.DefaultRepo, trusted))
			if err != nil {
				// Either the environment is unknown or its template is
				// broken; the client is told nothing about which.
				notFound(w)
				return
			}
			render(w, "guide", guidePage{Repo: repo.Name, IndexURL: Path, Guide: g})
		}
	})
}

// buildIndex lists every environment of every enabled repo, in the order of
// Registry.List.
func buildIndex(reg *Registry, cfg *config.Config) indexPage {
	var page indexPage
	for _, e := range reg.List(cfg) {
		if n := len(page.Repos); n > 0 && page.Repos[n-1].Name == e.Repo {
			page.Repos[n-1].Envs = append(page.Repos[n-1].Envs, envEntry(e))
			continue
		}
		page.Repos = append(page.Repos, indexRepo{Name: e.Repo, Format: e.Format, Envs: []indexEnv{envEntry(e)}})
	}
	return page
}

func envEntry(e Entry) indexEnv {
	return indexEnv{Env: e.Env, Title: e.Title, URL: Path + e.Repo + "/" + e.Env}
}

// render writes one page. The template is executed into memory first: a
// failure halfway would otherwise leave half a page under a 200.
func render(w http.ResponseWriter, name string, data any) {
	var b strings.Builder
	if err := pages.ExecuteTemplate(&b, name, data); err != nil {
		http.Error(w, "the guide could not be rendered", http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", contentSecurityPolicy)
	h.Set("Cache-Control", "no-cache")
	io.WriteString(w, b.String())
}

func notFound(w http.ResponseWriter) {
	http.Error(w, "no such guide; see "+Path, http.StatusNotFound)
}
