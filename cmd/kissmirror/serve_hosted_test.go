package main

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/zone33hq/kissmirror/internal/audit"
)

// serve builds the hosted service and gives it to the formats: a hosted raw
// repo takes a PUT with a token, serves it back, deletes it and keeps its
// tombstone, and every write is in the audit log through authz, with the
// publisher, the token and the key (hosted spec §6.1, §7.3).
func TestServeHostedRawRoundTrip(t *testing.T) {
	data := t.TempDir()
	in := startServeConfig(t, data, fmt.Sprintf(`listen: "127.0.0.1:0"
admin_listen: "127.0.0.1:0"
data: %q
shutdown_drain: 0s
repos:
  files:
    type: hosted
    format: raw
`, data))
	for _, args := range [][]string{
		{"group", "create", "publishers"},
		{"group", "grant", "publishers", "files", "delete"},
		// With a hosted repo configured, the metrics need read on every
		// repo, hosted ones included (Plan P ruling R6).
		{"group", "grant", "publishers", "*", "read"},
		{"sa", "create", "ci-build"},
		{"sa", "groups", "ci-build", "publishers"},
	} {
		if code, out, errs := authRun(in, args...); code != 0 {
			t.Fatalf("%v: %d\n%s%s", args, code, out, errs)
		}
	}
	code, secret, errs := authRun(in, "token", "create", "ci-build", "--name", "runners", "--expires", "30d")
	secret = strings.TrimSpace(secret)
	if code != 0 {
		t.Fatalf("token create: %d %s", code, errs)
	}
	do := func(method, path, body string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(method, "http://"+in.addr+path, strings.NewReader(body))
		req.SetBasicAuth("token", secret)
		resp, err := harnessClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if st, body := do(http.MethodPut, "/files/dir/f.txt", "KM-BYTES"); st != http.StatusCreated {
		t.Fatalf("PUT: %d %q", st, body)
	}
	if st, _ := do(http.MethodPut, "/files/dir/f.txt", "KM-BYTES"); st != http.StatusOK {
		t.Errorf("identical PUT: %d", st)
	}
	if st, body := do(http.MethodGet, "/files/dir/f.txt", ""); st != http.StatusOK || body != "KM-BYTES" {
		t.Errorf("GET: %d %q", st, body)
	}
	if st, _ := do(http.MethodDelete, "/files/dir/f.txt", ""); st != http.StatusNoContent {
		t.Errorf("DELETE: %d", st)
	}
	if st, _ := do(http.MethodPut, "/files/dir/f.txt", "KM-BYTES"); st != http.StatusConflict {
		t.Errorf("PUT over the tombstone: %d", st)
	}
	// Anonymous never writes, whatever the admission let through.
	req, _ := http.NewRequest(http.MethodPut, "http://"+in.addr+"/files/anon.txt", strings.NewReader("x"))
	if resp, err := harnessClient.Do(req); err != nil {
		t.Fatal(err)
	} else if resp.Body.Close(); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("anonymous PUT: %d", resp.StatusCode)
	}
	// The service's metrics are on the instance's registry.
	if st, body := do(http.MethodGet, "/_metrics", ""); st != http.StatusOK ||
		!strings.Contains(body, `kissmirror_hosted_uploads_total{repo="files",result="published"} 1`) {
		t.Errorf("metrics: %d\n%s", st, body)
	}
	in.stop()

	var got []string
	for _, r := range auditOf(t, data) {
		switch r.Action {
		case audit.ActionPublish, audit.ActionDelete:
			if r.Actor != "ci-build" || r.Target != "repo:files" || r.Detail["key"] != "dir/f.txt" || r.Detail["token"] == nil {
				t.Errorf("record %+v", r)
			}
			got = append(got, r.Action+" "+r.Result)
		}
	}
	if want := "publish ok|delete ok|publish refused"; strings.Join(got, "|") != want {
		t.Errorf("audit %q, want %q", strings.Join(got, "|"), want)
	}
}
