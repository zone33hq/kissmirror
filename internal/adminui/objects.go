package adminui

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zone33hq/kissmirror/internal/admin"
	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/dashboard"
)

// listing is the objects page and the search page (§5): the filters, the
// rows with their checkboxes, and the four actions below the table.
type listing struct {
	// From is "objects" or "search": the confirmation needs to know what
	// "everything matching" means, a glob or a search's matches.
	From                    string
	Repo, Upstream, Glob, Q string
	Limit                   int
	Walk                    bool
	// Source is where the rows came from, "index" or "store".
	Source string
	Rows   []objectRow
	// Full says that the listing filled its limit: there may be more.
	Full bool
	// Problem is a line about the query itself, such as a limit out of
	// bounds; the page is answered 400 with the filters to correct it.
	Problem string
	// Repos is the objects page's repo picker, shown when no repo was
	// given: a listing needs one (§5). It lists the repos the caller reads.
	Repos []string
	// Invalidate and Purge are the actions the caller's level allows (auth
	// spec §4.2: write, delete): on the repo listed, or on at least one
	// repo of a search's rows. Without either there is nothing to select.
	Invalidate, Purge bool
}

// objectRow is one row. Value is the checkbox's value: the object's repo,
// upstream and key, and its size for the confirmation's total, as a query
// string, which is unambiguous whatever characters a key holds.
type objectRow struct {
	Value                                       string
	Repo, Upstream, Key, Kind, Size, LastAccess string
	Hits                                        int64
}

// objects is GET /_admin/objects.
func (u *UI) objects(w http.ResponseWriter, r *http.Request, v *visit) {
	q := r.URL.Query()
	p := listing{From: "objects", Repo: q.Get("repo"), Upstream: q.Get("upstream"), Glob: q.Get("glob"), Walk: walkAsked(q.Get("walk"))}
	pv := view{Title: "Objects", Nav: "objects", who: v}
	if p.Repo == "" {
		p.Limit, p.Repos = defaultLimit, u.repoNames(v)
		pv.Page = p
		u.render(w, http.StatusOK, "objects", pv)
		return
	}
	if p.Limit, p.Problem = limitOf(q.Get("limit")); p.Problem != "" {
		pv.Page = p
		u.render(w, http.StatusBadRequest, "objects", pv)
		return
	}
	res, err := u.svc(v).Objects(r.Context(), admin.ObjectsQuery{
		Repo: p.Repo, Upstream: p.Upstream, Glob: p.Glob, Limit: p.Limit, Walk: p.Walk,
	})
	if err != nil {
		u.serviceFailed(w, v, err, withWalk(r), pathObjects)
		return
	}
	p.fill(res, v)
	pv.Page = p
	u.render(w, http.StatusOK, "objects", pv)
}

// search is GET /_admin/search: q across every repo, with the same rows and
// the same actions as the objects page (§5).
func (u *UI) search(w http.ResponseWriter, r *http.Request, v *visit) {
	q := r.URL.Query()
	p := listing{From: "search", Q: q.Get("q"), Walk: walkAsked(q.Get("walk")), Limit: defaultLimit}
	pv := view{Title: "Search", Nav: "search", who: v}
	if p.Q == "" {
		pv.Page = p
		u.render(w, http.StatusOK, "search", pv)
		return
	}
	if p.Limit, p.Problem = limitOf(q.Get("limit")); p.Problem != "" {
		pv.Page = p
		u.render(w, http.StatusBadRequest, "search", pv)
		return
	}
	res, err := u.svc(v).Search(r.Context(), p.Q, p.Limit, p.Walk)
	if err != nil {
		u.serviceFailed(w, v, err, withWalk(r), pathSearch)
		return
	}
	p.fill(res, v)
	pv.Page = p
	u.render(w, http.StatusOK, "search", pv)
}

