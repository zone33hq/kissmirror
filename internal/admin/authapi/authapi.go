// Package authapi is the admin API of the auth step (auth spec §6.6, §7.3):
// the endpoints of the loopback socket that manage users, service accounts,
// groups and tokens, report a principal's access, read and verify the audit
// log, and export, import and check the identities, which `kissmirror user`,
// `sa`, `group`, `token`, `access`, `audit` and `auth` call.
//
// # Why a package of its own
//
// Every one of them calls authz, the one decision point, and authz imports
// package admin for the step-1 operations it guards: the endpoints cannot
// live in admin without a cycle. They go through admin's guards (Guard), its
// JSON shapes (WriteJSON, Fail, Decode) and its client (Client.Do), so that
// the socket still has one set of rules and one error document.
//
// # Root, by the socket
//
// Loopback stays the credential (§6.6): every request of the socket acts as
// root with via cli, which Handler puts in the request's context before
// anything else runs. The step-1 endpoints are served here too, through
// authz.Admin as that caller, so that a purge from the CLI is audited like
// one from the UI.
package authapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/zone33hq/kissmirror/internal/admin"
	"github.com/zone33hq/kissmirror/internal/admin/hostedapi"
	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/authz"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/tunnel"
)

// Paths of the endpoints. They are constants because the CLI and the tests
// name them too. A GET lists or reads; a POST changes one thing.
const (
	PathUsers       = "/users"
	PathUserCreate  = "/users/create"
	PathUserPasswd  = "/users/passwd"
	PathUserDisable = "/users/disable"
	PathUserEnable  = "/users/enable"
	PathUserDelete  = "/users/delete"
	PathUserGroups  = "/users/groups"

	PathServiceAccounts = "/service-accounts"
	PathSACreate        = "/service-accounts/create"
	PathSAUpdate        = "/service-accounts/update"
	PathSADisable       = "/service-accounts/disable"
	PathSAEnable        = "/service-accounts/enable"
	PathSADelete        = "/service-accounts/delete"
	PathSAGroups        = "/service-accounts/groups"

	PathGroups       = "/groups"
	PathGroupCreate  = "/groups/create"
	PathGroupGrant   = "/groups/grant"
	PathGroupRevoke  = "/groups/revoke"
	PathGroupAdmin   = "/groups/admin"
	PathGroupMembers = "/groups/members"
	PathGroupDelete  = "/groups/delete"

	PathTokens      = "/tokens"
	PathTokenCreate = "/tokens/create"
	PathTokenRevoke = "/tokens/revoke"

	PathAccess = "/access"
	PathAudit  = "/audit"
	PathVerify = "/audit/verify"
	PathExport = "/auth/export"
	PathImport = "/auth/import"
	PathCheck  = "/auth/check"
)

// Options are what the API is built from.
type Options struct {
	Authz *authz.Service
	// Audit is the log the audit endpoint reads and the import writes to.
	Audit *audit.Log
	// Store is the auth store, for export and import, which no authz method
	// covers: they move records, not rights.
	Store auth.Store
	// Admin, Config and Status are admin.APIHandler's: the step-1 service,
	// called here as root through authz.Admin, the configuration for the
	// Host check, and the dashboard's /_status handler.
	Admin  admin.Service
	Config *config.Config
	Status http.Handler
	// Data is the data directory, whose auth/ and audit/ `check` and
	// `verify` read as the offline commands do.
	Data string
	// Now is the clock of the relative times of the audit endpoints; nil is
	// time.Now.
	Now func() time.Time
	// Hosted is the operations of hosted repos (hosted spec §9, §11):
	// retention, holds, tombstones and reconcile, served at
	// hostedapi.Paths(). Nil: those paths are unknown, like any other.
	Hosted *hostedapi.Ops
	// Tunnels lists the tunnels open now (tunnel spec §9.4); nil when the
	// instance has no tunnel listener, which the endpoint then says.
	Tunnels func() []tunnel.Open
}

