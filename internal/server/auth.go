package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/authz"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/dashboard"
	"github.com/zone33hq/kissmirror/internal/format/oci"
	"github.com/zone33hq/kissmirror/internal/limiter"
)

// Authentication of every request (auth spec §6). The front door asks authz
// once per request who it is from, before any routing, and keeps the answer
// in the request's context: the Caller for everything downstream that reads
// it (the admin UI, the dashboard, MCP), and the whole finding for this
// package's own decisions, its request lines and its metric.
//
// An invalid credential is not answered where it is found. The endpoint
// decides, because only it knows whether it cares: a repo, /, /_status and
// /_metrics refuse it with a 401 and audit it, except a credential that is no
// token where anonymous may (notToken, final review); /_mcp only counts it toward
// the limiter and hands the request over as anonymous, since MCP answers its
// own 401 (with the Bearer challenge) and records the failure with via mcp;
// /_health and /_guides/ are public and never look; /_admin/ signs people in
// with its cookie and never reads the header.

// challengeBasic is the challenge of §6.2: what every package client and
// `docker login` understand.
const challengeBasic = `Basic realm="KissMirror"`

// The results of kissmirror_auth_requests_total (§6.7).
const (
	authAnonymous = "anonymous"
	authToken     = "token"
	authInvalid   = "invalid"
	authRefused   = "refused"
	// authLimited is an invalid credential the limiter refused outright,
	// with too many from its address already waiting: counted here, never
	// audited (fix wave I3).
	authLimited = "limited"
)

// authState is what the front door learnt about one request's credentials.
// It is a pointer in the context so that the endpoint that refuses the
// request can say so, and instrument, which made it, counts the request once
// with what the endpoint decided.
type authState struct {
	caller authz.Caller
	// err is Authenticate's refusal: the header was there and is worth
	// nothing. The caller is then anonymous, for the audit record's actor.
	err error
	// tokenID is the public id of the token presented, valid or not, for the
	// request line; "" when none had the token format.
	tokenID string
	// refused says that the endpoint refused the request for want of a
	// right: a 401 to an anonymous request, a 403 to a token.
	refused bool
	// limited says that the limiter answered the invalid credential with a
	// 429 before anything else looked at it.
	limited bool
	// session is the principal of the admin UI's session, which the UI
	// notes (authz.NoteSession) for the request line; nil for none.
	session *auth.Principal
}

type authKey struct{}

// authOf is the request's finding, nil on an instance built without authz.
func authOf(r *http.Request) *authState {
	st, _ := r.Context().Value(authKey{}).(*authState)
	return st
}

// notToken says that the header was there but carried no token at all: a
// password or another tool's token, which a client upgraded from Nexus
// still sends (auth spec §6.1 as amended, §2; final review). Such a request
// is served as anonymous wherever anonymous has what it needs: counted
// invalid and named on the request line as any invalid credential, but not
// audited and not held by the limiter, since it guesses no token. Where
// anonymous lacks the level, it is refused like any invalid credential.
// The caller is already anonymous (Authenticate's answer), so every admit
// below asks its usual question of it. /_mcp does not use it: MCP needs a
// token.
func (st *authState) notToken() bool { return errors.Is(st.err, authz.ErrNotToken) }

// result is the label of kissmirror_auth_requests_total.
func (st *authState) result() string {
	switch {
	case st.limited:
		return authLimited
	case st.err != nil:
		return authInvalid
	case st.refused:
		return authRefused
	case st.caller.Principal.TokenID != "":
		return authToken
	}
	return authAnonymous
}

