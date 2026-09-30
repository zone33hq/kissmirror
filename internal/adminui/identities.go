package adminui

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/authz"
)

// The identity pages of auth spec §7.2: users, service accounts and groups,
// a list with a creation form each, and a page per record with its actions.
// Every change goes through authz, which checks the right, applies the change
// and audits it (via ui), so these handlers read forms and render answers and
// decide nothing: a guard's refusal, a name the grammar refuses, a store that
// cannot be audited come back as authz's errors, shown by changed.

// notices are the lines a page shows after the change it was redirected
// from (?done=). The query names a line, never carries one: an address
// cannot make a page say something it does not.
var notices = map[string]string{
	"created":  "Created.",
	"saved":    "Saved.",
	"disabled": "Disabled: its tokens fail from their next request, and a user's sessions have ended.",
	"enabled":  "Enabled.",
	"reset":    "The password was reset: it must be changed at the next sign-in, and the user's sessions have ended.",
	"deleted":  "Deleted, and its tokens with it.",
	"revoked":  "The token was revoked: it fails from its next request.",
	"password": "Your password was changed, and your other sessions have ended.",
}

// notice is the line of the change a page was redirected from, "" for none.
func notice(r *http.Request) string { return notices[r.URL.Query().Get("done")] }

// done answers a change that succeeded: back to a page, which says what was
// done (the post/redirect/get pattern, so that a reload does not repeat it).
func done(w http.ResponseWriter, r *http.Request, to, what string) {
	http.Redirect(w, r, to+"?done="+what, http.StatusSeeOther)
}

// changed answers the error of an identity change, and reports whether there
// was one. ErrInvalid shows the page again with authz's sentence (again,
// which renders it with a 400); the other refusals are authFailed's pages;
// anything else is a 500.
func (u *UI) changed(w http.ResponseWriter, v *visit, err error, back string, again func(problem string)) bool {
	if err == nil {
		return false
	}
	if again != nil && errors.Is(err, authz.ErrInvalid) {
		again(sentence(err))
		return true
	}
	if !u.authFailed(w, v, err, back) {
		u.log.Error("adminui: an identity change failed", "err", err)
		u.render(w, http.StatusInternalServerError, "message", view{Title: "Failed", who: v,
			Page: messagePage{Heading: "The change failed", Text: err.Error(), Back: back}})
	}
	return true
}

// invalidForm is a form this package cannot read, refused like authz refuses
// an invalid change: the page again, with the sentence.
func invalidForm(format string, args ...any) error {
	return &authz.Error{Kind: authz.ErrInvalid, Msg: fmt.Sprintf(format, args...)}
}

// unknownAction answers a form whose "do" names nothing the page does.
func (u *UI) unknownAction(w http.ResponseWriter, v *visit, back string) {
	u.render(w, http.StatusBadRequest, "message", view{Title: "Invalid request", who: v,
		Page: messagePage{Heading: "Invalid request", Text: "The form does not say what to do.", Back: back}})
}

// choice is one checkbox or option of a form.
type choice struct {
	Name    string
	Checked bool
}

// groupChoices are the groups a principal can be put in, the anonymous group
// excepted: it has no members (§4.2).
func groupChoices(snap *auth.Snapshot, have []string) []choice {
	var out []choice
	for _, g := range snap.Groups() {
		if g.Name != auth.AnonymousGroup {
			out = append(out, choice{Name: g.Name, Checked: slices.Contains(have, g.Name)})
		}
	}
	return out
}

// when is a time as the pages print it: UTC, to the minute; "" for unset.
func when(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format("2006-01-02 15:04")
}

// tokenCount is how many tokens each owner has, revoked and expired ones
// included: the lists say how many there are to look at.
func tokenCount(snap *auth.Snapshot) map[string]int {
	n := map[string]int{}
	for _, t := range snap.Tokens() {
		n[t.Owner]++
	}
	return n
}

