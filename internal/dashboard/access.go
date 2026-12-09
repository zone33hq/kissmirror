package dashboard

import (
	"net/http"
	"time"

	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/authz"
)

// What a viewer may see (auth spec §6.5): the repos it can read, the events
// of those repos and of the instance, and the instance-wide figures once it
// can read at least one repo. An admin also sees the tokens about to expire
// and the events that name them.

// View is whom the document is narrowed for: ViewStandard is every caller
// but the dashboard page, ViewPublic the page under `dashboard: public`
// (public dashboard spec §5), which also shows a viewer the public card of
// each eligible repo it cannot read.
type View int

const (
	ViewStandard View = iota
	ViewPublic
)

// Eligible reports whether repo may be shown publicly: a configured proxy
// repo, neither hosted (its objects are originals) nor a tunnel (its hosts
// are egress policy). A proxy repo that still holds hosted bytes is refused
// by Filter on its document.
func Eligible(az *authz.Service, repo string) bool {
	return az.Configured(repo) && !az.Hosted(repo) && !az.Tunnel(repo)
}

// publicCard is what a viewer that cannot read rd sees of it: figures only,
// nothing that names an object or carries an upstream's error text.
func publicCard(rd RepoDoc) RepoDoc {
	rd.Public = true
	rd.TopPackages = nil
	rd.Tunnel = nil
	rd.HostedBytes = 0
	ups := make([]UpstreamDoc, len(rd.Upstreams))
	for i, up := range rd.Upstreams {
		up.LastError, up.LastErrorAt = "", nil
		ups[i] = up
	}
	rd.Upstreams = ups
	return rd
}

// Filter narrows a document to what p may see, and reports whether p may see
// it at all: not when it can read no repo and is no admin, under
// ViewStandard. now decides which tokens are about to expire. It is exported
// because the admin UI shows the same document to the same people (auth spec
// §9.2), and one rule is written once; only the dashboard page passes
// ViewPublic.
func Filter(doc StatusDoc, az *authz.Service, p auth.Principal, now time.Time, view View) (StatusDoc, bool) {
	rights := az.Rights(p)
	repos := make([]RepoDoc, 0, len(doc.Repos))
	readable := make(map[string]bool, len(doc.Repos))
	for _, rd := range doc.Repos {
		if view == ViewPublic && !(az.LevelIn(rights, rd.Name) >= auth.Read || (rights.Admin() && az.Tunnel(rd.Name))) {
			if rd.Configured && rd.HostedBytes == 0 && Eligible(az, rd.Name) {
				repos = append(repos, publicCard(rd))
			}
			continue
		}
		// Hosted-aware (Plan P ruling R6): anonymous's '*' never shows a
		// hosted repo, its figures or its events. A tunnel repo is read only
		// through a grant that names it (tunnel spec §6.3), but visibility
		// is not egress: an admin sees it, its card and its events, and
		// still opens no tunnel through it without that grant (tunnel spec
		// §18.4). Anyone else sees it only with the grant (§9.4).
		if az.LevelIn(rights, rd.Name) >= auth.Read || (rights.Admin() && az.Tunnel(rd.Name)) {
			if rd.HostedBytes > 0 && rights.Level(rd.Name, true) < auth.Read {
				// The hosted bytes a proxy repo still holds (it was
				// hosted once) are originals: not for a viewer that
				// reads the repo only through anonymous's '*' (review
				// M3), even when no hosted repo is configured.
				rd.HostedBytes = 0
			}
			repos = append(repos, rd)
			readable[rd.Name] = true
		}
	}
	if len(readable) == 0 && !rights.Admin() {
		if view != ViewPublic {
			return StatusDoc{}, false
		}
		// A viewer that reads nothing sees no event, not even the
		// instance's: they are free text (public dashboard spec §5).
		doc.Repos = repos
		countHosted(&doc)
		doc.Events, doc.TokensExpiring = nil, nil
		return doc, true
	}
	doc.Repos = repos
	countHosted(&doc)
	events := make([]EventDoc, 0, len(doc.Events))
	for _, e := range doc.Events {
		if e.AdminOnly && !rights.Admin() {
			continue
		}
		if e.Repo != "" && !readable[e.Repo] {
			continue
		}
		// The loss events of a hosted repo that has left the
		// configuration name its originals, and anonymous's '*' reads
		// every repo it does not know as hosted (Plan P final review M5):
		// a repo-scoped event of an unconfigured repo is an admin's only.
		if e.Repo != "" && !rights.Admin() && !az.Configured(e.Repo) {
			continue
		}
		events = append(events, e)
	}
	doc.Events = events
	doc.TokensExpiring = nil
	if rights.Admin() {
		doc.TokensExpiring = expiring(az, now)
	}
	return doc, true
}

// expiring is TokensExpiring: every live token within auth.ExpiringWithin of
// its expiry, in the snapshot's order (by owner).
func expiring(az *authz.Service, now time.Time) []TokenDoc {
	var out []TokenDoc
	for _, t := range az.Snapshot().Tokens() {
		if t.State(now) == auth.TokenExpiring {
			out = append(out, TokenDoc{ID: t.ID, Owner: t.Owner, ExpiresAt: t.ExpiresAt.UTC()})
		}
	}
	return out
}

// viewer is whom a request shows the dashboard to: the principal of its
// admin UI session when it has one, the caller the server authenticated
// otherwise, and anonymous when neither is known.
func viewer(d Deps, r *http.Request) auth.Principal {
	if cs, ok := d.Operator.(Callers); ok {
		if c, ok := cs.Caller(r); ok {
			return c.Principal
		}
	}
	if c, ok := authz.CallerFrom(r.Context()); ok {
		return c.Principal
	}
	return auth.Anonymous
}

// signedIn reports whether r's viewer is the principal of an admin UI
// session, rather than the request's own credentials.
func signedIn(d Deps, r *http.Request) bool {
	cs, ok := d.Operator.(Callers)
	if !ok {
		return false
	}
	_, ok = cs.Caller(r)
	return ok
}

// docFor is the document r may see, the viewer it was built for, and false
// when that viewer can read nothing.
func docFor(d Deps, r *http.Request, view View) (StatusDoc, auth.Principal, bool) {
	doc := Build(d)
	if d.Authz == nil {
		return doc, auth.Principal{}, true
	}
	p := viewer(d, r)
	doc, ok := Filter(doc, d.Authz, p, d.now(), view)
	return doc, p, ok
}

// refuse answers a viewer that can read nothing: a request without
// credentials is asked for them, with the challenge of the repos (auth spec
// §6.2); a token that reads nothing is refused.
func refuse(w http.ResponseWriter, p auth.Principal) {
	if p.TokenID == "" && p.Kind == auth.KindAnonymous {
		w.Header().Set("WWW-Authenticate", `Basic realm="KissMirror"`)
		http.Error(w, "authentication required", http.StatusUnauthorized)
		return
	}
	http.Error(w, p.Name+" may not read any repo", http.StatusForbidden)
}