// authenticate asks authz who the request is from and stores the answer. The
// address is the one the request log writes, `trusted_proxies` honoured, so
// that a token's last use, the audit record and the limiter all name the
// same client.
func (s *Server) authenticate(r *http.Request) (*http.Request, *authState) {
	via := audit.ViaAPI
	switch p := r.URL.Path; {
	case p == mcpPath:
		via = audit.ViaMCP
	case p == "/_admin" || strings.HasPrefix(p, "/_admin/"):
		via = audit.ViaUI
	}
	ip := ClientAddr(r, s.trusted)
	var p auth.Principal
	var err error
	// Only no header at all is anonymous (§6.1, fix wave M4): one that is
	// there but empty, or there more than once, is worth nothing, and which
	// of two a client meant is not this server's guess.
	switch h := r.Header.Values("Authorization"); {
	case len(h) > 1 || len(h) == 1 && h[0] == "":
		p, err = auth.Anonymous, &authz.CredentialError{Cause: authz.ErrMalformed}
	default:
		p, err = s.authz.Authenticate(r.Context(), r.Header.Get("Authorization"), ip)
	}
	st := &authState{caller: authz.Caller{Principal: p, Via: via, IP: ip}, err: err, tokenID: p.TokenID}
	var ce *authz.CredentialError
	if errors.As(err, &ce) {
		st.tokenID = ce.TokenID
	}
	ctx := context.WithValue(r.Context(), authKey{}, st)
	ctx = authz.WithSessionNote(ctx, func(c authz.Caller) { st.session = &c.Principal })
	return r.WithContext(authz.WithCaller(ctx, st.caller)), st
}

// authAttrs are the two attributes every request line gains (§6.7): who
// asked, and with which token. A request of the admin UI names the person
// its session is, when the UI noted it. Nothing without authz, so that the
// lines of an instance built without it are what they were.
func authAttrs(r *http.Request) []any {
	st := authOf(r)
	if st == nil {
		return nil
	}
	if st.session != nil && st.tokenID == "" {
		return []any{"actor", st.session.Name}
	}
	attrs := []any{"actor", st.caller.Principal.Name}
	if st.tokenID != "" {
		attrs = append(attrs, "token", st.tokenID)
	}
	return attrs
}

// admitRepo decides a request for a repo (§6.2) at the level it needs,
// which authz says (Plan P ruling R7, Plan R ruling R12): on a hosted repo
// PUT, POST and PATCH need write and DELETE needs delete, but npm's dist-tag
// removal, a DELETE that needs write; anything else, and every method
// on a proxy repo, needs read, since a POST the format refuses or passes
// through (npm's audit) still names only the repo's content. It answers the
// refusal itself and returns false. A read_only repo's 405 and max_upload's
// 413 are the format's: they come after this, to a caller that may write.
func (s *Server) admitRepo(w http.ResponseWriter, r *http.Request, repo string, v2 bool) bool {
	st := authOf(r)
	if st == nil {
		return true
	}
	if st.err != nil && !st.notToken() {
		s.refuseCredentials(w, r, st, repo, v2, challengeBasic)
		return false
	}
	need := s.authz.RequestLevel(repo, r)
	if s.authz.Allowed(st.caller.Principal, repo, need) {
		return true
	}
	if st.err != nil {
		s.refuseCredentials(w, r, st, repo, v2, challengeBasic)
		return false
	}
	s.refuseRight(w, st, repo, v2, need)
	return false
}

// admitProbe decides GET /v2/ (§6.3). A valid token is 200, so that `docker
// login` really checks the token; with no credentials the probe is open
// while anonymous can read at least one of the oci repos this listener
// serves, and closed otherwise, so that a client with credentials sends them.
//
// A listener with open and closed oci repos cannot suit every client: the
// matrix's probe rows found that dockerd and podman send a login only after
// a challenge at the probe, and that without a login they cannot get past
// one (dockerd refuses it, podman answers it with an empty Basic credential).
// Open, the probe lets anonymous pulls of the open repos through and keeps
// those two clients' logins home; closed while any repo is, it would do the
// reverse. Anonymous pulls win; the guides give those clients' users a port
// of its own for the closed repo.
func (s *Server) admitProbe(w http.ResponseWriter, r *http.Request, repos []string) bool {
	st := authOf(r)
	if st == nil {
		return true
	}
	if st.err != nil && !st.notToken() {
		s.refuseCredentials(w, r, st, "", true, challengeBasic)
		return false
	}
	if st.caller.Principal.TokenID != "" {
		return true
	}
	for _, repo := range repos {
		if s.authz.Allowed(st.caller.Principal, repo, auth.Read) {
			return true
		}
	}
	if st.err != nil {
		s.refuseCredentials(w, r, st, "", true, challengeBasic)
		return false
	}
	st.refused = true
	challenge(w, true, challengeBasic)
	return false
}

