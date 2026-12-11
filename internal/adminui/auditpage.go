package adminui

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/authz"
)

// accessPage is the Access page (auth spec §7.2): a user, a service account
// or a token id, and its effective rights per repo with the group that
// grants each, as authz.Access reports them (the CLI and MCP show the same).
type accessPage struct {
	Target string
	Report *authz.AccessReport
	Kind   string
	Scope  string
	Rows   []rightRow
}

// access is GET /_admin/access.
func (u *UI) access(w http.ResponseWriter, r *http.Request, v *visit) {
	p := accessPage{Target: strings.TrimSpace(r.URL.Query().Get("target"))}
	if p.Target != "" {
		rep, err := u.az.Access(v.caller, p.Target)
		if err != nil {
			u.authFailed(w, v, err, pathAccess)
			return
		}
		p.Report = &rep
		p.Kind = strings.ReplaceAll(string(rep.Principal.Kind), "_", " ")
		if rep.Principal.TokenID != "" {
			p.Scope = auth.ScopeText(rep.Principal.ReadOnly, rep.Principal.Repos)
		}
		for _, ra := range rep.Repos {
			p.Rows = append(p.Rows, rightRow{Repo: ra.Repo, Format: ra.Format, Hosted: ra.Hosted, Level: ra.Level.String(), Group: ra.Group})
		}
	}
	u.render(w, http.StatusOK, "access", view{Title: "Access", Nav: "access", who: v, Page: p})
}

// auditView is the Audit page (§8.5): the records newest first, filtered by
// actor, action (a prefix when it ends with '.'), result and dates, in pages
// of 100, and the daily files to download.
type auditView struct {
	Actor, Action, Result string
	Since, Until          string
	Results               []string
	Rows                  []auditRow
	// Older is the next page's address, "" on the last; Newest the first
	// page's, "" on the first.
	Older, Newest string
	Days          []string
	Problem       string
	NoLog         bool
}

type auditRow struct {
	Time                                                 string
	Seq                                                  uint64
	Actor, Kind, Via, IP, Action, Target, Result, Detail string
	Count                                                int
	Warn                                                 bool
}

// maxDays is how many daily files the page offers: a month. Older ones are
// on disk, and `kissmirror audit` reads them all.
const maxDays = 31

// auditPage is GET /_admin/audit. Reading the log is request-logged, not
// audited (§8.2).
func (u *UI) auditPage(w http.ResponseWriter, r *http.Request, v *visit) {
	q := r.URL.Query()
	p := auditView{Actor: strings.TrimSpace(q.Get("actor")), Action: strings.TrimSpace(q.Get("action")),
		Result: q.Get("result"), Since: q.Get("since"), Until: q.Get("until"),
		Results: []string{audit.ResultOK, audit.ResultRefused, audit.ResultFailed}, Days: u.auditDays()}
	status := http.StatusOK
	since, err1 := parseWhen(p.Since, false)
	until, err2 := parseWhen(p.Until, true)
	switch {
	case u.d.Audit == nil:
		p.NoLog = true
	case err1 != nil || err2 != nil:
		status, p.Problem = http.StatusBadRequest, "Since and until are dates (2026-09-25) or times (2026-09-25T14:03:11Z)."
	default:
		recs, next, err := u.d.Audit.Read(r.Context(), audit.Query{Actor: p.Actor, Action: p.Action, Result: p.Result,
			Since: since, Until: until, Cursor: q.Get("cursor"), Limit: audit.MaxPage})
		if err != nil {
			u.log.Error("adminui: the audit log could not be read", "err", err)
			status, p.Problem = http.StatusInternalServerError, "The audit log could not be read: "+err.Error()
			break
		}
		for _, rec := range recs {
			row := auditRow{Time: rec.TS.UTC().Format("2006-01-02 15:04:05.000"), Seq: rec.Seq, Actor: rec.Actor, Kind: rec.ActorKind,
				Via: rec.Via, IP: rec.IP, Action: rec.Action, Target: rec.Target, Result: rec.Result, Count: rec.Count,
				Warn: rec.Result != audit.ResultOK}
			if len(rec.Detail) > 0 {
				// Upstream-free, but typed by people: a JSON line, escaped
				// by the template like everything else.
				b, _ := json.Marshal(rec.Detail)
				row.Detail = string(b)
			}
			p.Rows = append(p.Rows, row)
		}
		page := func(cursor string) string {
			qq := url.Values{}
			for _, k := range []string{"actor", "action", "result", "since", "until"} {
				if val := q.Get(k); val != "" {
					qq.Set(k, val)
				}
			}
			if cursor != "" {
				qq.Set("cursor", cursor)
			}
			if len(qq) == 0 {
				return pathAudit
			}
			return pathAudit + "?" + qq.Encode()
		}
		if next != "" {
			p.Older = page(next)
		}
		if q.Get("cursor") != "" {
			p.Newest = page("")
		}
	}
	u.render(w, status, "audit", view{Title: "Audit", Nav: "audit", who: v, Page: p})
}