// deletePage is the confirmation of a deletion: what goes with the record,
// then Confirm or Back. A deletion revokes tokens and cannot be undone, so it
// asks first, as a purge does (step-3 §5).
type deletePage struct {
	Heading string
	Lines   []string
	Action  string
	Back    string
}

func (u *UI) confirmDelete(w http.ResponseWriter, v *visit, p deletePage) {
	p.Back = p.Action
	u.render(w, http.StatusOK, "delete", view{Title: p.Heading, who: v, Page: p})
}

// Users.

// usersPage is the Users page: the list and the creation form.
type usersPage struct {
	Notice, Problem string
	Users           []userRow
	Groups          []choice
	MinLength       int
}

type userRow struct {
	Name, Groups, Created string
	Disabled, MustChange  bool
	Tokens                int
}

// users is GET and POST /_admin/users.
func (u *UI) users(w http.ResponseWriter, r *http.Request, v *visit) {
	if r.Method == http.MethodGet {
		u.usersPage(w, r, v, http.StatusOK, "")
		return
	}
	f := r.PostForm
	if f.Get("do") != "create" {
		u.unknownAction(w, v, pathUsers)
		return
	}
	name := strings.TrimSpace(f.Get("name"))
	err := u.az.CreateUser(r.Context(), v.caller, name, f.Get("password"), f["group"])
	if u.changed(w, v, err, pathUsers, func(problem string) { u.usersPage(w, r, v, http.StatusBadRequest, problem) }) {
		return
	}
	done(w, r, pathUsers+"/"+name, "created")
}

func (u *UI) usersPage(w http.ResponseWriter, r *http.Request, v *visit, status int, problem string) {
	snap := u.az.Snapshot()
	counts := tokenCount(snap)
	p := usersPage{Notice: notice(r), Problem: problem, Groups: groupChoices(snap, nil), MinLength: u.minLength()}
	for _, usr := range snap.Users() {
		p.Users = append(p.Users, userRow{Name: usr.Name, Groups: strings.Join(usr.Groups, ", "), Created: when(usr.CreatedAt),
			Disabled: usr.Disabled, MustChange: usr.MustChange, Tokens: counts[usr.Name]})
	}
	u.render(w, status, "users", view{Title: "Users", Nav: "users", who: v, Page: p})
}

// minLength is auth.password_min_length, for the forms' hints.
func (u *UI) minLength() int {
	if u.d.Config != nil && u.d.Config.Auth.PasswordMinLength > 0 {
		return u.d.Config.Auth.PasswordMinLength
	}
	return 12
}

// userPage is one user's page.
type userPage struct {
	Notice, Problem            string
	Name                       string
	Disabled, MustChange, Self bool
	Created, PasswordChanged   string
	Groups                     []choice
	Tokens                     tokenTable
	NewToken                   tokenForm
	MinLength                  int
}

// user is GET and POST /_admin/users/<name>.
func (u *UI) user(w http.ResponseWriter, r *http.Request, v *visit) {
	name := strings.TrimPrefix(r.URL.Path, pathUsers+"/")
	here := pathUsers + "/" + name
	if _, ok := u.az.Snapshot().User(name); !ok {
		u.fail(w, v, http.StatusNotFound, "Not found", fmt.Sprintf("There is no user %q.", name))
		return
	}
	if r.Method == http.MethodGet {
		u.userPage(w, r, v, name, http.StatusOK, "")
		return
	}
	ctx, c, f := r.Context(), v.caller, r.PostForm
	again := func(problem string) { u.userPage(w, r, v, name, http.StatusBadRequest, problem) }
	var err error
	var what string
	switch f.Get("do") {
	case "disable":
		err, what = u.az.DisableUser(ctx, c, name), "disabled"
	case "enable":
		err, what = u.az.EnableUser(ctx, c, name), "enabled"
	case "reset":
		err, what = u.az.SetUserPassword(ctx, c, name, "", f.Get("password")), "reset"
	case "groups":
		err, what = u.az.SetUserGroups(ctx, c, name, f["group"]), "saved"
	case "token-create":
		u.createToken(w, r, v, name, here, again)
		return
	case "token-revoke":
		err, what = u.az.RevokeToken(ctx, c, f.Get("id")), "revoked"
	case "delete":
		if f.Get("step") != "perform" {
			usr, _ := u.az.Snapshot().User(name)
			u.confirmDelete(w, v, deletePage{Heading: "Delete user " + name + "?", Action: here, Lines: []string{
				fmt.Sprintf("Every token of %s is revoked: %d.", name, tokenCount(u.az.Snapshot())[name]),
				"Their sessions end, and they leave their groups: " + orNone(usr.Groups) + ".",
				"A name never changes: the same name created again is a new user.",
			}})
			return
		}
		if u.changed(w, v, u.az.DeleteUser(ctx, c, name), here, again) {
			return
		}
		done(w, r, pathUsers, "deleted")
		return
	default:
		u.unknownAction(w, v, here)
		return
	}
	if u.changed(w, v, err, here, again) {
		return
	}
	done(w, r, here, what)
}