// admitMetrics decides /_metrics (§6.5): open when anonymous reads every
// repo, as after an upgrade; otherwise a token whose owner is an admin or
// reads `*`, which is what Prometheus's credentials_file sends. A principal
// always has anonymous's grants too (lane A ruling 1), so one question covers
// both. Every repo includes the hosted ones (Plan P ruling R6): once a
// hosted repo is configured, anonymous's '*' no longer opens the metrics,
// which name hosted repos and count their uploads. Every repo includes the
// tunnel repos too, which '*' never reaches: once one is configured, read on
// each by name is asked as well (tunnel spec §18.5), since the tunnel series
// name them. Only here: a search and the Access report keep '*' as it was.
func (s *Server) admitMetrics(w http.ResponseWriter, r *http.Request) bool {
	st := authOf(r)
	if st == nil {
		return true
	}
	if st.err != nil && !st.notToken() {
		s.refuseCredentials(w, r, st, "", false, challengeBasic)
		return false
	}
	rights := s.authz.Rights(st.caller.Principal)
	if rights.Admin() || s.authz.LevelIn(rights, auth.AllRepos) >= auth.Read && s.authz.ReadsEveryTunnelRepo(rights) {
		return true
	}
	if st.err != nil {
		s.refuseCredentials(w, r, st, "", false, challengeBasic)
		return false
	}
	if st.caller.Principal.TokenID == "" {
		st.refused = true
		challenge(w, false, challengeBasic)
		return false
	}
	st.refused = true
	s.authz.Refused(st.caller, "", auth.Read)
	need := "admin or read on * needed"
	if len(s.cfg.TunnelRepos()) > 0 {
		need = "admin, or read on * and on every tunnel repo by name, needed"
	}
	http.Error(w, st.caller.Principal.Name+" may not read the metrics ("+need+")", http.StatusForbidden)
	return false
}

// admitCredentials refuses a request whose credentials are invalid and lets
// every other one through: what / and /_status ask before their own handler
// decides what the caller may see. Anonymous is always let through there, to
// see what it may, so a credential that is no token is too (final review).
func (s *Server) admitCredentials(w http.ResponseWriter, r *http.Request, scheme string) bool {
	st := authOf(r)
	if st == nil || st.err == nil || st.notToken() {
		return true
	}
	s.refuseCredentials(w, r, st, "", false, scheme)
	return false
}

// holdFailure counts a request's invalid credentials toward the limiter and
// makes it wait its turn, without answering or auditing it: what /_mcp
// needs, whose handler answers and records the failure itself. It returns
// false when the request was answered here (too many waiting) or the client
// left.
func (s *Server) holdFailure(w http.ResponseWriter, r *http.Request) bool {
	st := authOf(r)
	if st == nil || st.err == nil {
		return true
	}
	return s.hold(w, r, st)
}

// hold is the limiter's part of a failed credential (§6.2): the attempt is
// counted, waits once the address has failed five times, and is refused with
// 429 when too many from it are already waiting.
func (s *Server) hold(w http.ResponseWriter, r *http.Request, st *authState) bool {
	// A token names no account: the address alone is counted.
	err := s.limiter.Hold(r.Context(), st.caller.IP, "")
	s.limiter.Failed(st.caller.IP, "")
	switch {
	case errors.Is(err, limiter.ErrTooManyAttempts):
		st.limited = true
		w.Header().Set("Retry-After", "10")
		http.Error(w, "too many failed credentials from this address; retry later", http.StatusTooManyRequests)
		return false
	case err != nil:
		// The client left while it waited: nobody reads the answer.
		return false
	}
	return true
}

