// Package authz is the one decision point of the auth spec (§2): every
// permission check and every identity change goes through a Service. The
// server asks it who a request is from and whether it may read a repo; the
// admin UI signs people in through it and changes identities through it; the
// admin API, the CLI and MCP do the same. None of them has rules of its own.
//
// Changes follow one path (ruling 8): the caller's right is checked, the
// change is validated and applied, and its audit record is written; if the
// record cannot be written the change is undone and refused with
// ErrAuditUnavailable, because a change nobody can see is what the audit log
// exists to prevent (§8.4). A change that only takes access away is the
// exception: it stays, the record goes to the log stream, and the answer is
// ErrAuditUnrecorded. Requests are the hot path: Authenticate is one
// sha256 and a few map lookups against the store's immutable snapshot, and a
// successful read is never audited (§8.2).
package authz

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/config"
)

// Caller is who is asking and how: the principal, the front it came through
// (audit.ViaUI, ViaCLI, ViaAPI, ViaMCP, ViaSystem) and its address.
type Caller struct {
	Principal auth.Principal
	Via       string
	IP        string
}

type callerKey struct{}

// WithCaller stores the caller of a request. The server authenticates once
// per request and stores it; the admin UI and MCP read it with CallerFrom.
func WithCaller(ctx context.Context, c Caller) context.Context {
	return context.WithValue(ctx, callerKey{}, c)
}

// CallerFrom returns the caller the server stored, if any.
func CallerFrom(ctx context.Context) (Caller, bool) {
	c, ok := ctx.Value(callerKey{}).(Caller)
	return c, ok
}

type sessionKey struct{}

// WithSessionNote gives a request a place where the admin UI says whose
// session it carries: the server passes one per request, so that the request
// line names the person signed in rather than anonymous (fix wave M1). note
// is called on the request's own goroutine.
func WithSessionNote(ctx context.Context, note func(Caller)) context.Context {
	return context.WithValue(ctx, sessionKey{}, note)
}

// NoteSession says whose session a request carries, for its request line
// only: rights are the session's business, decided where it is looked up. A
// context without a place for the note (WithSessionNote) ignores it.
func NoteSession(ctx context.Context, c Caller) {
	if note, ok := ctx.Value(sessionKey{}).(func(Caller)); ok {
		note(c)
	}
}

// The kinds of error a Service returns. Each is wrapped by an *Error whose
// text is a sentence for a person, so that a page or the CLI can show
// err.Error() as it is and choose its status with errors.Is: ErrForbidden 403,
// ErrInvalid 400 (the form again), ErrNotFound 404, ErrAuditUnavailable and
// ErrAuditUnrecorded 503.
var (
	ErrForbidden        = errors.New("forbidden")
	ErrInvalid          = errors.New("invalid")
	ErrNotFound         = errors.New("not found")
	ErrAuditUnavailable = errors.New("the audit log cannot be written, so the change was not made")
	// ErrAuditUnrecorded is the other answer of a log that cannot be
	// written: a change that only takes access away is kept, since undoing
	// it would leave a revoked token or a disabled account working, and the
	// caller is told it is applied but not audited (§8.4 as amended, I7).
	ErrAuditUnrecorded = errors.New("the change is applied, but the audit log could not record it")
	// ErrInvalidCredentials is a sign-in that failed, or an Authorization
	// header that is not a valid token: a 401, never an anonymous request,
	// unless its cause is ErrNotToken (final review).
	ErrInvalidCredentials = errors.New("invalid credentials")
	// ErrMalformed is the cause of an ErrInvalidCredentials whose header is
	// not a token at all: another scheme, bad base64, a password.
	ErrMalformed = errors.New("the credentials are not a token")
	// ErrNotToken is the ErrMalformed of a well-formed header whose
	// credential is not token-shaped: a Basic password or a Bearer value
	// with no km_ in it, such as the password a client still sends to what
	// was Nexus. The server serves it as anonymous where anonymous has the
	// level the request needs, and refuses it like any other elsewhere
	// (auth spec §6.1 as amended, §2; final review).
	ErrNotToken = fmt.Errorf("%w: no km_ token in them", ErrMalformed)
)