func (u *UI) userPage(w http.ResponseWriter, r *http.Request, v *visit, name string, status int, problem string) {
	snap := u.az.Snapshot()
	usr, _ := snap.User(name)
	here := pathUsers + "/" + name
	p := userPage{Notice: notice(r), Problem: problem, Name: name, Disabled: usr.Disabled, MustChange: usr.MustChange,
		Self:    v.caller.Principal.Kind == auth.KindUser && v.caller.Principal.Name == name,
		Created: when(usr.CreatedAt), PasswordChanged: when(usr.PasswordChangedAt),
		Groups: groupChoices(snap, usr.Groups), MinLength: u.minLength(),
		Tokens:   u.tokenTable(v, name, here, "token-revoke"),
		NewToken: u.tokenForm(v, here),
	}
	u.render(w, status, "user", view{Title: "User " + name, Nav: "users", who: v, Page: p})
}

// orNone is a list in words.
func orNone(names []string) string {
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, ", ")
}

// Service accounts.

// serviceAccountsPage is the Service accounts page: the list and the
// creation form.
type serviceAccountsPage struct {
	Notice, Problem string
	Accounts        []saRow
	Groups          []choice
	Owners          []choice
}

type saRow struct {
	Name, Description, Owner, Groups, Created string
	Disabled                                  bool
	Tokens                                    int
}

// serviceAccounts is GET and POST /_admin/service-accounts.
func (u *UI) serviceAccounts(w http.ResponseWriter, r *http.Request, v *visit) {
	if r.Method == http.MethodGet {
		u.serviceAccountsPage(w, r, v, http.StatusOK, "")
		return
	}
	f := r.PostForm
	if f.Get("do") != "create" {
		u.unknownAction(w, v, pathServiceAccounts)
		return
	}
	name := strings.TrimSpace(f.Get("name"))
	err := u.az.CreateServiceAccount(r.Context(), v.caller, name, f.Get("description"), f.Get("owner"), f["group"])
	if u.changed(w, v, err, pathServiceAccounts, func(problem string) {
		u.serviceAccountsPage(w, r, v, http.StatusBadRequest, problem)
	}) {
		return
	}
	done(w, r, pathServiceAccounts+"/"+name, "created")
}

func (u *UI) serviceAccountsPage(w http.ResponseWriter, r *http.Request, v *visit, status int, problem string) {
	snap := u.az.Snapshot()
	counts := tokenCount(snap)
	p := serviceAccountsPage{Notice: notice(r), Problem: problem, Groups: groupChoices(snap, nil), Owners: ownerChoices(snap, "")}
	for _, a := range snap.ServiceAccounts() {
		p.Accounts = append(p.Accounts, saRow{Name: a.Name, Description: a.Description, Owner: a.Owner,
			Groups: strings.Join(a.Groups, ", "), Created: when(a.CreatedAt), Disabled: a.Disabled, Tokens: counts[a.Name]})
	}
	u.render(w, status, "serviceaccounts", view{Title: "Service accounts", Nav: "service accounts", who: v, Page: p})
}

