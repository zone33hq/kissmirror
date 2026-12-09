//go:build e2e

package e2e

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/auth"
)

// The rows of auth spec §12.1. The closed instance is the open one's
// configuration in a data directory of its own, in front of the same
// fixtures, closed the way an operator closes one: with the CLI, through
// the admin socket (§7.3). A service account in a group that reads every
// repo holds the token the `auth: token` rows use; each `auth: revoked` row
// has a token of its own, revoked before the matrix starts, so that the
// 401 and the audit record the row caused are told apart from every
// other's.

const (
	// tokenEnv is where a row's container finds its token, and where the
	// guides' shell snippets and Dockerfiles read it (auth spec §11).
	tokenEnv = "KISSMIRROR_TOKEN"
	// matrixAccount and matrixGroup are the closed instance's identities.
	matrixAccount = "e2e-matrix"
	matrixGroup   = "e2e-matrix-readers"
)

// close takes the anonymous group's `*: read` away, which is what closes an
// upgraded instance (§4.2), and makes the matrix's tokens.
func (in *instance) close(t *testing.T, m *Matrix) {
	t.Helper()
	for _, args := range [][]string{
		{"group", "revoke", auth.AnonymousGroup, auth.AllRepos},
		{"group", "create", matrixGroup, "--description", "the client matrix: read on every repo"},
		{"group", "grant", matrixGroup, auth.AllRepos, "read"},
		{"sa", "create", matrixAccount, "--description", "the client matrix"},
		{"sa", "groups", matrixAccount, matrixGroup},
	} {
		in.cli(t, args...)
	}
	in.token = in.cli(t, "token", "create", matrixAccount, "--name", "client matrix")
	in.revoked = map[string]string{}
	for _, r := range m.Rows {
		if r.Auth != "revoked" {
			continue
		}
		secret := in.cli(t, "token", "create", matrixAccount, "--name", "revoked for "+r.ID)
		in.cli(t, "token", "revoke", auth.TokenID(secret))
		in.revoked[r.ID] = secret
	}

	// The instance is closed now, and the token opens it: checked here,
	// once, so that a row failing later is about its client.
	for _, c := range []struct {
		secret string
		want   int
	}{{"", http.StatusUnauthorized}, {in.token, http.StatusOK}} {
		req, _ := http.NewRequest(http.MethodGet, "http://"+in.addr+"/v2/", nil)
		if c.secret != "" {
			req.SetBasicAuth("token", c.secret)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != c.want {
			t.Fatalf("the closed instance's /v2/ answered %d with a token %v, want %d", resp.StatusCode, c.secret != "", c.want)
		}
	}
	t.Logf("closed %s: anonymous reads nothing, %s reads every repo with token %s", in.addr, matrixAccount, auth.TokenID(in.token))
}

// openProbeRepo is the oci repo anonymous may read while a `probe: mixed`
// row runs: another repo than the docker one the rows pull from with their
// login, on the same listener (auth spec §6.3).
const openProbeRepo = "ghcr"

// mixProbe lets anonymous read openProbeRepo until the row ends. The main
// listener then serves one oci repo open and one closed, and its probe
// answers 200 without credentials, since anonymous reads an oci repo there:
// a client with no login must be able to pull the open repo, and the probe
// is the first thing it asks.
func (in *instance) mixProbe(t *testing.T) {
	t.Helper()
	in.cli(t, "group", "grant", auth.AnonymousGroup, openProbeRepo, "read")
	t.Cleanup(func() { in.cli(t, "group", "revoke", auth.AnonymousGroup, openProbeRepo) })
	resp, err := http.Get("http://" + in.addr + "/v2/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("with anonymous reading %s, the probe answered %d", openProbeRepo, resp.StatusCode)
	}
}

// cli runs one identity command against this instance's admin socket and
// returns its standard output, trimmed: `token create` prints the secret
// alone there. The output is never logged, for that reason.
func (in *instance) cli(t *testing.T, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary(t), append(args, "--admin", "http://"+in.admin)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("kissmirror %s: %v\n%s", strings.Join(args, " "), err, stderr.String())
	}
	return strings.TrimSpace(stdout.String())
}

// forRow is the instance a row runs against.
func (in *instance) forRow(r *Row) *instance {
	if r.Format == "tunnel" {
		return in.tunnels.forRow(r)
	}
	if r.Auth != "" {
		return in.closed
	}
	return in
}

// secretFor is the token a row runs with on this instance, "" for an
// anonymous row.
func (in *instance) secretFor(r *Row) string {
	switch r.Auth {
	case "token":
		return in.token
	case "revoked":
		return in.revoked[r.ID]
	case "scoped":
		return in.scoped
	}
	return ""
}

// tokenEnv is what a row's docker command adds to its environment: the
// token, which `docker run -e KISSMIRROR_TOKEN` and the builds' secrets read
// by name.
func (in *instance) tokenEnv(r *Row) []string {
	if s := in.secretFor(r); s != "" {
		if r.hostedNPM() && in.writer != "" {
			return []string{tokenEnv + "=" + s, writeTokenEnv + "=" + in.writer}
		}
		return []string{tokenEnv + "=" + s}
	}
	return nil
}