// Handler is the whole admin socket: the endpoints of this package, and
// every other path to the step-1 API. Every request acts as root, via cli,
// from the address it came from.
func Handler(o Options) http.Handler {
	if o.Now == nil {
		o.Now = time.Now
	}
	a := api{o: o}
	mux := http.NewServeMux()
	route := func(path, method string, h http.HandlerFunc) {
		mux.Handle(path, admin.Guard(o.Config, path, method, h))
	}
	route(PathUsers, http.MethodGet, a.users)
	route(PathUserCreate, http.MethodPost, a.userCreate)
	route(PathUserPasswd, http.MethodPost, a.userPasswd)
	route(PathUserDisable, http.MethodPost, a.byName(o.Authz.DisableUser))
	route(PathUserEnable, http.MethodPost, a.byName(o.Authz.EnableUser))
	route(PathUserDelete, http.MethodPost, a.byName(o.Authz.DeleteUser))
	route(PathUserGroups, http.MethodPost, a.groupsOf(o.Authz.SetUserGroups))

	route(PathServiceAccounts, http.MethodGet, a.serviceAccounts)
	route(PathSACreate, http.MethodPost, a.saCreate)
	route(PathSAUpdate, http.MethodPost, a.saUpdate)
	route(PathSADisable, http.MethodPost, a.byName(o.Authz.DisableServiceAccount))
	route(PathSAEnable, http.MethodPost, a.byName(o.Authz.EnableServiceAccount))
	route(PathSADelete, http.MethodPost, a.byName(o.Authz.DeleteServiceAccount))
	route(PathSAGroups, http.MethodPost, a.groupsOf(o.Authz.SetServiceAccountGroups))

	route(PathGroups, http.MethodGet, a.groups)
	route(PathGroupCreate, http.MethodPost, a.groupCreate)
	route(PathGroupGrant, http.MethodPost, a.groupGrant)
	route(PathGroupRevoke, http.MethodPost, a.groupRevoke)
	route(PathGroupAdmin, http.MethodPost, a.groupAdmin)
	route(PathGroupMembers, http.MethodPost, a.groupMembers)
	route(PathGroupDelete, http.MethodPost, a.byName(o.Authz.DeleteGroup))

	route(PathTokens, http.MethodGet, a.tokens)
	route(PathTokenCreate, http.MethodPost, a.tokenCreate)
	route(PathTokenRevoke, http.MethodPost, a.tokenRevoke)

	route(PathAccess, http.MethodGet, a.access)
	route(PathTunnels, http.MethodGet, a.tunnels)
	route(PathTunnelCheck, http.MethodPost, a.tunnelCheck)
	route(PathAudit, http.MethodGet, a.audit)
	route(PathVerify, http.MethodGet, a.verify)
	route(PathExport, http.MethodGet, a.export)
	route(PathImport, http.MethodPost, a.importDoc)
	route(PathCheck, http.MethodGet, a.check)

	if o.Hosted != nil {
		h := hostedapi.Handler(o.Hosted, o.Config)
		for _, path := range hostedapi.Paths() {
			mux.Handle(path, h)
		}
	}

	mux.Handle("/", admin.APIHandler(asCaller{az: o.Authz, inner: o.Admin}, o.Config, o.Status))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := authz.Caller{Principal: auth.Root, Via: audit.ViaCLI, IP: remoteIP(r)}
		mux.ServeHTTP(w, r.WithContext(authz.WithCaller(r.Context(), c)))
	})
}

// remoteIP is the connection's address without its port: the socket is on
// loopback, with no proxy in front of it to believe.
func remoteIP(r *http.Request) string {
	if i := strings.LastIndexByte(r.RemoteAddr, ':'); i > 0 {
		return strings.Trim(r.RemoteAddr[:i], "[]")
	}
	return r.RemoteAddr
}

type api struct{ o Options }

// caller is the request's caller: root, by the socket (see Handler).
func caller(r *http.Request) authz.Caller {
	c, _ := authz.CallerFrom(r.Context())
	return c
}

