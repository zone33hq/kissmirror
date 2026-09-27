package adminui

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/jonhicks/kissmirror/internal/auth"
	"github.com/jonhicks/kissmirror/internal/authz"
	"github.com/jonhicks/kissmirror/internal/guides"
)

// Tokens (auth spec §4.3, §7.2): every user creates, lists and revokes their
// own on the account page; an admin any, on a user's or a service account's
// page and on the Tokens page. The secret is shown once, on the page that
// answers the creation, and exists nowhere else: not in the store, not in a
// log line, not in an audit record, not in a later page.

// tokenTable is a list of tokens and where its revoke buttons post: the page
// it is on, with its own action name. CSRF is the session's form token.
type tokenTable struct {
	Rows       []tokenRow
	Action, Do string
	CSRF       string
	// Owners says whether the table has an owner column: the Tokens page
	// lists everyone's.
	Owners bool
}

type tokenRow struct {
	ID, Owner, OwnerURL, Name, Scope      string
	Created, CreatedBy, Expires, LastUsed string
	State                                 string
	Live, Warn                            bool
}

// tokenTable lists the tokens of owner that authz lets the visit see. A
// refusal lists none: the pages that call it are ones the visit may open,
// so there is nothing to explain.
func (u *UI) tokenTable(v *visit, owner, action, do string) tokenTable {
	toks, _ := u.az.ListTokens(v.caller, authz.TokenFilter{Owner: owner})
	return u.tokenRows(v, toks, action, do)
}

func (u *UI) tokenRows(v *visit, toks []auth.Token, action, do string) tokenTable {
	now := u.now()
	snap := u.az.Snapshot()
	t := tokenTable{Action: action, Do: do, CSRF: v.token}
	for _, tok := range toks {
		row := tokenRow{ID: tok.ID, Owner: tok.Owner, Name: tok.Name, Scope: u.scopeText(tok),
			Created: when(tok.CreatedAt), CreatedBy: tok.CreatedBy, Expires: tok.ExpiresAt.UTC().Format(time.DateOnly),
			LastUsed: "never", State: tok.State(now)}
		if !tok.LastUsedAt.IsZero() {
			row.LastUsed = when(tok.LastUsedAt) + " from " + tok.LastUsedIP
		}
		if _, ok := snap.ServiceAccount(tok.Owner); ok {
			row.OwnerURL = pathServiceAccounts + "/" + tok.Owner
		} else if _, ok := snap.User(tok.Owner); ok {
			row.OwnerURL = pathUsers + "/" + tok.Owner
		}
		row.Live = row.State == auth.TokenActive || row.State == auth.TokenExpiring
		row.Warn = row.State != auth.TokenActive
		t.Rows = append(t.Rows, row)
	}
	return t
}

// scopeText is a token's scope as the pages say it (hosted spec §7.2), its
// repos that are not configured marked as such.
func (u *UI) scopeText(tok auth.Token) string {
	s := auth.ScopeText(tok.ReadOnly, tok.Repos)
	if dormant := u.az.Dormant(tok.Repos); len(dormant) > 0 {
		s += " (not configured: " + strings.Join(dormant, ",") + ")"
	}
	return s
}

// tokenForm is the creation form: a name, a lifetime in days (the default
// filled in, the maximum said), read-only, and the repos it is limited to.
type tokenForm struct {
	Action           string
	CSRF             string
	Default, Maximum int
}

func (u *UI) tokenForm(v *visit, action string) tokenForm {
	def, max := u.tokenDays()
	return tokenForm{Action: action, CSRF: v.token, Default: def, Maximum: max}
}

// tokenDays is auth.token_default_days and auth.token_max_days.
func (u *UI) tokenDays() (def, max int) {
	def, max = 90, 365
	if c := u.d.Config; c != nil && c.Auth.TokenDefaultDays > 0 {
		def, max = c.Auth.TokenDefaultDays, c.Auth.TokenMaxDays
	}
	return def, max
}

// tokenCreatedPage shows a new token's secret, once (§7.2), with the
// snippets of the guides rendered with it for the repos its owner can read.
type tokenCreatedPage struct {
	Secret, ID, Owner, Name, Expires string
	Scope                            string
	Back                             string
	Pattern                          string
	Repos                            []tokenRepo
}

type tokenRepo struct {
	Name, Format string
	Guides       []tokenGuide
}

type tokenGuide struct {
	Title    string
	Snippets []guides.Snippet
}

// secretPattern is the token format for secret scanners (auth spec §4.3).
const secretPattern = `km_[a-z0-9._-]{1,63}_[A-Za-z0-9_-]{43}`