// ownerChoices are the users a service account can name as its owner.
func ownerChoices(snap *auth.Snapshot, owner string) []choice {
	var out []choice
	for _, usr := range snap.Users() {
		out = append(out, choice{Name: usr.Name, Checked: usr.Name == owner})
	}
	return out
}

// serviceAccountPage is one service account's page.
type serviceAccountPage struct {
	Notice, Problem   string
	Name, Description string
	Disabled          bool
	Created, Updated  string
	Owners            []choice
	Groups            []choice
	Tokens            tokenTable
	NewToken          tokenForm
	HasNoOwner        bool
}

// serviceAccount is GET and POST /_admin/service-accounts/<name>.
func (u *UI) serviceAccount(w http.ResponseWriter, r *http.Request, v *visit) {
	name := strings.TrimPrefix(r.URL.Path, pathServiceAccounts+"/")
	here := pathServiceAccounts + "/" + name
	if _, ok := u.az.Snapshot().ServiceAccount(name); !ok {
		u.fail(w, v, http.StatusNotFound, "Not found", fmt.Sprintf("There is no service account %q.", name))
		return
	}
	if r.Method == http.MethodGet {
		u.serviceAccountPage(w, r, v, name, http.StatusOK, "")
		return
	}
	ctx, c, f := r.Context(), v.caller, r.PostForm
	again := func(problem string) { u.serviceAccountPage(w, r, v, name, http.StatusBadRequest, problem) }
	var err error
	var what string
	switch f.Get("do") {
	case "update":
		err, what = u.az.UpdateServiceAccount(ctx, c, name, f.Get("description"), f.Get("owner")), "saved"
	case "groups":
		err, what = u.az.SetServiceAccountGroups(ctx, c, name, f["group"]), "saved"
	case "disable":
		err, what = u.az.DisableServiceAccount(ctx, c, name), "disabled"
	case "enable":
		err, what = u.az.EnableServiceAccount(ctx, c, name), "enabled"
	case "token-create":
		u.createToken(w, r, v, name, here, again)
		return
	case "token-revoke":
		err, what = u.az.RevokeToken(ctx, c, f.Get("id")), "revoked"
	case "delete":
		if f.Get("step") != "perform" {
			u.confirmDelete(w, v, deletePage{Heading: "Delete service account " + name + "?", Action: here, Lines: []string{
				fmt.Sprintf("Every token of %s is revoked: %d. The jobs that use them fail from their next request.",
					name, tokenCount(u.az.Snapshot())[name]),
				"A name never changes: the same name created again is a new service account.",
			}})
			return
		}
		if u.changed(w, v, u.az.DeleteServiceAccount(ctx, c, name), here, again) {
			return
		}
		done(w, r, pathServiceAccounts, "deleted")
		return
	default:
		u.unknownAction(w, v, here)
		return
	}
	if u.changed(w, v, err, here, again) {
		return
	}
	done(w, r, here, what)
}

func (u *UI) serviceAccountPage(w http.ResponseWriter, r *http.Request, v *visit, name string, status int, problem string) {
	snap := u.az.Snapshot()
	a, _ := snap.ServiceAccount(name)
	here := pathServiceAccounts + "/" + name
	p := serviceAccountPage{Notice: notice(r), Problem: problem, Name: name, Description: a.Description, Disabled: a.Disabled,
		Created: when(a.CreatedAt), Updated: when(a.UpdatedAt), Owners: ownerChoices(snap, a.Owner),
		Groups: groupChoices(snap, a.Groups), HasNoOwner: a.Owner == "",
		Tokens:   u.tokenTable(v, name, here, "token-revoke"),
		NewToken: u.tokenForm(v, here),
	}
	u.render(w, status, "serviceaccount", view{Title: "Service account " + name, Nav: "service accounts", who: v, Page: p})
}

// Groups.