// fill turns the service's answer into rows, and offers the actions the
// visit's level allows on the rows' repos.
func (p *listing) fill(res admin.ObjectsResult, v *visit) {
	p.Source = res.Source
	p.Full = len(res.Objects) >= p.Limit
	// A hosted repo is never purged or invalidated (Plan P ruling R9), so
	// its objects offer neither.
	if p.Repo != "" {
		p.Invalidate, p.Purge = v.mayChange(p.Repo, auth.Write), v.mayChange(p.Repo, auth.Delete)
	}
	for _, o := range res.Objects {
		p.Invalidate = p.Invalidate || v.mayChange(o.Repo, auth.Write)
		p.Purge = p.Purge || v.mayChange(o.Repo, auth.Delete)
		row := objectRow{
			Value: url.Values{"repo": {o.Repo}, "upstream": {o.Upstream}, "key": {o.Key}, "size": {strconv.FormatInt(o.Size, 10)}}.Encode(),
			Repo:  o.Repo, Upstream: o.Upstream, Key: o.Key, Kind: o.Kind,
			Size: dashboard.HumanBytes(o.Size), Hits: o.Hits, LastAccess: "never",
		}
		if o.LastAccess != nil {
			row.LastAccess = o.LastAccess.UTC().Format(time.RFC3339)
		}
		if res.Source == "store" {
			// A walk reads sidecars, which do not record accesses: "never"
			// would be a lie.
			row.LastAccess = "unknown"
		}
		p.Rows = append(p.Rows, row)
	}
}

// repoNames is the objects page's picker: the configured repos, then the
// repos that are no longer configured but still hold objects, which the
// dashboard's document lists and which can still be purged (step-1 §11.2);
// of those, the ones the visit can read. A tunnel repo is never offered,
// even to a viewer granted it by name: it relays connections and holds no
// object (tunnel spec §6.3, §9.4).
func (u *UI) repoNames(v *visit) []string {
	var out []string
	tunnel := func(name string) bool {
		if u.d.Config == nil {
			return false
		}
		r := u.d.Config.Repo(name)
		return r != nil && r.Tunnel()
	}
	if u.d.Config != nil {
		for _, r := range u.d.Config.Repos {
			if v.reads(r.Name) && !r.Tunnel() {
				out = append(out, r.Name)
			}
		}
	}
	for _, r := range u.status(v).Repos {
		if !slices.Contains(out, r.Name) && !tunnel(r.Name) {
			out = append(out, r.Name)
		}
	}
	return out
}

// item is one selected object.
type item struct {
	Repo, Upstream, Key string
	Size                int64
}

// plan is an action as the forms describe it: what to do, and to what.
type plan struct {
	Purge bool
	// Matching is an objects page's "everything matching": a glob, or the
	// whole repo when there is none. A search's "everything matching" is
	// turned into a selection of its matches on the confirmation page.
	Matching                bool
	From                    string
	Repo, Upstream, Glob, Q string
	Items                   []item
	// Walk: the listing was a walk of the store, so the count and the action
	// walk it too, which is how they work while the index is rebuilt.
	Walk bool
}

// parsePlan reads a plan from a posted form, and says in a sentence what is
// wrong with one it cannot read.
func parsePlan(f url.Values) (plan, string) {
	p := plan{From: f.Get("from"), Repo: f.Get("repo"), Upstream: f.Get("upstream"), Glob: f.Get("glob"), Q: f.Get("q"), Walk: walkAsked(f.Get("walk"))}
	verb, scope, _ := strings.Cut(f.Get("do"), "-")
	switch verb {
	case "purge":
		p.Purge = true
	case "invalidate":
	default:
		return p, "The form does not say whether to purge or to invalidate."
	}
	if p.From != "objects" && p.From != "search" {
		return p, "The form does not say which list it came from."
	}
	switch scope {
	case "matching":
		p.Matching = true
		if p.From == "objects" && p.Repo == "" {
			return p, "Everything matching needs a repo."
		}
		if p.From == "search" && p.Q == "" {
			return p, "Everything matching needs a search."
		}
		return p, ""
	case "selected":
	default:
		return p, "The form does not say whether to act on the selection or on everything matching."
	}
	sel := f["sel"]
	if len(sel) == 0 {
		return p, "Nothing was selected. Tick the objects to act on, or use the buttons that act on everything matching."
	}
	if len(sel) > countCap {
		return p, fmt.Sprintf("At most %d objects can be selected at once.", countCap)
	}
	for _, v := range sel {
		q, err := url.ParseQuery(v)
		it := item{Repo: q.Get("repo"), Upstream: q.Get("upstream"), Key: q.Get("key")}
		if err != nil || it.Repo == "" || it.Upstream == "" || it.Key == "" {
			return p, "A selected object could not be read."
		}
		it.Size, _ = strconv.ParseInt(q.Get("size"), 10, 64)
		p.Items = append(p.Items, it)
	}
	return p, ""
}

// do is the form's "do" value for the plan.
func (p plan) do() string {
	verb, scope := "invalidate", "selected"
	if p.Purge {
		verb = "purge"
	}
	if p.Matching {
		scope = "matching"
	}
	return verb + "-" + scope
}