// parseWhen reads a filter's date or time. A date is a UTC day: since starts
// at its midnight, and until, which the log reads as exclusive, ends at the
// next one, so that "until 2026-09-25" includes that day, as a person means
// it.
func parseWhen(s string, until bool) (time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.DateOnly, s); err == nil {
		if until {
			t = t.Add(24 * time.Hour)
		}
		return t, nil
	}
	return time.Parse(time.RFC3339, s)
}

// auditDays are the daily files of the log, newest first, at most maxDays.
func (u *UI) auditDays() []string {
	if u.d.AuditDir == "" {
		return nil
	}
	entries, err := os.ReadDir(u.d.AuditDir)
	if err != nil {
		return nil
	}
	var days []string
	for _, e := range entries {
		if day, ok := strings.CutSuffix(e.Name(), auditExt); ok && e.Type().IsRegular() && validDay(day) {
			days = append(days, day)
		}
	}
	slices.Sort(days)
	slices.Reverse(days)
	if len(days) > maxDays {
		days = days[:maxDays]
	}
	return days
}

// auditExt is the daily files' extension (auth spec §8.4).
const auditExt = ".jsonl"

// validDay reports whether s is a date as the files are named: the name is
// built into a path, so nothing else may reach it.
func validDay(s string) bool {
	t, err := time.Parse(time.DateOnly, s)
	return err == nil && t.Format(time.DateOnly) == s
}

// auditFile is GET /_admin/audit/<day>.jsonl: one day's file as it is on
// disk, byte for byte, so that it can be compared with the SIEM's copy and
// checked with `kissmirror audit verify` elsewhere (§8.5).
func (u *UI) auditFile(w http.ResponseWriter, r *http.Request, v *visit) {
	name := strings.TrimPrefix(r.URL.Path, pathAudit+"/")
	day, ok := strings.CutSuffix(name, auditExt)
	notFound := func() {
		u.fail(w, v, http.StatusNotFound, "Not found", "There is no audit file for that day.")
	}
	if !ok || !validDay(day) || u.d.AuditDir == "" {
		notFound()
		return
	}
	f, err := os.Open(filepath.Join(u.d.AuditDir, day+auditExt))
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			u.log.Error("adminui: an audit file could not be opened", "day", day, "err", err)
		}
		notFound()
		return
	}
	defer f.Close()
	h := w.Header()
	h.Set("Content-Type", "application/x-ndjson")
	h.Set("Content-Disposition", fmt.Sprintf(`attachment; filename="kissmirror-audit-%s%s"`, day, auditExt))
	// The file is only ever appended to: what is read is a prefix of it,
	// whole lines but perhaps the last, which verify would say. A copy that
	// fails is a client gone or a truncated download: nobody left to tell.
	_, _ = io.Copy(w, f)
}