// Error is a refusal with the sentence to show.
type Error struct {
	Kind error
	Msg  string
}

func (e *Error) Error() string { return e.Msg }
func (e *Error) Unwrap() error { return e.Kind }

func forbidden(format string, args ...any) error {
	return &Error{Kind: ErrForbidden, Msg: fmt.Sprintf(format, args...)}
}

func invalid(format string, args ...any) error {
	return &Error{Kind: ErrInvalid, Msg: fmt.Sprintf(format, args...)}
}

func notFound(format string, args ...any) error {
	return &Error{Kind: ErrNotFound, Msg: fmt.Sprintf(format, args...)}
}

// CredentialError is Authenticate's refusal: it wraps ErrInvalidCredentials
// and its cause (ErrMalformed, or one of auth's token errors), and carries
// the public id of the token that was presented, when it had the token
// format, for the auth.failed record and the request log.
type CredentialError struct {
	TokenID string
	Cause   error
}

func (e *CredentialError) Error() string {
	return ErrInvalidCredentials.Error() + ": " + reason(e.Cause)
}

func (e *CredentialError) Unwrap() []error { return []error{ErrInvalidCredentials, e.Cause} }

// reason is the audit detail's word for a failed credential.
func reason(err error) string {
	switch {
	case errors.Is(err, auth.ErrTokenExpired):
		return "token expired"
	case errors.Is(err, auth.ErrTokenRevoked):
		return "token revoked"
	case errors.Is(err, auth.ErrOwnerDisabled):
		return "owner disabled"
	case errors.Is(err, auth.ErrInvalidToken):
		return "invalid token"
	}
	return "malformed"
}

// Options are what a Service is built from.
type Options struct {
	Store  auth.Store
	Audit  *audit.Log
	Config *config.Config
	Now    func() time.Time // nil: time.Now
	// PasswordIterations is the cost of the password hashes this service
	// makes; 0 is auth.DefaultIterations. Only tests lower it.
	PasswordIterations int
}

// Service is the decision point. It holds no cache beyond the store's
// snapshot (ruling 6).
type Service struct {
	store      auth.Store
	log        *audit.Log
	cfg        *config.Config
	now        func() time.Time
	iterations int

	// root is the digest of the configured password, compared in constant
	// time whatever the password's length (step-3 spec §6, ruling 12). A
	// plain SHA-256 is enough: the digest is never stored, and the password
	// itself sits in password_file, so a slow hash would protect nothing an
	// attacker could take; online guessing is the limiter's to slow.
	rootSum [sha256.Size]byte
	rootSet bool
	// dummyHash is checked against when the name is unknown, so that a
	// sign-in takes as long whether or not the user exists.
	dummyHash string

	// mu makes an identity change's check, apply and audit one step, so
	// that a guard (the last admin) holds against a concurrent change, and a
	// rollback undoes only its own change.
	mu           sync.Mutex
	bootstrapped bool
}

// New builds the service.
func New(o Options) *Service {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.PasswordIterations == 0 {
		o.PasswordIterations = auth.DefaultIterations
	}
	if o.Config == nil {
		// No root, no configured repo, the default figures of the auth
		// block: what a test that needs none of them gets.
		o.Config = &config.Config{}
	}
	s := &Service{store: o.Store, log: o.Audit, cfg: o.Config, now: o.Now, iterations: o.PasswordIterations}
	if pw := o.Config.AdminUI.Password(); pw != "" {
		s.rootSum, s.rootSet = sha256.Sum256([]byte(pw)), true
	}
	s.dummyHash, _ = auth.HashPasswordCost("no user has this password", o.PasswordIterations)
	return s
}

// String and GoString keep the root digest out of fmt and slog.
func (s *Service) String() string   { return "authz.Service" }
func (s *Service) GoString() string { return s.String() }

// Snapshot is the store's current state, for the pages that list identities.
func (s *Service) Snapshot() *auth.Snapshot { return s.store.Snapshot() }