// The documents of the API. None carries a password hash, a token hash or a
// secret, except TokenCreated's secret, once, and the export, which is the
// identities themselves (§5.4).

// NameRequest names one user, service account or group.
type NameRequest struct {
	Name string `json:"name"`
}

// UserRequest creates a user (with its groups) or sets its password. The
// password travels in the body, never in a URL or an argument (§7.3).
type UserRequest struct {
	Name     string   `json:"name"`
	Password string   `json:"password"`
	Groups   []string `json:"groups,omitempty"`
}

// GroupsRequest replaces a principal's groups.
type GroupsRequest struct {
	Name   string   `json:"name"`
	Groups []string `json:"groups"`
}

// ServiceAccountRequest creates a service account or updates its
// description and owner (Groups is then ignored).
type ServiceAccountRequest struct {
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Owner       string   `json:"owner,omitempty"`
	Groups      []string `json:"groups,omitempty"`
}

// GroupRequest creates a group.
type GroupRequest struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// GrantRequest sets (grant) or removes (revoke, Level ignored) a group's
// level on a repo or on "*".
type GrantRequest struct {
	Group string `json:"group"`
	Repo  string `json:"repo"`
	Level string `json:"level,omitempty"`
}

// GroupAdminRequest gives or takes a group's admin right.
type GroupAdminRequest struct {
	Group string `json:"group"`
	Admin bool   `json:"admin"`
}

// MembersRequest makes the given principals a group's members.
type MembersRequest struct {
	Group   string   `json:"group"`
	Members []string `json:"members"`
}

// TokenRequest creates a token. Days 0 is auth.token_default_days. Repos is
// the token's scope (hosted spec §7.2), none for every repo of the owner.
type TokenRequest struct {
	Owner    string   `json:"owner"`
	Name     string   `json:"name,omitempty"`
	ReadOnly bool     `json:"read_only,omitempty"`
	Days     int      `json:"days,omitempty"`
	Repos    []string `json:"repos,omitempty"`
}

// TokenIDRequest names a token by its public id.
type TokenIDRequest struct {
	ID string `json:"id"`
}

