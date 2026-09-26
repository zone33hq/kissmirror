package main

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/audit"
	"github.com/jonhicks/kissmirror/internal/auth"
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
	if err != nil || !strings.Contains(string(marker), `"format": 3`) && !strings.Contains(string(marker), `"format":3`) {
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

// authRun runs an identity command against a running instance's socket.
func authRun(in *instance, args ...string) (int, string, string) {
	return runCLI(append(args, "--admin", "http://"+in.adminAddr)...)
}