// fields are the plan as form fields: the Confirm form carries them to the
// second step, and the walk offer carries them back to the first.
func (p plan) fields() []field {
	out := []field{{"do", p.do()}, {"from", p.From}}
	for _, f := range []field{{"repo", p.Repo}, {"upstream", p.Upstream}, {"glob", p.Glob}, {"q", p.Q}} {
		if f.Value != "" {
			out = append(out, f)
		}
	}
	if p.Walk {
		out = append(out, field{"walk", "1"})
	}
	for _, it := range p.Items {
		out = append(out, field{"sel", url.Values{
			"repo": {it.Repo}, "upstream": {it.Upstream}, "key": {it.Key}, "size": {strconv.FormatInt(it.Size, 10)},
		}.Encode()})
	}
	return out
}

// back is the list the plan came from.
func (p plan) back() string {
	if p.From == "search" {
		return pathSearch + "?" + url.Values{"q": {p.Q}}.Encode()
	}
	q := url.Values{"repo": {p.Repo}}
	if p.Upstream != "" {
		q.Set("upstream", p.Upstream)
	}
	if p.Glob != "" {
		q.Set("glob", p.Glob)
	}
	if p.Walk {
		q.Set("walk", "1")
	}
	return pathObjects + "?" + q.Encode()
}

// field is one hidden form field.
type field struct{ Name, Value string }

// confirmPage is the first step of §5's two-step flow: what will be done,
// to what, how many, then Confirm or Back.
type confirmPage struct {
	Purge  bool
	Verb   string // "Purge" or "Invalidate"
	Effect string // what the verb does, in a sentence
	Scope  string // what it applies to, in words
	Repo   string // the repos concerned
	Count  string // "2 objects", "5000 or more objects"
	Bytes  string // "" when not known
	Note   string // a line about a bound that was reached
	Walk   bool
	Shown  []item // at most maxShown of the keys
	More   int    // how many more there are than Shown
	Fields []field
	Back   string
}

// resultPage is the second step's answer: what was done, what was skipped,
// and why an action stopped half way (§5).
type resultPage struct {
	Purge   bool
	Done    int
	Bytes   string
	Skipped int
	Stopped string
	Back    string
}

// confirm is POST /_admin/confirm. Without step=perform it is the first step
// and changes nothing; with it, it performs the plan it carries.
func (u *UI) confirm(w http.ResponseWriter, r *http.Request, v *visit) {
	p, problem := parsePlan(r.PostForm)
	if problem != "" {
		u.render(w, http.StatusBadRequest, "message", view{Title: "Nothing to confirm", who: v,
			Page: messagePage{Heading: "Nothing to confirm", Text: problem, Back: p.backIfKnown()}})
		return
	}
	if r.PostForm.Get("step") == "perform" {
		u.perform(w, r, v, p)
		return
	}
	u.review(w, r, v, p)
}

// refusal says why the visit may not carry the plan out, "" when it may: the
// level the action needs on every repo it names (auth spec §4.2). It is
// checked before anything is counted, so that a page does not offer a
// Confirm that authz would refuse; authz checks again, and audits the
// refusal, at the perform step. A search's everything-matching names its
// repos only once counted, and is checked as a selection then.
func (p plan) refusal(v *visit) string {
	need, verb := auth.Write, "invalidate"
	if p.Purge {
		need, verb = auth.Delete, "purge"
	}
	repos := []string{p.Repo}
	if !p.Matching {
		repos = nil
		for _, it := range p.Items {
			repos = append(repos, it.Repo)
		}
	} else if p.From == "search" {
		return ""
	}
	for _, repo := range repos {
		if !v.may(repo, need) {
			return fmt.Sprintf("%s may not %s in repo %s: that needs %s on it.", v.caller.Principal.Name, verb, repo, need)
		}
		if v.az.Hosted(repo) {
			return sentence(errors.New(invalidText(admin.RefuseHosted(verb, repo))))
		}
	}
	return ""
}

// mayChange reports whether the visit may purge (auth.Delete) or invalidate
// (auth.Write) in a repo: the level, on a repo that is not hosted.
func (v *visit) mayChange(repo string, lvl auth.Level) bool {
	return v.may(repo, lvl) && !v.az.Hosted(repo)
}

// backIfKnown is back, or the objects page when the form did not say where
// it came from.
func (p plan) backIfKnown() string {
	if p.From == "search" || (p.From == "objects" && p.Repo != "") {
		return p.back()
	}
	return pathObjects
}