// RootEnabled reports whether root can sign in: a password is configured
// (spec §4.1). Root's rights do not depend on it: the admin socket acts as
// root whatever the configuration (§6.6).
func (s *Service) RootEnabled() bool { return s.rootSet }

// Bootstrap audits the built-in groups the store created at this start,
// once (ruling 13).
func (s *Service) Bootstrap(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.bootstrapped {
		return nil
	}
	sys := Caller{Principal: auth.System, Via: audit.ViaSystem}
	for _, g := range s.store.Bootstrapped() {
		r := s.record(sys, audit.ActionGroupCreate, groupTarget(g.Name), audit.ResultOK, groupDetail(g))
		if err := s.log.Write(ctx, r); err != nil {
			return fmt.Errorf("%w: %v", ErrAuditUnavailable, err)
		}
	}
	s.bootstrapped = true
	return nil
}

// Rights returns what a principal may do now.
func (s *Service) Rights(p auth.Principal) auth.Rights { return s.store.Snapshot().Rights(p) }

// Allowed reports whether a principal has a level on a repo, hosted-aware
// (Level).
func (s *Service) Allowed(p auth.Principal, repo string, lvl auth.Level) bool {
	return s.Level(p, repo) >= lvl
}

// Level is the caller's level on a repo, hosted-aware (Plan P ruling R6):
// the anonymous group's '*' never reaches a hosted repo, which is readable
// anonymously only when the group names it (auth spec §4.2, hosted spec
// §7.1). For auth.AllRepos it is the level on every repo, which a principal
// that reaches the hosted repos only through anonymous's '*' does not have
// once a hosted repo is configured: what "reads every repo" shortcuts (a
// search, /_metrics) must ask.
func (s *Service) Level(p auth.Principal, repo string) auth.Level {
	return s.LevelIn(s.Rights(p), repo)
}

// LevelIn is Level from rights already read, for a page or a tool that
// answers one request from one snapshot.
//
// A tunnel repo is reached only through a grant that names it (tunnel spec
// §6.3, rulings 2 and 10): the routing is here so that Allowed, Level, the
// Access report, MCP, the dashboard and the admin UI inherit it.
//
// For auth.AllRepos it is the hosted-aware level, which tunnel repos do not
// change (tunnel spec §18.5): they hold no object, so a search and the Access
// report keep their meaning. /_metrics, whose series name tunnel repos, asks
// for them by name itself (ReadsEveryTunnelRepo).
func (s *Service) LevelIn(r auth.Rights, repo string) auth.Level {
	l, _ := s.SourceIn(r, repo)
	return l
}

// SourceIn is LevelIn with the group that grants the level, for the Access
// and account pages.
func (s *Service) SourceIn(r auth.Rights, repo string) (auth.Level, string) {
	if t := s.cfg.Repo(repo); t != nil && t.Tunnel() {
		return s.tunnelSource(r, t)
	}
	return r.Source(repo, s.Hosted(repo))
}

// Hosted reports whether repo is a configured hosted repo; for auth.AllRepos,
// whether any configured repo is. The configuration is fixed for the life of
// the process, so the answer is too.
func (s *Service) Hosted(repo string) bool {
	if repo == auth.AllRepos {
		return slices.ContainsFunc(s.cfg.Repos, (*config.Repo).Hosted)
	}
	r := s.cfg.Repo(repo)
	return r != nil && r.Hosted()
}

// Configured reports whether repo is in the configuration: the events and
// rows of a repo that has left it are an admin's to see, not a viewer's
// that reads it through anonymous's '*' (Plan P final review M5).
func (s *Service) Configured(repo string) bool {
	return s.cfg.Repo(repo) != nil
}

// MethodLevel is the level a request of that method needs on a repo (Plan
// P ruling R7, hosted spec §7.1): on a hosted repo, PUT, POST and PATCH
// write, DELETE deletes, and anything else reads; on a proxy repo every
// method reads, since a POST the format refuses or passes through (npm's
// audit) still names only the repo's content.
func (s *Service) MethodLevel(repo, method string) auth.Level {
	if !s.Hosted(repo) {
		return auth.Read
	}
	switch method {
	case http.MethodPut, http.MethodPost, http.MethodPatch:
		return auth.Write
	case http.MethodDelete:
		return auth.Delete
	}
	return auth.Read
}