// createToken is the creation form of a token for owner, on the page at
// back: the secret is the answer, rendered at once, since it can never be
// shown again (a redirect would have to carry it). The page is no-store,
// like every page of the UI.
func (u *UI) createToken(w http.ResponseWriter, r *http.Request, v *visit, owner, back string, again func(string)) {
	f := r.PostForm
	_, max := u.tokenDays()
	days, err := strconv.Atoi(strings.TrimSpace(f.Get("days")))
	if err != nil || days < 1 {
		again(sentence(invalidForm("a token lives 1 to %d days (auth.token_max_days)", max)))
		return
	}
	if len(f.Get("repos")) > maxReposField {
		again(sentence(invalidForm("the repos field is at most %d characters", maxReposField)))
		return
	}
	spec := authz.TokenSpec{Name: strings.TrimSpace(f.Get("name")), ReadOnly: f.Get("read_only") != "",
		TTL: time.Duration(days) * 24 * time.Hour, Repos: splitRepos(f.Get("repos"))}
	secret, tok, err := u.az.CreateToken(r.Context(), v.caller, owner, spec)
	if u.changed(w, v, err, back, again) {
		return
	}
	// The id is public; the secret goes nowhere but the page.
	u.log.Info("a token was created from the admin UI", "id", tok.ID, "owner", owner, "by", v.caller.Principal.Name, "client", v.caller.IP)
	p := tokenCreatedPage{Secret: secret, ID: tok.ID, Owner: owner, Name: tok.Name, Scope: u.scopeText(tok),
		Expires: tok.ExpiresAt.UTC().Format(time.DateOnly), Back: back, Pattern: secretPattern, Repos: u.tokenGuides(r, tok, secret)}
	u.render(w, http.StatusOK, "tokencreated", view{Title: "Token created", who: v, Page: p})
}

// maxReposField bounds the form's repos field, what a person types: 64
// repos of 63 characters (auth.MaxTokenRepos) with their separators.
const maxReposField = 4096

// splitRepos reads the form's repos field: names separated by commas or
// spaces, as a person types them. authz validates each.
func splitRepos(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r == ',' || unicode.IsSpace(r) })
}

// tokenGuides renders the guides of every repo the token can read with the
// secret in them, and keeps the snippets that carry it: the guides' "with a
// token" variants (auth spec §11). A guide without one shows nothing here;
// its anonymous snippets are at /_guides/ as ever. The token's own rights
// decide, its scope and read-only cap included (hosted spec §7.2).
func (u *UI) tokenGuides(r *http.Request, tok auth.Token, secret string) []tokenRepo {
	if u.d.Guides == nil || u.d.Config == nil {
		return nil
	}
	p, ok := u.az.Snapshot().PrincipalOf(tok.Owner)
	if !ok {
		return nil
	}
	p.TokenID, p.ReadOnly, p.Repos = tok.ID, tok.ReadOnly, tok.Repos
	rights := u.az.Rights(p)
	var out []tokenRepo
	for _, e := range u.d.Guides.List(u.d.Config) {
		repo := u.d.Config.Repo(e.Repo)
		if repo == nil || u.az.LevelIn(rights, e.Repo) < auth.Read {
			continue
		}
		d := guides.DataFor(r, repo, u.d.Config, u.d.Trusted)
		d.Token = secret
		g, err := u.d.Guides.Render(e.Format, e.Env, d)
		if err != nil {
			u.log.Warn("adminui: a guide could not be rendered for a new token", "repo", e.Repo, "env", e.Env, "err", err)
			continue
		}
		tg := tokenGuide{Title: g.Title}
		for _, s := range g.Snippets {
			if strings.Contains(s.Body, secret) {
				tg.Snippets = append(tg.Snippets, s)
			}
		}
		if len(tg.Snippets) == 0 {
			continue
		}
		if n := len(out); n == 0 || out[n-1].Name != e.Repo {
			out = append(out, tokenRepo{Name: e.Repo, Format: e.Format})
		}
		out[len(out)-1].Guides = append(out[len(out)-1].Guides, tg)
	}
	return out
}

// accountPage is My account (§7.2): the password, the user's own tokens,
// their groups and effective rights. Root has no password here (it is the
// configuration file's) and no tokens (§4.1). A user who must change their
// password sees the password form alone.
type accountPage struct {
	Notice, Problem  string
	Name             string
	Root, MustChange bool
	Groups           []string
	Admin            bool
	AdminGroup       string
	Rights           []rightRow
	Tokens           tokenTable
	NewToken         tokenForm
	MinLength        int
	CSRF             string
}

type rightRow struct {
	Repo, Format, Level, Group string
	Hosted                     bool
}

