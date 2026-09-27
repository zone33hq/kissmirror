// Package maven is the Maven repository format (maven spec): a pull-through
// cache of Maven Central, Google's Maven repository, the Gradle Plugin
// Portal and any repository in the Maven 2 layout, for Maven, Gradle and
// sbt. A Maven repository has no signed index: each artifact is verified
// against the checksum file its upstream publishes beside it, which the
// mirror fetches first and stores (§4.3). maven-metadata.xml is revalidated,
// and its checksum files are computed from the bytes the mirror holds, so
// that a client never sees a pair that disagrees (§4.2).
package maven

import (
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/format"
	"github.com/jonhicks/kissmirror/internal/guides"
)

// Format is the Maven repository format (format.Format).
type Format struct {
	deps   format.Deps
	now    func() time.Time
	events *onceEvents
	absent *absent
}

// New builds the format. It has no format-wide setting (§5.2).
func New(d format.Deps) *Format {
	now := d.Now
	if now == nil {
		now = time.Now
	}
	if d.Logger == nil {
		d.Logger = slog.New(slog.DiscardHandler)
	}
	return &Format{deps: d, now: now, events: newOnceEvents(d.Events, now), absent: newAbsent()}
}

// Name is the format's name in the configuration.
func (f *Format) Name() string { return config.FormatMaven }

// Guides are the Maven integration guides of §7.
func (f *Format) Guides() []guides.Template { return Templates() }

// Handler serves one maven repo. The request's path has the repo prefix
// stripped, so it starts with "/".
func (f *Format) Handler(repo *config.Repo) http.Handler {
	return &repoHandler{f: f, repo: repo}
}

// NameWarning is a names entry of a maven upstream written as a
// groupId:artifactId (or groupId:*), with the sentence that says so.
type NameWarning struct{ Repo, Message string }

// NameWarnings is every names entry of a maven repo's upstreams that
// contains ':', or that has no '/' and is not "*" (a dotted group,
// com.acme.*), in the configuration's order: what `kissmirror config
// check` and serve's start warn about (maven spec §5.3). Pins on a maven
// repo match the path, com/acme/*, so an entry in the groupId form matches
// no file, and the upstream it was meant to pin serves nothing. It is a
// warning and not a refusal, because the entry is valid for the other
// formats' names and harmless here.
func NameWarnings(cfg *config.Config) []NameWarning {
	var out []NameWarning
	for _, repo := range cfg.Repos {
		if repo.Format != config.FormatMaven {
			continue
		}
		for _, up := range repo.Upstreams {
			for _, n := range up.Names {
				if !strings.Contains(n, ":") && (strings.Contains(n, "/") || n == "*") {
					continue
				}
				out = append(out, NameWarning{repo.Name, fmt.Sprintf(
					"the %s repo's upstream %s lists %q in names: pins on a maven repo match paths, such as %s, so this entry matches no file",
					repo.Name, up.Name, n, pathForm(n))})
			}
		}
	}
	return out
}

// pathForm is the path pin a groupId:artifactId entry, or a dotted group,
// was probably meant as: com.acme:* and com.acme.* are com/acme/*,
// com.acme:widget is com/acme/widget/*.
func pathForm(n string) string {
	group, artifact, _ := strings.Cut(n, ":")
	group = strings.TrimSuffix(group, ".*")
	p := strings.ReplaceAll(group, ".", "/")
	if artifact != "" && artifact != "*" {
		p += "/" + artifact
	}
	return p + "/*"
}