// RequestLevel is the level one request needs on a repo: MethodLevel, but
// for the requests a format serves at a lower level than their method's
// (Plan R ruling R12). npm's `npm dist-tag rm` is a DELETE of
// /-/package/<name>/dist-tags/<tag>, which removes a tag and no version: on
// a hosted npm repo it needs write, as `npm dist-tag add`'s PUT does (hosted
// spec §7.1). The path is the request's, from /<repo>/ on, as the server
// routes it; the npm format serves a DELETE of that shape as a tag's removal
// and nothing else. A request a format escalates (npm's PUT that removes a
// version) is checked by the format against the level it needs.
//
// npm install's bulk audit and npm search are POSTs that change nothing,
// sent to every registry a project names (ruling R31): on a hosted npm repo
// they read, so that a token with read alone meets the format's 404, which
// npm install takes quietly, instead of a 403 it reports.
func (s *Service) RequestLevel(repo string, r *http.Request) auth.Level {
	lvl := s.MethodLevel(repo, r.Method)
	if lvl == auth.Read {
		return lvl
	}
	cfg := s.cfg.Repo(repo)
	if cfg != nil && cfg.Format == config.FormatOCI && lvl == auth.Delete && ociUploadPath(r.URL.Path) {
		// The DELETE of a blob upload session cancels the caller's own
		// push, and deletes nothing that was published (Plan S ruling S4):
		// it needs what the push needed.
		return auth.Write
	}
	if cfg == nil || cfg.Format != config.FormatNPM {
		return lvl
	}
	p := strings.TrimPrefix(r.URL.Path, "/"+repo)
	switch {
	case lvl == auth.Delete && npmDistTagPath(p):
		return auth.Write
	case r.Method == http.MethodPost && npmServicePath(p):
		return auth.Read
	}
	return lvl
}