// refuseCredentials answers invalid credentials: counted by the limiter the
// admin UI's sign-in uses (§6.2), which makes the answer wait once an
// address has failed five times, and audited as auth.failed (aggregated,
// §8.3). The wait happens before the answer: that is what slows a client
// trying tokens. An attempt the limiter refuses outright is not audited: it
// is a 429 and a count, so that a flood from one address writes nothing
// more once it is queued out (fix wave I3).
func (s *Server) refuseCredentials(w http.ResponseWriter, r *http.Request, st *authState, repo string, v2 bool, scheme string) {
	ok := s.hold(w, r, st)
	if st.limited {
		return
	}
	s.authz.AuthFailed(st.caller, repo, st.err)
	if ok {
		s.hfMessage(w, repo, "the token sent is not valid for this KissMirror instance: HF_TOKEN must be a KissMirror token")
		challenge(w, v2, scheme)
	}
}

// refuseRight answers a caller that lacks the level need on the repo: a 401
// with the challenge when it sent no credentials, since a client with a
// token sends it only when asked, and anonymous never writes (hosted spec
// §6.1); a 403 naming the repo and the level otherwise, audited as
// auth.refused with that level. A scoped token refused outside its scope is
// told its scope (hosted spec §7.2).
func (s *Server) refuseRight(w http.ResponseWriter, st *authState, repo string, v2 bool, need auth.Level) {
	st.refused = true
	if st.caller.Principal.TokenID == "" {
		s.hfMessage(w, repo, "authentication required: set HF_TOKEN to a KissMirror token that may read repo "+repo)
		challenge(w, v2, challengeBasic)
		return
	}
	s.authz.Refused(st.caller, repo, need)
	msg := refusal(st.caller.Principal, repo, need)
	if v2 {
		ociError(w, http.StatusForbidden, "DENIED", msg)
		return
	}
	if cfg := s.cfg.Repo(repo); cfg != nil && cfg.Format == config.FormatNPM {
		npmError(w, http.StatusForbidden, msg)
		return
	}
	if cfg := s.cfg.Repo(repo); cfg != nil && cfg.Format == config.FormatHF {
		hfError(w, http.StatusForbidden, msg)
		return
	}
	http.Error(w, msg, http.StatusForbidden)
}

// npmError is a refusal as npm's registry words it, {"error": msg}: npm,
// pnpm and Yarn print that message after the status, and nothing of a text
// body, so that a 403 of an npm repo says why only in JSON (Plan R).
func npmError(w http.ResponseWriter, status int, msg string) {
	b, _ := json.Marshal(struct {
		Error string `json:"error"`
	}{msg})
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_, _ = w.Write(b)
}

// hfError is a refusal as the Hugging Face Hub words one (AI spec §5.4,
// survey U19): the message in X-Error-Message, which huggingface_hub prints
// with a 403 (utils/_http.py, hf_raise_for_status), and in the body as the
// Hub's {"error": msg}. A text body alone would reach the user as a bare
// status, or as "cannot find the file in the local cache".
func hfError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("X-Error-Message", msg)
	npmError(w, status, msg)
}

// hfMessage puts the reason of a 401 of an hf repo where huggingface_hub
// reads it (survey U19); other repos' 401s are unchanged.
func (s *Server) hfMessage(w http.ResponseWriter, repo, msg string) {
	if cfg := s.cfg.Repo(repo); cfg != nil && cfg.Format == config.FormatHF {
		w.Header().Set("X-Error-Message", msg)
	}
}