// UserDoc is a user without its password hash.
type UserDoc struct {
	Name              string    `json:"name"`
	MustChange        bool      `json:"must_change"`
	Disabled          bool      `json:"disabled"`
	Groups            []string  `json:"groups"`
	PasswordChangedAt time.Time `json:"password_changed_at"`
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`
}

// UsersResult is GET /users.
type UsersResult struct {
	Users []UserDoc `json:"users"`
}

// ServiceAccountsResult is GET /service-accounts.
type ServiceAccountsResult struct {
	ServiceAccounts []auth.ServiceAccount `json:"service_accounts"`
}

// GroupDoc is a group with what the record does not hold: whether it is
// built in, and its members, computed from the principals (ruling 1).
type GroupDoc struct {
	auth.Group
	Builtin bool             `json:"builtin"`
	Members []auth.Principal `json:"members"`
}

// GroupsResult is GET /groups.
type GroupsResult struct {
	Groups []GroupDoc `json:"groups"`
}

// TokenDoc is a token without its hash, with its state now. Repos is its
// scope, and Dormant the repos of the scope that are not configured (auth
// spec §4.2: kept, reaching nothing until the repo is back).
type TokenDoc struct {
	ID         string    `json:"id"`
	Owner      string    `json:"owner"`
	Name       string    `json:"name"`
	ReadOnly   bool      `json:"read_only"`
	Repos      []string  `json:"repos,omitempty"`
	Dormant    []string  `json:"dormant,omitempty"`
	State      string    `json:"state"`
	CreatedAt  time.Time `json:"created_at"`
	CreatedBy  string    `json:"created_by"`
	ExpiresAt  time.Time `json:"expires_at"`
	LastUsedAt time.Time `json:"last_used_at,omitzero"`
	LastUsedIP string    `json:"last_used_ip,omitempty"`
	RevokedAt  time.Time `json:"revoked_at,omitzero"`
	RevokedBy  string    `json:"revoked_by,omitempty"`
}

// TokensResult is GET /tokens.
type TokensResult struct {
	Tokens []TokenDoc `json:"tokens"`
}

// TokenCreated is POST /tokens/create: the secret, which exists nowhere
// else, and the record.
type TokenCreated struct {
	Secret string   `json:"secret"`
	Token  TokenDoc `json:"token"`
}

// AuditResult is GET /audit: a page of records, newest first, and the cursor
// of the next one, "" at the end.
type AuditResult struct {
	Records []audit.Record `json:"records"`
	Next    string         `json:"next"`
}

// ImportResult is what an import loaded.
type ImportResult struct {
	Users           int `json:"users"`
	ServiceAccounts int `json:"service_accounts"`
	Groups          int `json:"groups"`
	Tokens          int `json:"tokens"`
}

// CheckResult is GET /auth/check: every record that cannot be read.
type CheckResult struct {
	Problems []string `json:"problems"`
}

// ok is the answer of a change that has nothing more to say.
var ok = struct {
	OK bool `json:"ok"`
}{true}

// done answers a change: ok, or the refusal.
func done(w http.ResponseWriter, err error) {
	if err != nil {
		failErr(w, err)
		return
	}
	admin.WriteJSON(w, http.StatusOK, ok)
}

// failErr answers an error with the status its kind maps to (authz's
// errors, the store's) and its sentence, which is written for a person.
func failErr(w http.ResponseWriter, err error) {
	admin.Fail(w, statusOf(err), err.Error())
}

func statusOf(err error) int {
	switch {
	case errors.Is(err, authz.ErrForbidden):
		return http.StatusForbidden
	case errors.Is(err, authz.ErrInvalid), errors.Is(err, auth.ErrInvalid):
		return http.StatusBadRequest
	case errors.Is(err, authz.ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, authz.ErrAuditUnavailable), errors.Is(err, authz.ErrAuditUnrecorded):
		// The sentence says which: nothing was changed, or the change is
		// applied but not recorded.
		return http.StatusServiceUnavailable
	case errors.Is(err, auth.ErrNotEmpty):
		return http.StatusConflict
	}
	return http.StatusInternalServerError
}

// byName serves the changes that take one name.
func (a api) byName(f func(context.Context, authz.Caller, string) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req NameRequest
		if admin.Decode(w, r, &req) {
			done(w, f(r.Context(), caller(r), req.Name))
		}
	}
}

// groupsOf serves the changes that replace a principal's groups.
func (a api) groupsOf(f func(context.Context, authz.Caller, string, []string) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req GroupsRequest
		if admin.Decode(w, r, &req) {
			done(w, f(r.Context(), caller(r), req.Name, req.Groups))
		}
	}
}

func (a api) users(w http.ResponseWriter, _ *http.Request) {
	res := UsersResult{Users: []UserDoc{}}
	for _, u := range a.o.Authz.Snapshot().Users() {
		res.Users = append(res.Users, UserDoc{Name: u.Name, MustChange: u.MustChange, Disabled: u.Disabled,
			Groups: u.Groups, PasswordChangedAt: u.PasswordChangedAt, CreatedAt: u.CreatedAt, UpdatedAt: u.UpdatedAt})
	}
	admin.WriteJSON(w, http.StatusOK, res)
}

func (a api) userCreate(w http.ResponseWriter, r *http.Request) {
	var req UserRequest
	if admin.Decode(w, r, &req) {
		done(w, a.o.Authz.CreateUser(r.Context(), caller(r), req.Name, req.Password, req.Groups))
	}
}

// userPasswd is an admin's reset (password.reset): no old password, and
// must_change set, so that the user chooses their own at the next sign-in.
func (a api) userPasswd(w http.ResponseWriter, r *http.Request) {
	var req UserRequest
	if admin.Decode(w, r, &req) {
		done(w, a.o.Authz.SetUserPassword(r.Context(), caller(r), req.Name, "", req.Password))
	}
}

func (a api) serviceAccounts(w http.ResponseWriter, _ *http.Request) {
	res := ServiceAccountsResult{ServiceAccounts: a.o.Authz.Snapshot().ServiceAccounts()}
	if res.ServiceAccounts == nil {
		res.ServiceAccounts = []auth.ServiceAccount{}
	}
	admin.WriteJSON(w, http.StatusOK, res)
}

func (a api) saCreate(w http.ResponseWriter, r *http.Request) {
	var req ServiceAccountRequest
	if admin.Decode(w, r, &req) {
		done(w, a.o.Authz.CreateServiceAccount(r.Context(), caller(r), req.Name, req.Description, req.Owner, req.Groups))
	}
}

func (a api) saUpdate(w http.ResponseWriter, r *http.Request) {
	var req ServiceAccountRequest
	if admin.Decode(w, r, &req) {
		done(w, a.o.Authz.UpdateServiceAccount(r.Context(), caller(r), req.Name, req.Description, req.Owner))
	}
}

func (a api) groups(w http.ResponseWriter, _ *http.Request) {
	snap := a.o.Authz.Snapshot()
	res := GroupsResult{Groups: []GroupDoc{}}
	for _, g := range snap.Groups() {
		members := snap.Members(g.Name)
		if members == nil {
			members = []auth.Principal{}
		}
		res.Groups = append(res.Groups, GroupDoc{Group: g, Builtin: g.Builtin(), Members: members})
	}
	admin.WriteJSON(w, http.StatusOK, res)
}

func (a api) groupCreate(w http.ResponseWriter, r *http.Request) {
	var req GroupRequest
	if admin.Decode(w, r, &req) {
		done(w, a.o.Authz.CreateGroup(r.Context(), caller(r), req.Name, req.Description))
	}
}

func (a api) groupGrant(w http.ResponseWriter, r *http.Request) {
	var req GrantRequest
	if !admin.Decode(w, r, &req) {
		return
	}
	lvl, err := auth.ParseLevel(req.Level)
	if err != nil || lvl == auth.None {
		admin.Fail(w, http.StatusBadRequest, fmt.Sprintf("%q is not a level (read, write, delete)", req.Level))
		return
	}
	done(w, a.o.Authz.Grant(r.Context(), caller(r), req.Group, req.Repo, lvl))
}

func (a api) groupRevoke(w http.ResponseWriter, r *http.Request) {
	var req GrantRequest
	if admin.Decode(w, r, &req) {
		done(w, a.o.Authz.RevokeGrant(r.Context(), caller(r), req.Group, req.Repo))
	}
}

func (a api) groupAdmin(w http.ResponseWriter, r *http.Request) {
	var req GroupAdminRequest
	if admin.Decode(w, r, &req) {
		done(w, a.o.Authz.SetGroupAdmin(r.Context(), caller(r), req.Group, req.Admin))
	}
}

func (a api) groupMembers(w http.ResponseWriter, r *http.Request) {
	var req MembersRequest
	if admin.Decode(w, r, &req) {
		done(w, a.o.Authz.SetGroupMembers(r.Context(), caller(r), req.Group, req.Members))
	}
}

// tokenDoc is a token as the API shows it, its state as of now.
func (a api) tokenDoc(t auth.Token, now time.Time) TokenDoc {
	return TokenDoc{ID: t.ID, Owner: t.Owner, Name: t.Name, ReadOnly: t.ReadOnly, Repos: t.Repos,
		Dormant: a.o.Authz.Dormant(t.Repos), State: t.State(now),
		CreatedAt: t.CreatedAt, CreatedBy: t.CreatedBy, ExpiresAt: t.ExpiresAt,
		LastUsedAt: t.LastUsedAt, LastUsedIP: t.LastUsedIP, RevokedAt: t.RevokedAt, RevokedBy: t.RevokedBy}
}

func (a api) tokens(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	list, err := a.o.Authz.ListTokens(caller(r), authz.TokenFilter{Owner: q.Get("owner"), State: q.Get("state")})
	if err != nil {
		failErr(w, err)
		return
	}
	now := a.o.Now()
	res := TokensResult{Tokens: []TokenDoc{}}
	for _, t := range list {
		res.Tokens = append(res.Tokens, a.tokenDoc(t, now))
	}
	admin.WriteJSON(w, http.StatusOK, res)
}

func (a api) tokenCreate(w http.ResponseWriter, r *http.Request) {
	var req TokenRequest
	if !admin.Decode(w, r, &req) {
		return
	}
	if req.Days < 0 {
		admin.Fail(w, http.StatusBadRequest, "a token lives at least one day")
		return
	}
	secret, tok, err := a.o.Authz.CreateToken(r.Context(), caller(r), req.Owner, authz.TokenSpec{Name: req.Name,
		ReadOnly: req.ReadOnly, TTL: time.Duration(req.Days) * 24 * time.Hour, Repos: req.Repos})
	if err != nil {
		failErr(w, err)
		return
	}
	admin.WriteJSON(w, http.StatusOK, TokenCreated{Secret: secret, Token: a.tokenDoc(tok, a.o.Now())})
}

func (a api) tokenRevoke(w http.ResponseWriter, r *http.Request) {
	var req TokenIDRequest
	if admin.Decode(w, r, &req) {
		done(w, a.o.Authz.RevokeToken(r.Context(), caller(r), req.ID))
	}
}

func (a api) access(w http.ResponseWriter, r *http.Request) {
	rep, err := a.o.Authz.Access(caller(r), r.URL.Query().Get("target"))
	if err != nil {
		failErr(w, err)
		return
	}
	admin.WriteJSON(w, http.StatusOK, rep)
}

// audit is GET /audit: the reader the UI and MCP use (§8.5), with the
// filters of `kissmirror audit`.
func (a api) audit(w http.ResponseWriter, r *http.Request) {
	q, err := QueryOf(r.URL.Query(), a.o.Now())
	if err != nil {
		admin.Fail(w, http.StatusBadRequest, err.Error())
		return
	}
	recs, next, err := a.o.Audit.Read(r.Context(), q)
	if err != nil {
		failErr(w, err)
		return
	}
	if recs == nil {
		recs = []audit.Record{}
	}
	admin.WriteJSON(w, http.StatusOK, AuditResult{Records: recs, Next: next})
}

// QueryOf is the audit query of a URL's values: actor, action, result, since,
// until (ParseTime), cursor and limit. The CLI builds the values; the offline
// commands and this API read them with this one function.
func QueryOf(v map[string][]string, now time.Time) (audit.Query, error) {
	get := func(k string) string {
		if vs := v[k]; len(vs) > 0 {
			return vs[0]
		}
		return ""
	}
	q := audit.Query{Actor: get("actor"), Action: get("action"), Result: get("result"), Cursor: get("cursor")}
	var err error
	if q.Since, err = ParseTime(get("since"), now); err != nil {
		return q, fmt.Errorf("since: %w", err)
	}
	if q.Until, err = ParseTime(get("until"), now); err != nil {
		return q, fmt.Errorf("until: %w", err)
	}
	if s := get("limit"); s != "" {
		if q.Limit, err = strconv.Atoi(s); err != nil || q.Limit < 0 || q.Limit > audit.MaxPage {
			return q, fmt.Errorf("limit %q is not a number of records from 1 to %d", s, audit.MaxPage)
		}
	}
	return q, nil
}

// ParseTime reads a time of the audit commands: RFC 3339, a UTC date
// (2026-09-01), or a duration ago in minutes, hours or days (90m, 12h, 7d).
// "" is the zero time, which the filters read as "no bound".
func ParseTime(s string, now time.Time) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	if t, err := time.Parse(time.DateOnly, s); err == nil {
		return t, nil
	}
	n, unit := s[:len(s)-1], s[len(s)-1]
	k, err := strconv.Atoi(n)
	if err == nil && k >= 0 {
		switch unit {
		case 'm':
			return now.Add(-time.Duration(k) * time.Minute), nil
		case 'h':
			return now.Add(-time.Duration(k) * time.Hour), nil
		case 'd':
			return now.Add(-time.Duration(k) * 24 * time.Hour), nil
		}
	}
	return time.Time{}, fmt.Errorf("%q is not a time (2026-09-25, 2026-09-25T14:00:00Z, 90m, 12h or 7d)", s)
}

func (a api) verify(w http.ResponseWriter, r *http.Request) {
	since, err := ParseTime(r.URL.Query().Get("since"), a.o.Now())
	if err != nil {
		admin.Fail(w, http.StatusBadRequest, "since: "+err.Error())
		return
	}
	v, err := audit.Verify(filepath.Join(a.o.Data, "audit"), since)
	if err != nil {
		failErr(w, err)
		return
	}
	admin.WriteJSON(w, http.StatusOK, v)
}

func (a api) check(w http.ResponseWriter, _ *http.Request) {
	res := CheckResult{Problems: []string{}}
	for _, err := range auth.Check(filepath.Join(a.o.Data, "auth")) {
		res.Problems = append(res.Problems, err.Error())
	}
	admin.WriteJSON(w, http.StatusOK, res)
}

// export is GET /auth/export: the store's export document as it is.
func (a api) export(w http.ResponseWriter, r *http.Request) {
	var b bytes.Buffer
	if err := a.o.Store.Export(r.Context(), &b); err != nil {
		failErr(w, err)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	w.Write(b.Bytes())
}

// maxImport bounds an import's body: an export of thousands of tokens is a
// few megabytes.
const maxImport = 64 << 20

// importDoc is POST /auth/import (§5.4): only into a store that holds
// nothing but the built-in groups, validated whole by the store before it
// writes anything, and audited. The record is written before the import,
// like a purge's (lane A ruling 8): an import is not undone by a record that
// failed after it, and one that cannot be audited does not run.
func (a api) importDoc(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxImport))
	if err != nil {
		admin.Fail(w, http.StatusBadRequest, "the export could not be read: "+err.Error())
		return
	}
	var counts struct {
		Users           []json.RawMessage `json:"users"`
		ServiceAccounts []json.RawMessage `json:"service_accounts"`
		Groups          []json.RawMessage `json:"groups"`
		Tokens          []json.RawMessage `json:"tokens"`
	}
	if err := json.Unmarshal(body, &counts); err != nil {
		admin.Fail(w, http.StatusBadRequest, "the body is not an export document: "+err.Error())
		return
	}
	if !a.o.Store.Snapshot().Empty() {
		failErr(w, fmt.Errorf("%w: import loads identities into a new data directory; this one already holds some", auth.ErrNotEmpty))
		return
	}
	res := ImportResult{Users: len(counts.Users), ServiceAccounts: len(counts.ServiceAccounts),
		Groups: len(counts.Groups), Tokens: len(counts.Tokens)}
	c := caller(r)
	rec := audit.Record{Actor: c.Principal.Name, ActorKind: string(c.Principal.Kind), Via: c.Via, IP: c.IP,
		Action: audit.ActionAuthImport, Result: audit.ResultOK, Detail: map[string]any{
			"users": res.Users, "service_accounts": res.ServiceAccounts, "groups": res.Groups, "tokens": res.Tokens,
		}}
	if err := a.o.Audit.Write(r.Context(), rec); err != nil {
		failErr(w, fmt.Errorf("%w: %v", authz.ErrAuditUnavailable, err))
		return
	}
	if err := a.o.Store.Import(r.Context(), bytes.NewReader(body)); err != nil {
		rec.Result, rec.Detail = audit.ResultFailed, map[string]any{"error": err.Error()}
		if werr := a.o.Audit.Write(context.WithoutCancel(r.Context()), rec); werr != nil {
			// The ok record above says the import ran; the failure must reach the log
			// stream even when the file cannot take it (auth spec §8.4 as amended, I7).
			a.o.Audit.Unrecorded(rec, werr)
		}
		failErr(w, err)
		return
	}
	admin.WriteJSON(w, http.StatusOK, res)
}