// review renders the confirmation page. The count of a glob is the one the
// service reports, bounded like a listing: past countCap the page says "5000
// or more" and does not claim to know the bytes.
func (u *UI) review(w http.ResponseWriter, r *http.Request, v *visit, p plan) {
	if refusal := p.refusal(v); refusal != "" {
		u.render(w, http.StatusForbidden, "message", view{Title: "Refused", who: v,
			Page: messagePage{Heading: "Refused", Text: refusal, Back: p.back()}})
		return
	}
	c := confirmPage{Purge: p.Purge, Verb: "Invalidate", Walk: p.Walk, Back: p.back(),
		Effect: "the files stay; the next request for each is revalidated with its upstream"}
	if p.Purge {
		c.Verb, c.Effect = "Purge", "the files, their sidecars and their index rows are deleted; the next request fetches them again"
	}
	var bytes int64
	switch {
	case p.Matching && p.From == "objects":
		res, err := u.svc(v).Objects(r.Context(), admin.ObjectsQuery{
			Repo: p.Repo, Upstream: p.Upstream, Glob: p.Glob, Limit: countCap, Walk: p.Walk,
		})
		if err != nil {
			u.actionFailed(w, v, err, p)
			return
		}
		c.Repo = p.Repo
		c.Scope = "every object of repo " + p.Repo
		if p.Glob != "" {
			c.Scope = "the objects of repo " + p.Repo + " whose key matches " + p.Glob
		}
		if p.Upstream != "" {
			c.Scope += ", from upstream " + p.Upstream
		}
		for _, o := range res.Objects {
			bytes += o.Size
			if len(c.Shown) < maxShown {
				c.Shown = append(c.Shown, item{Repo: o.Repo, Upstream: o.Upstream, Key: o.Key})
			}
		}
		if res.Count == 0 {
			u.nothingToDo(w, v, p)
			return
		}
		c.More = res.Count - len(c.Shown)
		c.Count = countLine(res.Count)
		if res.Count >= countCap {
			c.Count = fmt.Sprintf("%d or more objects", countCap)
			c.More, bytes = 0, -1
			c.Note = fmt.Sprintf("The count stops at %d; Confirm acts on every object that matches.", countCap)
		}
	case p.Matching:
		// A search is not a glob the service can act on: its matches become
		// the selection, so that Confirm acts on exactly what this page
		// shows.
		res, err := u.svc(v).Search(r.Context(), p.Q, countCap, p.Walk)
		if err != nil {
			u.actionFailed(w, v, err, p)
			return
		}
		if len(res.Objects) == 0 {
			u.nothingToDo(w, v, p)
			return
		}
		for _, o := range res.Objects {
			p.Items = append(p.Items, item{Repo: o.Repo, Upstream: o.Upstream, Key: o.Key, Size: o.Size})
		}
		p.Matching = false
		if refusal := p.refusal(v); refusal != "" {
			u.render(w, http.StatusForbidden, "message", view{Title: "Refused", who: v,
				Page: messagePage{Heading: "Refused", Text: refusal, Back: p.back()}})
			return
		}
		c.Scope = fmt.Sprintf("the %s the search for %q matches", countLine(len(p.Items)), p.Q)
		if len(p.Items) >= countCap {
			c.Note = fmt.Sprintf("The search matches %d objects or more; Confirm acts on the first %d, the ones counted here.", countCap, countCap)
		}
		fallthrough
	default:
		if c.Scope == "" {
			c.Scope = "the " + countLine(len(p.Items)) + " selected"
		}
		c.Count = countLine(len(p.Items))
		var repos []string
		for _, it := range p.Items {
			bytes += it.Size
			if !slices.Contains(repos, it.Repo) {
				repos = append(repos, it.Repo)
			}
			if len(c.Shown) < maxShown {
				c.Shown = append(c.Shown, it)
			}
		}
		c.Repo = strings.Join(repos, ", ")
		c.More = len(p.Items) - len(c.Shown)
	}
	if bytes >= 0 {
		c.Bytes = dashboard.HumanBytes(bytes)
	}
	c.Fields = append(p.fields(), field{"step", "perform"})
	u.render(w, http.StatusOK, "confirm", view{Title: c.Verb + " " + c.Count, Nav: p.From, who: v, Page: c})
}

func (u *UI) nothingToDo(w http.ResponseWriter, v *visit, p plan) {
	u.render(w, http.StatusOK, "message", view{Title: "Nothing to do", Nav: p.From, who: v,
		Page: messagePage{Heading: "Nothing to do", Text: "Nothing matches any more.", Back: p.back()}})
}

// countLine is a count of objects in words.
func countLine(n int) string {
	if n == 1 {
		return "1 object"
	}
	return strconv.Itoa(n) + " objects"
}