// account is GET and POST /_admin/account.
func (u *UI) account(w http.ResponseWriter, r *http.Request, v *visit) {
	if r.Method == http.MethodGet {
		u.accountPage(w, r, v, http.StatusOK, "")
		return
	}
	me := v.caller.Principal
	f := r.PostForm
	again := func(problem string) { u.accountPage(w, r, v, http.StatusBadRequest, problem) }
	if me.Kind != auth.KindUser {
		u.fail(w, v, http.StatusBadRequest, "Nothing to change",
			"Root's password is the configuration's password_file, and root has no tokens.")
		return
	}
	// The password an administrator set is a one-time one: until it is
	// changed, it opens the password form and nothing else, not the tokens
	// (auth spec §7.1). authz refuses the same, for every other way in.
	if v.mustChange && f.Get("do") != "password" {
		u.fail(w, v, http.StatusForbidden, "Refused",
			"You must change your password first: until then, this page takes the password form alone.")
		return
	}
	switch f.Get("do") {
	case "password":
		if f.Get("new") != f.Get("repeat") {
			again("The two new passwords differ.")
			return
		}
		err := u.az.SetUserPassword(r.Context(), v.caller, me.Name, f.Get("old"), f.Get("new"))
		if u.changed(w, v, err, pathAccount, again) {
			return
		}
		// The change ended every session begun before it, this one too:
		// this browser gets a new one.
		u.renew(w, r, v)
		done(w, r, pathAccount, "password")
	case "token-create":
		u.createToken(w, r, v, me.Name, pathAccount, again)
	case "token-revoke":
		if u.changed(w, v, u.az.RevokeToken(r.Context(), v.caller, f.Get("id")), pathAccount, again) {
			return
		}
		done(w, r, pathAccount, "revoked")
	default:
		u.unknownAction(w, v, pathAccount)
	}
}

func (u *UI) accountPage(w http.ResponseWriter, r *http.Request, v *visit, status int, problem string) {
	me := v.caller.Principal
	p := accountPage{Notice: notice(r), Problem: problem, Name: me.Name, Root: me.Kind == auth.KindRoot,
		MustChange: v.mustChange, Admin: v.rights.Admin(), AdminGroup: v.rights.AdminGroup(), MinLength: u.minLength(), CSRF: v.token}
	if usr, ok := u.az.Snapshot().User(me.Name); ok && !p.Root {
		p.Groups = usr.Groups
		p.Tokens = u.tokenTable(v, me.Name, pathAccount, "token-revoke")
		p.NewToken = u.tokenForm(v, pathAccount)
	}
	if !p.Root {
		lvl, group := u.az.SourceIn(v.rights, auth.AllRepos)
		p.Rights = append(p.Rights, rightRow{Repo: auth.AllRepos, Level: lvl.String(), Group: group})
		if u.d.Config != nil {
			for _, repo := range u.d.Config.Repos {
				lvl, group := u.az.SourceIn(v.rights, repo.Name)
				p.Rights = append(p.Rights, rightRow{Repo: repo.Name, Format: repo.Format, Hosted: repo.Hosted(), Level: lvl.String(), Group: group})
			}
		}
	}
	u.render(w, status, "account", view{Title: "My account", Nav: "account", who: v, Page: p})
}

// tokensPage is the Tokens page (§7.2): every token, filtered by state
// (active, expiring within 14 days, expired, revoked, unused for 30 days) and
// by owner.
type tokensPage struct {
	Notice, Problem string
	State, Owner    string
	States          []string
	Tokens          tokenTable
}

// tokenStates are the Tokens page's filters.
var tokenStates = []string{auth.TokenActive, auth.TokenExpiring, auth.TokenExpired, auth.TokenRevoked, authz.FilterUnused}

// tokens is GET and POST /_admin/tokens.
func (u *UI) tokens(w http.ResponseWriter, r *http.Request, v *visit) {
	if r.Method == http.MethodPost {
		if r.PostForm.Get("do") != "revoke" {
			u.unknownAction(w, v, pathTokens)
			return
		}
		if u.changed(w, v, u.az.RevokeToken(r.Context(), v.caller, r.PostForm.Get("id")), pathTokens, nil) {
			return
		}
		done(w, r, pathTokens, "revoked")
		return
	}
	q := r.URL.Query()
	p := tokensPage{Notice: notice(r), State: q.Get("state"), Owner: strings.TrimSpace(q.Get("owner")), States: tokenStates}
	status := http.StatusOK
	toks, err := u.az.ListTokens(v.caller, authz.TokenFilter{Owner: p.Owner, State: p.State})
	if err != nil {
		if !isInvalid(err) {
			u.authFailed(w, v, err, pathTokens)
			return
		}
		status, p.Problem = http.StatusBadRequest, sentence(err)
	}
	p.Tokens = u.tokenRows(v, toks, pathTokens, "revoke")
	p.Tokens.Owners = true
	u.render(w, status, "tokens", view{Title: "Tokens", Nav: "tokens", who: v, Page: p})
}

// isInvalid reports whether an error is authz's ErrInvalid: a form to show
// again with its sentence.
func isInvalid(err error) bool { return errors.Is(err, authz.ErrInvalid) }