// logLines are the instance's JSON log lines that keep returns true for.
func (in *instance) logLines(keep func(map[string]any) bool) []map[string]any {
	in.logMu.Lock()
	text := in.log.String()
	in.logMu.Unlock()
	var out []map[string]any
	sc := bufio.NewScanner(strings.NewReader(text))
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		var line map[string]any
		if json.Unmarshal(sc.Bytes(), &line) == nil && keep(line) {
			out = append(out, line)
		}
	}
	return out
}

// assertRevokedRefused is what a row with a revoked token must have caused
// besides its client's failure (auth spec §6.2, acceptance criterion 3): a
// 401 in the request log, naming the token, and an auth.failed record
// saying it was revoked. The log line is written once the answer is sent,
// so it is waited for.
func (in *instance) assertRevokedRefused(t *testing.T, r *Row) {
	t.Helper()
	id := auth.TokenID(in.revoked[r.ID])
	deadline := time.Now().Add(10 * time.Second)
	for {
		lines := in.logLines(func(l map[string]any) bool {
			return l["token"] == id && l["status"] == float64(http.StatusUnauthorized)
		})
		if len(lines) > 0 {
			t.Logf("the mirror refused the revoked token %s %d times, first on %v", id, len(lines), lines[0]["path"])
			break
		}
		if time.Now().After(deadline) {
			t.Errorf("no request line with status 401 names the revoked token %s", id)
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	n := 0
	for cursor := ""; ; {
		recs, next, err := audit.ReadDir(context.Background(), filepath.Join(in.data, "audit"),
			audit.Query{Action: audit.ActionAuthFailed, Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		for _, rec := range recs {
			if rec.Detail["token"] == id && rec.Detail["reason"] == "token revoked" {
				return
			}
		}
		n += len(recs)
		if next == "" {
			break
		}
		cursor = next
	}
	t.Errorf("no auth.failed record names the revoked token %s (%d auth.failed records)", id, n)
}

// assertCredentialsKept is acceptance criterion 9 over the whole matrix: no
// token a row sent reached any fixture upstream, in any header, decoded
// Basic credential or query (§6.4), and none is in the closed instance's
// log or its audit files. The last 43 characters are the secret part of a
// token, which any copy of it contains.
func (in *instance) assertCredentialsKept(t *testing.T) {
	t.Helper()
	c := in.closed
	secrets := map[string]string{"the matrix token": c.token}
	for id, s := range c.revoked {
		secrets["the revoked token of "+id] = s
	}
	if c.scoped != "" {
		secrets["the scoped token"] = c.scoped
	}
	if c.writer != "" {
		secrets["the npm writer's token"] = c.writer
	}
	type sent interface{ Containing(string) []string }
	fixtures := map[string]sent{
		"the public index": in.public, "the internal index": in.internal,
		"the public npm registry": in.npmPublic, "the internal npm registry": in.npmInternal,
		"registry 1": in.registries["1"], "registry 2": in.registries["2"], "registry 3": in.registries["3"], "the apt archive": in.apt,
		"the maven repositories": in.maven,
		"the Hugging Face Hub":   in.hub,
	}
	var audits []byte
	files, _ := filepath.Glob(filepath.Join(c.data, "audit", "*"))
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		audits = append(audits, b...)
	}
	if len(audits) == 0 {
		t.Error("the closed instance's audit log is empty")
	}
	c.logMu.Lock()
	logText := c.log.String()
	c.logMu.Unlock()
	for what, s := range secrets {
		tail := s[len(s)-43:]
		for name, f := range fixtures {
			if got := f.Containing(tail); len(got) > 0 {
				t.Errorf("%s reached %s: %d values", what, name, len(got))
			}
		}
		if strings.Contains(logText, tail) {
			t.Errorf("%s is in the closed instance's log", what)
		}
		if bytes.Contains(audits, []byte(tail)) {
			t.Errorf("%s is in the closed instance's audit log", what)
		}
	}
}

// assertNotInImage is the promise of every Dockerfile "with a token"
// snippet: the token is a BuildKit secret, in no layer's history, no build
// argument and no configuration of the image that ships.
func assertNotInImage(t *testing.T, tag, image, token string) {
	t.Helper()
	for _, args := range [][]string{
		{"history", "--no-trunc", "--format", "{{.CreatedBy}}", image},
		{"image", "inspect", image},
	} {
		out, code := dockerQuiet(t, args...)
		if code != 0 {
			t.Errorf("[%s] docker %s exited %d", tag, args[0], code)
			continue
		}
		if strings.Contains(out, token) {
			t.Errorf("[%s] the token is in the output of docker %s", tag, strings.Join(args[:len(args)-1], " "))
		}
	}
}

// dockerQuiet runs a docker command whose output is only searched, never
// logged: it may hold what a failure must not print.
func dockerQuiet(t *testing.T, args ...string) (string, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return string(out), ee.ExitCode()
		}
		t.Fatalf("docker %s: %v", args[0], err)
	}
	return string(out), 0
}
