package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/dashboard"
	"github.com/zone33hq/kissmirror/internal/mcp"
	"github.com/zone33hq/kissmirror/internal/metrics"
)

func init() {
	// A test that creates users hashes their passwords at the cost of one
	// iteration: the cost is the auth package's to test, not this one's.
	passwordIterations = 1
}

// auditOf reads every record of a data directory, oldest first.
func auditOf(t *testing.T, data string) []audit.Record {
	t.Helper()
	var all []audit.Record
	for cursor := ""; ; {
		page, next, err := audit.ReadDir(context.Background(), filepath.Join(data, "audit"), audit.Query{Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, page...)
		if next == "" {
			break
		}
		cursor = next
	}
	slices.Reverse(all)
	return all
}

func actions(recs []audit.Record) []string {
	var out []string
	for _, r := range recs {
		out = append(out, r.Action)
	}
	return out
}

// A first start after the upgrade (acceptance criterion 1): the marker is
// 3, auth/ holds the two built-in groups, the audit log records their
// creation and the start, and anonymous still reads every repo.
func TestServeStartsWithIdentitiesAndAnAuditLog(t *testing.T) {
	up := upstreamServing(t, map[string]string{"/a.txt": "hello"})
	data := t.TempDir()
	in := startServe(t, data, up.URL)
	if resp, body := in.get("/tools/a.txt"); resp.StatusCode != http.StatusOK || body != "hello" {
		t.Fatalf("anonymous: %d %q", resp.StatusCode, body)
	}
	_, metrics := in.get("/_metrics")
	for _, want := range []string{"kissmirror_audit_records_total 3\n", "kissmirror_audit_write_errors_total 0\n",
		`kissmirror_auth_requests_total{result="anonymous"}`, `kissmirror_tokens{state="active"} 0`} {
		if !strings.Contains(metrics, want) {
			t.Errorf("no %q in the metrics", want)
		}
	}
	in.stop()

	marker, err := os.ReadFile(filepath.Join(data, "kissmirror.json"))
	if err != nil || !strings.Contains(string(marker), `"format": 4`) && !strings.Contains(string(marker), `"format":4`) {
		t.Errorf("marker %s (%v)", marker, err)
	}
	for _, g := range []string{"anonymous", "admins"} {
		if _, err := os.Stat(filepath.Join(data, "auth", "groups", g+".json")); err != nil {
			t.Error(err)
		}
	}
	recs := auditOf(t, data)
	if got := actions(recs); !slices.Equal(got, []string{audit.ActionGroupCreate, audit.ActionGroupCreate, audit.ActionServeStart}) {
		t.Fatalf("audit: %v", got)
	}
	start := recs[2]
	if start.Actor != auth.SystemName || start.Via != audit.ViaSystem || start.Detail["version"] == nil ||
		len(start.Detail["config_hash"].(string)) != 64 {
		t.Errorf("serve.start %+v", start)
	}
	if !strings.Contains(in.log.String(), `"msg":"audit"`) {
		t.Error("the audit records are not on the log stream")
	}
}

// config.changed is written at a start whose configuration differs from the
// last serve.start's (§8.2); an unchanged one writes serve.start alone.
func TestServeRecordsAConfigurationChange(t *testing.T) {
	up := upstreamServing(t, nil)
	data := t.TempDir()
	startServe(t, data, up.URL).stop()
	startServe(t, data, up.URL).stop()
	startServeWith(t, data, up.URL, "dashboard: false").stop()
	got := actions(auditOf(t, data))
	want := []string{audit.ActionGroupCreate, audit.ActionGroupCreate, audit.ActionServeStart, audit.ActionServeStart,
		audit.ActionConfigChanged, audit.ActionServeStart}
	if !slices.Equal(got, want) {
		t.Fatalf("audit: %v\nwant %v", got, want)
	}
	recs := auditOf(t, data)
	changed := recs[4]
	if changed.Detail["from"] != recs[3].Detail["config_hash"] || changed.Detail["to"] != recs[5].Detail["config_hash"] {
		t.Errorf("config.changed %+v", changed)
	}
}

// A closed repo asks for a token; a service account's token made with the
// CLI reads it, and its last use is on its record after the shutdown
// (spec §4.3: the last uses are flushed at shutdown).
func TestServeWithATokenFromTheCLI(t *testing.T) {
	up := upstreamServing(t, map[string]string{"/a.txt": "hello"})
	data := t.TempDir()
	in := startServe(t, data, up.URL)
	for _, args := range [][]string{
		{"group", "revoke", "anonymous", "*"},
		{"group", "create", "builders"},
		{"group", "grant", "builders", "tools", "read"},
		{"sa", "create", "ci-build", "--description", "gitlab runners"},
		{"sa", "groups", "ci-build", "builders"},
	} {
		if code, out, errs := authRun(in, args...); code != 0 {
			t.Fatalf("%v: %d\n%s%s", args, code, out, errs)
		}
	}
	if resp, _ := in.get("/tools/a.txt"); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("closed: %d", resp.StatusCode)
	}
	code, secret, errs := authRun(in, "token", "create", "ci-build", "--name", "runners", "--expires", "30d")
	secret = strings.TrimSpace(secret)
	if code != 0 || !strings.HasPrefix(secret, "km_ci-build_") || strings.Contains(secret, "\n") {
		t.Fatalf("token create: %d %q %s", code, secret, errs)
	}
	req, _ := http.NewRequest(http.MethodGet, "http://"+in.addr+"/tools/a.txt", nil)
	req.SetBasicAuth("token", secret)
	resp, err := harnessClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("token: %d", resp.StatusCode)
	}
	in.stop()

	b, err := os.ReadFile(filepath.Join(data, "auth", "tokens", auth.TokenID(secret)+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var tok auth.Token
	if err := json.Unmarshal(b, &tok); err != nil {
		t.Fatal(err)
	}
	if tok.LastUsedAt.IsZero() || tok.LastUsedIP != "127.0.0.1" || time.Since(tok.LastUsedAt) > time.Minute {
		t.Errorf("last use %v from %q", tok.LastUsedAt, tok.LastUsedIP)
	}
	if strings.Contains(in.log.String(), secret) {
		t.Error("the secret is in the log")
	}
	for _, r := range auditOf(t, data) {
		if b, _ := json.Marshal(r); strings.Contains(string(b), secret) {
			t.Errorf("the secret is in an audit record: %s", b)
		}
	}
}

// A change kept without its record raises an event that names who changed
// what: an admin's alone, like the audit page (auth spec §6.5, §8.4). Not
// on the anonymous page or /_status, not in the MCP events of a reader's
// token; an admin's token sees it in both.
func TestServeShowsAnUnrecordedChangeToAdminsAlone(t *testing.T) {
	up := upstreamServing(t, nil)
	data := t.TempDir()
	var events *metrics.Events
	in := startServeHooks(t, data, serveYAML(data, up.URL, ""), serveHooks{events: func(e *metrics.Events) { events = e }})
	for _, args := range [][]string{
		{"group", "create", "readers"},
		{"group", "grant", "readers", "tools", "read"},
		{"sa", "create", "reader"},
		{"sa", "groups", "reader", "readers"},
		{"sa", "create", "ops"},
		{"sa", "groups", "ops", auth.AdminsGroup},
	} {
		if code, out, errs := authRun(in, args...); code != 0 {
			t.Fatalf("%v: %d\n%s%s", args, code, out, errs)
		}
	}
	secrets := map[string]string{}
	for _, owner := range []string{"reader", "ops"} {
		code, out, errs := authRun(in, "token", "create", owner, "--name", "t")
		if code != 0 {
			t.Fatalf("token create %s: %d %s", owner, code, errs)
		}
		secrets[owner] = strings.TrimSpace(out)
	}
	// What audit.Log hands OnUnrecorded when a revocation's record cannot
	// be written; no request can make the log fail, so the test raises it.
	events.Add(unrecordedEvent(audit.Record{Action: audit.ActionTokenRevoke, Target: "sa:ci/token:0a1b2c3d4e5f", Actor: "alice"}))
	const mark = "token.revoke of sa:ci/token:0a1b2c3d4e5f by alice"

	if _, body := in.get("/"); strings.Contains(body, mark) {
		t.Error("the anonymous page shows the unrecorded change")
	}
	if _, body := in.get("/_status"); strings.Contains(body, mark) {
		t.Error("the anonymous /_status shows the unrecorded change")
	}
	status := func(secret string) string {
		req, _ := http.NewRequest(http.MethodGet, "http://"+in.addr+"/_status", nil)
		req.Header.Set("Authorization", "Bearer "+secret)
		resp, err := harnessClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var b strings.Builder
		if _, err := io.Copy(&b, resp.Body); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	if strings.Contains(status(secrets["reader"]), mark) {
		t.Error("a reader's /_status shows the unrecorded change")
	}
	if !strings.Contains(status(secrets["ops"]), mark) {
		t.Error("an admin's /_status lacks the unrecorded change")
	}
	for who, want := range map[string]bool{"reader": false, "ops": true} {
		client := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, nil)
		s, err := client.Connect(context.Background(), &sdk.StreamableClientTransport{
			Endpoint: "http://" + in.addr + mcp.Path, HTTPClient: &http.Client{Transport: bearer{secrets[who]}},
			DisableStandaloneSSE: true, MaxRetries: -1,
		}, nil)
		if err != nil {
			t.Fatalf("MCP as %s: %v", who, err)
		}
		res, err := s.CallTool(context.Background(), &sdk.CallToolParams{Name: "events"})
		s.Close()
		if err != nil || res.IsError {
			t.Fatalf("events as %s: %v %+v", who, err, res)
		}
		raw, _ := json.Marshal(res.StructuredContent)
		var ev mcp.EventsOut
		if err := json.Unmarshal(raw, &ev); err != nil {
			t.Fatal(err)
		}
		got := slices.ContainsFunc(ev.Events, func(e dashboard.EventDoc) bool { return strings.Contains(e.Message, mark) })
		if got != want {
			t.Errorf("%s's MCP events show the unrecorded change: %v, want %v", who, got, want)
		}
	}
}

// bearer adds a token to every request, as an MCP client's --header does.
type bearer struct{ secret string }

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.secret)
	return http.DefaultTransport.RoundTrip(r)
}

