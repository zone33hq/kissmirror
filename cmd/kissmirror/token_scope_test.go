package main

import (
	"net/http"
	"strings"
	"testing"
)

// hostedYAML is startServeWith's configuration with a hosted raw repo,
// uploads, beside the proxy one.
func hostedYAML(data, upURL string) string {
	return serveYAML(data, upURL, "") + `  uploads:
    type: hosted
    format: raw
`
}

// A token's repos from the CLI (hosted spec §7.2): --repos on create, the
// scope and the repos that are not configured on list, on create's
// confirmation and on access; the scope in token.create's record; a request
// outside the scope is a 403, audited.
func TestTokenReposFromTheCLI(t *testing.T) {
	up := upstreamServing(t, map[string]string{"/a.txt": "hello"})
	data := t.TempDir()
	in := startServeConfig(t, data, hostedYAML(data, up.URL))
	for _, args := range [][]string{
		{"sa", "create", "ci"},
		{"sa", "groups", "ci", "admins"},
	} {
		if code, out, errs := authRun(in, args...); code != 0 {
			t.Fatalf("%v: %d %s%s", args, code, out, errs)
		}
	}
	code, secret, errs := authRun(in, "token", "create", "ci", "--repos", "uploads, later,uploads", "--read-only")
	secret = strings.TrimSpace(secret)
	if code != 0 || !strings.HasPrefix(secret, "km_ci_") {
		t.Fatalf("token create: %d %q %s", code, secret, errs)
	}
	for _, want := range []string{"read-only, repos: later,uploads", "not configured, so the token reaches nothing there until they are: later"} {
		if !strings.Contains(errs, want) {
			t.Errorf("create's confirmation has no %q:\n%s", want, errs)
		}
	}
	code, out, _ := authRun(in, "token", "list")
	if code != 0 || !strings.Contains(out, "read-only, repos: later,uploads (not configured: later)") {
		t.Fatalf("token list: %d\n%s", code, out)
	}
	tokenID := strings.Fields(strings.Split(out, "\n")[1])[0]
	code, out, _ = authRun(in, "access", tokenID)
	for _, want := range []string{"token " + tokenID + " of service account ci, read-only, repos: later,uploads", "uploads (hosted)", "later (unknown repo, in the token's repos)", "admin: no"} {
		if code != 0 || !strings.Contains(out, want) {
			t.Errorf("access: no %q in\n%s", want, out)
		}
	}
	code, out, _ = authRun(in, "audit", "--action", "token.create", "--json")
	if code != 0 || !strings.Contains(out, `"repos":["later","uploads"]`) {
		t.Errorf("token.create's record: %s", out)
	}
	if code, _, errs := authRun(in, "token", "create", "ci", "--repos", "Uploads"); code == 0 || !strings.Contains(errs, `"Uploads" is not a repo name`) {
		t.Errorf("an invalid scope: %d %s", code, errs)
	}

	req, _ := http.NewRequest(http.MethodGet, "http://"+in.addr+"/tools/a.txt", nil)
	req.Header.Set("Authorization", "Bearer "+secret)
	resp, err := harnessClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("outside the scope: %d", resp.StatusCode)
	}
	code, out, _ = authRun(in, "audit", "--action", "auth.refused", "--json")
	if code != 0 || !strings.Contains(out, `"target":"repo:tools"`) {
		t.Errorf("the refusal's record: %s", out)
	}
}

// Purge and invalidate of a hosted repo from the CLI are refused with the
// sentence that says what to do instead (Plan P ruling R9).
func TestAdminPurgeRefusesAHostedRepo(t *testing.T) {
	up := upstreamServing(t, nil)
	data := t.TempDir()
	in := startServeConfig(t, data, hostedYAML(data, up.URL))
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"purge", "uploads", "--all"}, "repo uploads is hosted: delete with DELETE /uploads/<path> (the delete level), which leaves a tombstone"},
		{[]string{"invalidate", "uploads"}, "repo uploads is hosted: its objects are originals with no upstream to revalidate against"},
	} {
		code, out, errs := adminRun(t, in, c.args...)
		if code == 0 || !strings.Contains(errs, c.want) {
			t.Errorf("%v: %d %s %s", c.args, code, out, errs)
		}
	}
	code, out, _ := authRun(in, "audit", "--action", "purge", "--json")
	if code != 0 || strings.Contains(out, `"result":"ok"`) || !strings.Contains(out, `"result":"failed"`) {
		t.Errorf("the purge's records: %s", out)
	}
}