// groupsPage is the Groups page: the list and the creation form.
type groupsPage struct {
	Notice, Problem string
	Groups          []groupRow
}

type groupRow struct {
	Name, Description, Grants string
	Admin, Builtin            bool
	Members                   int
}

// groups is GET and POST /_admin/groups.
func (u *UI) groups(w http.ResponseWriter, r *http.Request, v *visit) {
	if r.Method == http.MethodGet {
		u.groupsPage(w, r, v, http.StatusOK, "")
		return
	}
	f := r.PostForm
	if f.Get("do") != "create" {
		u.unknownAction(w, v, pathGroups)
		return
	}
	name := strings.TrimSpace(f.Get("name"))
	err := u.az.CreateGroup(r.Context(), v.caller, name, f.Get("description"))
	if u.changed(w, v, err, pathGroups, func(problem string) { u.groupsPage(w, r, v, http.StatusBadRequest, problem) }) {
		return
	}
	done(w, r, pathGroups+"/"+name, "created")
}

func (u *UI) groupsPage(w http.ResponseWriter, r *http.Request, v *visit, status int, problem string) {
	snap := u.az.Snapshot()
	p := groupsPage{Notice: notice(r), Problem: problem}
	for _, g := range snap.Groups() {
		p.Groups = append(p.Groups, groupRow{Name: g.Name, Description: g.Description, Admin: g.Admin, Builtin: g.Builtin(),
			Grants: grantSummary(g.Grants), Members: len(snap.Members(g.Name))})
	}
	u.render(w, status, "groups", view{Title: "Groups", Nav: "groups", who: v, Page: p})
}

// grantSummary is a group's grants in one line: '*' first, then by repo.
func grantSummary(grants map[string]auth.Level) string {
	repos := make([]string, 0, len(grants))
	for repo := range grants {
		repos = append(repos, repo)
	}
	sort.Slice(repos, func(i, j int) bool {
		if (repos[i] == auth.AllRepos) != (repos[j] == auth.AllRepos) {
			return repos[i] == auth.AllRepos
		}
		return repos[i] < repos[j]
	})
	parts := make([]string, len(repos))
	for i, repo := range repos {
		parts[i] = repo + ": " + grants[repo].String()
	}
	return strings.Join(parts, ", ")
}

// groupPage is one group's page: the grants as a table of repos against
// levels ('*', the configured repos, then the dormant grants flagged), the
// admin flag, the members (§7.2). The anonymous group shows only what it may
// hold: read grants, no admin flag, no members (§4.2).
type groupPage struct {
	Notice, Problem      string
	Name, Description    string
	Admin, Builtin, Anon bool
	Grants               []grantRow
	Levels               []string
	Members              []choice
}

type grantRow struct {
	Repo, Format, Level string
	Dormant             bool
}

// grantPrefix names a grant's field in the grants form: "grant:<repo>".
const grantPrefix = "grant:"

// group is GET and POST /_admin/groups/<name>.
func (u *UI) group(w http.ResponseWriter, r *http.Request, v *visit) {
	name := strings.TrimPrefix(r.URL.Path, pathGroups+"/")
	here := pathGroups + "/" + name
	g, ok := u.az.Snapshot().Group(name)
	if !ok {
		u.fail(w, v, http.StatusNotFound, "Not found", fmt.Sprintf("There is no group %q.", name))
		return
	}
	if r.Method == http.MethodGet {
		u.groupPage(w, r, v, name, http.StatusOK, "")
		return
	}
	ctx, c, f := r.Context(), v.caller, r.PostForm
	again := func(problem string) { u.groupPage(w, r, v, name, http.StatusBadRequest, problem) }
	var err error
	switch f.Get("do") {
	case "grants":
		err = u.saveGrants(r, v, g)
	case "admin":
		err = u.az.SetGroupAdmin(ctx, c, name, f.Get("admin") != "")
	case "members":
		err = u.az.SetGroupMembers(ctx, c, name, f["member"])
	case "delete":
		if f.Get("step") != "perform" {
			var members []string
			for _, m := range u.az.Snapshot().Members(name) {
				members = append(members, m.Name)
			}
			u.confirmDelete(w, v, deletePage{Heading: "Delete group " + name + "?", Action: here, Lines: []string{
				"Its members lose what it grants, from their next request: " + orNone(members) + ".",
				"Its grants are gone: " + orNone(strings.Split(grantSummary(g.Grants), ", ")) + ".",
			}})
			return
		}
		if u.changed(w, v, u.az.DeleteGroup(ctx, c, name), here, again) {
			return
		}
		done(w, r, pathGroups, "deleted")
		return
	default:
		u.unknownAction(w, v, here)
		return
	}
	if u.changed(w, v, err, here, again) {
		return
	}
	done(w, r, here, "saved")
}