// ociUploadPath reports whether a path under /v2/ names one blob upload
// session of an image, however the request reached its repo (OCI spec
// §4.1): /v2/[<repo>/]<image>/blobs/uploads/<id>, every segment non-empty.
func ociUploadPath(p string) bool {
	rest, ok := strings.CutPrefix(p, "/v2/")
	if !ok {
		return false
	}
	segs := strings.Split(rest, "/")
	n := len(segs)
	if n < 4 || segs[n-3] != "blobs" || segs[n-2] != "uploads" {
		return false
	}
	for _, seg := range segs {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

// npmServicePath reports whether a repo's path is one of npm's audit or
// search endpoints: /-/v1/search, or one below /-/npm/v1/security/, every
// segment non-empty and none a dot segment.
func npmServicePath(p string) bool {
	if p == "/-/v1/search" {
		return true
	}
	rest, ok := strings.CutPrefix(p, "/-/npm/v1/security/")
	if !ok {
		return false
	}
	for _, seg := range strings.Split(rest, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

// npmDistTagPath reports whether a repo's path names one dist-tag of one
// package: /-/package/<name>/dist-tags/<tag>, the name one segment or a
// scope and a name (@corp/lib, however the client encoded its "/"), every
// segment non-empty.
func npmDistTagPath(p string) bool {
	rest, ok := strings.CutPrefix(p, "/-/package/")
	if !ok {
		return false
	}
	segs := strings.Split(rest, "/")
	n := len(segs)
	switch {
	case n == 3 && !strings.HasPrefix(segs[0], "@"):
	case n == 4 && strings.HasPrefix(segs[0], "@") && !strings.HasPrefix(segs[1], "@"):
	default:
		return false
	}
	if segs[n-2] != "dist-tags" {
		return false
	}
	for _, seg := range segs {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

// Audit writes one audit record of an action on a hosted repo (hosted spec
// §7.3), for the hosted package: publish, overwrite, delete and the others
// of audit's hosted actions. It is fail closed: when the record cannot be
// written it returns ErrAuditUnavailable, and the caller does not make the
// change (hosted spec §6.1 step 5). result is audit.ResultOK, ResultRefused
// or ResultFailed; the target is repo:<repo>, and key goes into the detail
// as "key". The caller's token, when it came with one, is named as in every
// record. detail is copied, never changed; it must not carry a "hash" key,
// which the audit writer drops as a secret (Plan P ruling R19): sha256,
// old_sha256 and new_sha256 are the names.
//
// A record of a failure after the fact (publish.failed) is written with the
// same call, its error ignored: best effort, as authz's own failed records.
func (s *Service) Audit(ctx context.Context, c Caller, action, repo, key, result string, detail map[string]any) error {
	d := make(map[string]any, len(detail)+2)
	for k, v := range detail {
		d[k] = v
	}
	if key != "" {
		d["key"] = key
	}
	if err := s.log.Write(ctx, s.record(c, action, repoTarget(repo), result, d)); err != nil {
		return fmt.Errorf("%w: %v", ErrAuditUnavailable, err)
	}
	return nil
}

// maxAuthorization bounds the header Authenticate reads: a token is under a
// hundred bytes, and a header of kilobytes is a mistake or an attack.
const maxAuthorization = 4096

// Authenticate says who a request is from (spec §6.1). No header is
// anonymous. Basic carries the token as its password, whatever the user name
// (the guides write "token"); Bearer carries it alone. A header that is there
// but is not a valid token, a user's password included, is a
// *CredentialError: the endpoint answers 401 and audits it with AuthFailed,
// except one whose cause is ErrNotToken where anonymous may do what the
// request asks, which the server serves as anonymous (final review).
// An accepted token's use is noted for its record (ruling 7).
func (s *Service) Authenticate(ctx context.Context, authorization, ip string) (auth.Principal, error) {
	if authorization == "" {
		return auth.Anonymous, nil
	}
	secret, err := parseAuthorization(authorization)
	if err != nil {
		return auth.Anonymous, &CredentialError{Cause: err}
	}
	now := s.now()
	p, tok, err := s.store.Snapshot().CheckToken(secret, now)
	if err != nil {
		return auth.Anonymous, &CredentialError{TokenID: auth.TokenID(secret), Cause: err}
	}
	s.store.NoteTokenUse(tok.ID, ip, now)
	return p, nil
}

// parseAuthorization returns the token a header carries.
func parseAuthorization(h string) (string, error) {
	if len(h) > maxAuthorization {
		return "", ErrMalformed
	}
	scheme, rest, _ := strings.Cut(h, " ")
	rest = strings.TrimLeft(rest, " ")
	var secret string
	switch strings.ToLower(scheme) {
	case "basic":
		b, err := base64.StdEncoding.DecodeString(rest)
		if err != nil {
			return "", ErrMalformed
		}
		_, pw, ok := strings.Cut(string(b), ":")
		if !ok {
			return "", ErrMalformed
		}
		secret = pw
	case "bearer":
		secret = rest
	default:
		return "", ErrMalformed
	}
	if _, ok := auth.ParseToken(secret); !ok {
		// A credential that carries km_ was meant as a token, however
		// mangled, and its client is told it is wrong; an empty one is no
		// credential at all (final review).
		if secret != "" && !strings.Contains(secret, auth.TokenPrefix) {
			return "", ErrNotToken
		}
		return "", ErrMalformed
	}
	return secret, nil
}

// AuthFailed records a request whose credentials Authenticate refused
// (auth.failed, aggregated per minute, §8.3). repo is the repo asked for, ""
// for an instance endpoint; err is Authenticate's error.
//
// The aggregation groups by the reason, and by the token id only for a token
// that exists (expired, revoked, its owner disabled): the id of one that does
// not is whatever the client made up, and a key it chooses would give it a
// line of the audit file per request (fix wave I3). The first id of the
// minute stays in the detail.
func (s *Service) AuthFailed(c Caller, repo string, err error) {
	why := reason(err)
	d := map[string]any{"reason": why}
	group := why
	var ce *CredentialError
	if errors.As(err, &ce) && ce.TokenID != "" {
		d["token"] = ce.TokenID
		if !errors.Is(err, auth.ErrInvalidToken) {
			group += "/" + ce.TokenID
		}
	}
	s.log.Failure(audit.Record{Actor: c.Principal.Name, ActorKind: string(c.Principal.Kind), Via: c.Via, IP: c.IP,
		Action: audit.ActionAuthFailed, Target: repoTarget(repo), Result: audit.ResultFailed, Detail: d}, group)
}

// Refused records a valid principal that lacked the level a request needed
// (auth.refused, aggregated per minute, §8.3), grouped by its token.
func (s *Service) Refused(c Caller, repo string, need auth.Level) {
	s.log.Failure(s.record(c, audit.ActionAuthRefused, repoTarget(repo), audit.ResultRefused,
		map[string]any{"level": need.String()}), c.Principal.TokenID)
}

// record builds an audit record for a caller; the token a principal came
// with is named in the detail.
func (s *Service) record(c Caller, action, target, result string, detail map[string]any) audit.Record {
	if c.Principal.TokenID != "" {
		if detail == nil {
			detail = map[string]any{}
		}
		detail["token"] = c.Principal.TokenID
	}
	return audit.Record{Actor: c.Principal.Name, ActorKind: string(c.Principal.Kind), Via: c.Via, IP: c.IP,
		Action: action, Target: target, Result: result, Detail: detail}
}

// Login signs a person in to the admin UI (spec §7.1): root with the
// configured password, a user with theirs. mustChange says the user must
// change their password before anything else. Every attempt is audited, the
// name tried included and the password never; a failed one best effort, an
// ok one fail closed: a sign-in that cannot be audited is refused with
// ErrAuditUnavailable. The failure a client sees is ErrInvalidCredentials,
// whatever the reason, which only the audit record says.
func (s *Service) Login(ctx context.Context, name, password, ip string) (p auth.Principal, mustChange bool, err error) {
	c := Caller{Principal: auth.Anonymous, Via: audit.ViaUI, IP: ip}
	fail := func(why string) (auth.Principal, bool, error) {
		_ = s.log.Write(ctx, s.record(c, audit.ActionLogin, "", audit.ResultFailed,
			map[string]any{"name": printable(name, 64), "reason": why}))
		return auth.Principal{}, false, ErrInvalidCredentials
	}
	if name == auth.RootName {
		got := sha256.Sum256([]byte(password))
		if subtle.ConstantTimeCompare(got[:], s.rootSum[:]) != 1 || !s.rootSet {
			return fail("wrong password")
		}
		p = auth.Root
	} else {
		u, ok := s.store.Snapshot().User(name)
		switch {
		case !ok:
			auth.CheckPassword(s.dummyHash, password)
			return fail("unknown user")
		case !auth.CheckPassword(u.PasswordHash, password):
			return fail("wrong password")
		case u.Disabled:
			return fail("disabled")
		}
		p, mustChange = auth.Principal{Name: name, Kind: auth.KindUser}, u.MustChange
	}
	var detail map[string]any
	if mustChange {
		detail = map[string]any{"must_change": true}
	}
	c.Principal = p
	if err := s.log.Write(ctx, s.record(c, audit.ActionLogin, "", audit.ResultOK, detail)); err != nil {
		return auth.Principal{}, false, fmt.Errorf("%w: %v", ErrAuditUnavailable, err)
	}
	return p, mustChange, nil
}

// Logout records a sign-out, best effort: the session ends whether or not
// the record is written.
func (s *Service) Logout(ctx context.Context, c Caller) {
	_ = s.log.Write(ctx, s.record(c, audit.ActionLogout, "", audit.ResultOK, nil))
}

// printable cuts s to n runes and replaces control characters, so that what a
// stranger typed cannot forge a line of a text log.
func printable(s string, n int) string {
	var b strings.Builder
	for i, r := range []rune(s) {
		if i == n {
			break
		}
		if unicode.IsControl(r) {
			r = '?'
		}
		b.WriteRune(r)
	}
	return b.String()
}