// authRun runs an identity command against a running instance's socket.
func authRun(in *instance, args ...string) (int, string, string) {
	return runCLI(append(args, "--admin", "http://"+in.adminAddr)...)
}

// A store that holds records but lost its anonymous group recreates it with
// no grants (auth spec §5.2): every repo then needs a token. The start says
// so on the log and in an admin-only event (final review), since an
// instance that was open is now refusing every client that sends none.
func TestServeWarnsWhenAnonymousComesBackClosed(t *testing.T) {
	up := upstreamServing(t, map[string]string{"/a.txt": "hello"})
	data := t.TempDir()
	in := startServe(t, data, up.URL)
	if code, out, errs := authRun(in, "sa", "create", "ci"); code != 0 {
		t.Fatalf("sa create: %d\n%s%s", code, out, errs)
	}
	in.stop()
	// A first start creates anonymous open, and says nothing of it.
	if strings.Contains(in.log.String(), "every repo now needs a token") {
		t.Fatal("the first start warned that anonymous is closed")
	}
	if err := os.Remove(filepath.Join(data, "auth", "groups", "anonymous.json")); err != nil {
		t.Fatal(err)
	}

	var events *metrics.Events
	in = startServeHooks(t, data, serveYAML(data, up.URL, ""), serveHooks{events: func(e *metrics.Events) { events = e }})
	defer in.stop()
	if resp, _ := in.get("/tools/a.txt"); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous after a closed recreation: %d", resp.StatusCode)
	}
	const warning = "the anonymous group was missing and has been recreated with no grants: every repo now needs a token; grant anonymous read again if this instance was open"
	if !strings.Contains(in.log.String(), warning) || !strings.Contains(in.log.String(), `"level":"WARN"`) {
		t.Errorf("no warning on the log:\n%s", in.log.String())
	}
	i := slices.IndexFunc(events.Recent(), func(e metrics.Event) bool { return e.Message == warning })
	if i < 0 {
		t.Fatalf("no event: %+v", events.Recent())
	}
	if e := events.Recent()[i]; !e.AdminOnly || e.Level != "warn" {
		t.Errorf("event %+v, want an admin-only warning", e)
	}
	if _, body := in.get("/_status"); strings.Contains(body, "recreated with no grants") {
		t.Error("the anonymous /_status shows the admin-only event")
	}
}

// An audit directory found open to other users is made private at the start,
// which says so on the log as it does for auth/ (final review).
func TestServeTightensALooseAuditDirectory(t *testing.T) {
	up := upstreamServing(t, nil)
	data := t.TempDir()
	dir := filepath.Join(data, "audit")
	startServe(t, data, up.URL).stop()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	in := startServe(t, data, up.URL)
	in.stop()
	if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("audit/: %v, %v", fi.Mode().Perm(), err)
	}
	if !strings.Contains(in.log.String(), `"msg":"audit: a directory was open to other users; it is now 0700","path":"`+dir+`"`) {
		t.Errorf("no warning on the log:\n%s", in.log.String())
	}
}