// saveGrants applies the grants form: each row whose level changed is one
// grant or one revocation, each audited on its own (group.grant,
// group.revoke), in the order of the repos. A refusal stops there, and what
// was saved before it stays: the page shown again says what is now true.
func (u *UI) saveGrants(r *http.Request, v *visit, g auth.Group) error {
	var repos []string
	for key := range r.PostForm {
		if repo, ok := strings.CutPrefix(key, grantPrefix); ok {
			repos = append(repos, repo)
		}
	}
	sort.Strings(repos)
	for _, repo := range repos {
		want := r.PostForm.Get(grantPrefix + repo)
		have, granted := g.Grants[repo]
		if want == "none" {
			if granted {
				if err := u.az.RevokeGrant(r.Context(), v.caller, g.Name, repo); err != nil {
					return err
				}
			}
			continue
		}
		lvl, err := auth.ParseLevel(want)
		if err != nil || lvl == auth.None {
			return invalidForm("%q is not a level: none, read, write or delete", want)
		}
		if granted && have == lvl {
			continue
		}
		if err := u.az.Grant(r.Context(), v.caller, g.Name, repo, lvl); err != nil {
			return err
		}
	}
	return nil
}

func (u *UI) groupPage(w http.ResponseWriter, r *http.Request, v *visit, name string, status int, problem string) {
	snap := u.az.Snapshot()
	g, _ := snap.Group(name)
	anon := name == auth.AnonymousGroup
	p := groupPage{Notice: notice(r), Problem: problem, Name: name, Description: g.Description, Admin: g.Admin,
		Builtin: g.Builtin(), Anon: anon, Levels: []string{"none", "read", "write", "delete"}}
	if anon {
		p.Levels = p.Levels[:2]
	}
	level := func(repo string) string {
		if lvl, ok := g.Grants[repo]; ok {
			return lvl.String()
		}
		return "none"
	}
	p.Grants = append(p.Grants, grantRow{Repo: auth.AllRepos, Level: level(auth.AllRepos)})
	configured := map[string]bool{}
	if u.d.Config != nil {
		for _, repo := range u.d.Config.Repos {
			configured[repo.Name] = true
			p.Grants = append(p.Grants, grantRow{Repo: repo.Name, Format: repo.Format, Level: level(repo.Name)})
		}
	}
	var dormant []string
	for repo := range g.Grants {
		if repo != auth.AllRepos && !configured[repo] {
			dormant = append(dormant, repo)
		}
	}
	sort.Strings(dormant)
	for _, repo := range dormant {
		p.Grants = append(p.Grants, grantRow{Repo: repo, Level: level(repo), Dormant: true})
	}
	if !anon {
		for _, usr := range snap.Users() {
			p.Members = append(p.Members, choice{Name: usr.Name, Checked: slices.Contains(usr.Groups, name)})
		}
		for _, a := range snap.ServiceAccounts() {
			p.Members = append(p.Members, choice{Name: a.Name, Checked: slices.Contains(a.Groups, name)})
		}
	}
	u.render(w, status, "group", view{Title: "Group " + name, Nav: "groups", who: v, Page: p})
}