// refusal is the 403's sentence: "alice may not read repo tools", "alice
// may not write to repo tools (write needed)", "... delete from ...".
func refusal(p auth.Principal, repo string, need auth.Level) string {
	var msg string
	switch need {
	case auth.Write:
		msg = fmt.Sprintf("%s may not write to repo %s (write needed)", p.Name, repo)
	case auth.Delete:
		msg = fmt.Sprintf("%s may not delete from repo %s (delete needed)", p.Name, repo)
	default:
		msg = fmt.Sprintf("%s may not read repo %s", p.Name, repo)
	}
	if len(p.Repos) > 0 && !slices.Contains(p.Repos, repo) {
		msg += "; the token reaches only " + strings.Join(p.Repos, ", ")
	}
	return msg
}

// challenge is the 401 of §6.2, with the registry's error body under /v2/.
func challenge(w http.ResponseWriter, v2 bool, scheme string) {
	w.Header().Set("WWW-Authenticate", scheme)
	const msg = "authentication required"
	if v2 {
		ociError(w, http.StatusUnauthorized, "UNAUTHORIZED", msg)
		return
	}
	http.Error(w, msg, http.StatusUnauthorized)
}

// ociError writes the registry's error document (OCI distribution spec,
// "Error Codes") with the oci format's writer (Plan S ruling S17). It is
// called here rather than by the oci format because the refusal happens
// before any format is chosen.
func ociError(w http.ResponseWriter, status int, code, msg string) {
	oci.WriteError(w, &oci.Error{Status: status, Code: oci.ErrorCode(code), Message: msg})
}

// withoutCredentials is the request a format sees (§6.4): no Authorization,
// no Cookie and no Proxy-Authorization, so that no fill, revalidation or
// pass-through can forward a client's credential, whatever header list a
// format copies. The request is copied only when there is something to
// remove, which on the hot path of an anonymous hit is never; a header that
// is there empty is something (fix wave M4).
func withoutCredentials(r *http.Request) *http.Request {
	h := r.Header
	if len(h.Values("Authorization")) == 0 && len(h.Values("Cookie")) == 0 && len(h.Values("Proxy-Authorization")) == 0 {
		return r
	}
	r2 := new(http.Request)
	*r2 = *r
	r2.Header = h.Clone()
	r2.Header.Del("Authorization")
	r2.Header.Del("Cookie")
	r2.Header.Del("Proxy-Authorization")
	return r2
}

// guideAccess is what /_guides/ shows a viewer (§6.5): the guides of the
// repos it can read, like / and /_status. The viewer is the admin UI's
// session when the request has one, the caller the front door found
// otherwise; invalid credentials are not refused here, since the guides are
// public pages: their viewer is anonymous. A refusal is neither audited nor
// counted, like the dashboard's: a guide is documentation, not content.
type guideAccess struct {
	s       *Server
	session func(*http.Request) (authz.Caller, bool)
}

func (a guideAccess) viewer(r *http.Request) auth.Principal {
	if a.session != nil {
		if c, ok := a.session(r); ok {
			return c.Principal
		}
	}
	if st := authOf(r); st != nil && st.err == nil {
		return st.caller.Principal
	}
	return auth.Anonymous
}

func (a guideAccess) Readable(r *http.Request, repo string) bool {
	if a.s.authz.Allowed(a.viewer(r), repo, auth.Read) {
		return true
	}
	// `dashboard: public` opens the guides of an eligible repo whose
	// upstreams are all presets, never a pull (public dashboard spec §5).
	return a.s.cfg.Dashboard.Public() && dashboard.Eligible(a.s.authz, repo) && dashboard.PresetOnly(a.s.cfg.Repo(repo))
}

// Refuse answers as the repo would: a challenge to a viewer with no
// credentials, a 403 naming the repo to one that has them.
func (a guideAccess) Refuse(w http.ResponseWriter, r *http.Request, repo string) {
	p := a.viewer(r)
	if p.Kind == auth.KindAnonymous {
		challenge(w, false, challengeBasic)
		return
	}
	http.Error(w, fmt.Sprintf("%s may not read repo %s", p.Name, repo), http.StatusForbidden)
}