// actionFailed is serviceFailed for the confirmation: while the index is
// rebuilt, the walk it offers is the same plan counted and performed over a
// walk of the store, posted back to the first step so that the operator sees
// the count again before confirming.
func (u *UI) actionFailed(w http.ResponseWriter, v *visit, err error, p plan) {
	if !p.Walk {
		if nr, ok := notReady(err); ok {
			walked := p
			walked.Walk = true
			nr.Fields, nr.Back = walked.fields(), p.back()
			u.render(w, http.StatusServiceUnavailable, "notready", view{Title: "Index rebuilding", Nav: p.From, who: v, Page: nr})
			return
		}
	}
	u.serviceFailed(w, v, err, "", p.back())
}

// perform is the second step: the plan, carried out. A selection is one
// request per (repo, upstream), each naming its keys exactly, so that a key
// is never looked for under an upstream it was not listed from.
func (u *UI) perform(w http.ResponseWriter, r *http.Request, v *visit, p plan) {
	if p.Matching && p.From == "search" {
		// The first step turns a search's matches into a selection; a form
		// that skips it has not been shown what it would act on.
		u.render(w, http.StatusBadRequest, "message", view{Title: "Nothing to confirm", who: v,
			Page: messagePage{Heading: "Nothing to confirm", Text: "A search's matches are confirmed from the confirmation page.", Back: p.back()}})
		return
	}
	res := resultPage{Purge: p.Purge, Back: p.back()}
	var bytes int64
	var err error
	if p.Matching {
		if p.Purge {
			req := admin.PurgeRequest{Repo: p.Repo, Upstream: p.Upstream, Glob: p.Glob, Walk: p.Walk}
			// No glob is the whole repo, which the API wants spelled out
			// as All, never as an empty pattern.
			req.All = p.Glob == ""
			var pr admin.PurgeResult
			pr, err = u.svc(v).Purge(r.Context(), req)
			res.Done, bytes = pr.Deleted, pr.Bytes
		} else {
			var ir admin.InvalidateResult
			ir, err = u.svc(v).Invalidate(r.Context(), admin.InvalidateRequest{Repo: p.Repo, Upstream: p.Upstream, Glob: p.Glob, Walk: p.Walk})
			res.Done = ir.Invalidated
		}
	} else {
		for _, g := range groups(p.Items) {
			if p.Purge {
				var pr admin.PurgeResult
				pr, err = u.svc(v).Purge(r.Context(), admin.PurgeRequest{Repo: g.repo, Upstream: g.upstream, Keys: g.keys, Walk: p.Walk})
				res.Done, bytes = res.Done+pr.Deleted, bytes+pr.Bytes
			} else {
				var ir admin.InvalidateResult
				ir, err = u.svc(v).Invalidate(r.Context(), admin.InvalidateRequest{Repo: g.repo, Upstream: g.upstream, Keys: g.keys, Walk: p.Walk})
				res.Done += ir.Invalidated
			}
			if err != nil {
				break
			}
		}
	}
	res.Bytes = dashboard.HumanBytes(bytes)
	u.log.Info("admin UI action", "action", p.do(), "repo", p.Repo, "upstream", p.Upstream, "glob", p.Glob,
		"selected", len(p.Items), "done", res.Done, "bytes", bytes, "walk", p.Walk, "client", u.clientAddr(r), "err", err)
	if err != nil {
		if res.Done == 0 {
			u.actionFailed(w, v, err, p)
			return
		}
		res.Stopped = err.Error()
		u.render(w, statusOf(err), "result", view{Title: "Stopped", Nav: p.From, who: v, Page: res})
		return
	}
	if !p.Matching && len(p.Items) > res.Done {
		res.Skipped = len(p.Items) - res.Done
	}
	u.render(w, http.StatusOK, "result", view{Title: "Done", Nav: p.From, who: v, Page: res})
}

// group is the keys of one (repo, upstream) of a selection.
type group struct {
	repo, upstream string
	keys           []string
}

// groups splits a selection by (repo, upstream), in the order the objects
// were listed, each object once.
func groups(items []item) []group {
	var out []group
	at := map[[2]string]int{}
	seen := map[item]bool{}
	for _, it := range items {
		it.Size = 0
		if seen[it] {
			continue
		}
		seen[it] = true
		k := [2]string{it.Repo, it.Upstream}
		i, ok := at[k]
		if !ok {
			i = len(out)
			at[k] = i
			out = append(out, group{repo: it.Repo, upstream: it.Upstream})
		}
		out[i].keys = append(out[i].keys, it.Key)
	}
	return out
}
