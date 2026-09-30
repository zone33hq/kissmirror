//go:build e2e

package e2e

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/test/e2e/fixture"
	"github.com/zone33hq/kissmirror/test/oldbin"
)

// upgradeEnv makes the open instance an upgraded one (auth spec acceptance
// criterion 1): its data directory is made by the format-2 binary, which
// serves one anonymous download, and only then opened by this build, which
// must upgrade it and keep every anonymous row passing.
const upgradeEnv = "KISSMIRROR_E2E_UPGRADE"

// prepareWithOldBinary runs the format-2 binary on the instance's
// configuration until it has served one file, then stops it.
func (in *instance) prepareWithOldBinary(t *testing.T, cfgPath string) {
	t.Helper()
	old := oldbin.ForFormat(t, repoRoot(t), 2)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, old, "serve", "--config", cfgPath, "--allow-case-insensitive-fs")
	cmd.Env = append(os.Environ(), passwordEnv+"="+internalPassword, registryEnv+"="+registryPassword, npmTokenEnv+"="+npmToken)
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	addr := ""
	sc := bufio.NewScanner(stderr)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for addr == "" && sc.Scan() {
		var rec struct{ Msg, Addr, Repo string }
		if json.Unmarshal(sc.Bytes(), &rec) == nil && rec.Msg == "listening" && rec.Repo == "" {
			addr = rec.Addr
		}
	}
	if addr == "" {
		cmd.Process.Kill()
		cmd.Wait()
		t.Fatal("the format-2 binary never listened")
	}
	go func() {
		for sc.Scan() {
		}
	}()
	_, port, _ := net.SplitHostPort(addr)
	resp, err := http.Get("http://127.0.0.1:" + port + "/raw/" + fixture.RawExamplePath)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("the format-2 binary answered %d", resp.StatusCode)
	}
	cmd.Process.Signal(syscall.SIGTERM)
	if err := cmd.Wait(); err != nil {
		t.Fatalf("the format-2 binary did not stop cleanly: %v", err)
	}
	if got := dataFormat(t, in.data); got != 2 {
		t.Fatalf("the format-2 binary wrote format %d", got)
	}
	t.Logf("the open instance's data directory was made by %s", old)
}

// assertUpgraded is what the upgrade must have done before any row runs:
// the marker is the current format (4 since hosted repositories, hosted
// spec §5.1), and anonymous reads every repo, as the only grant it has.
func (in *instance) assertUpgraded(t *testing.T) {
	t.Helper()
	if got := dataFormat(t, in.data); got != 4 {
		t.Fatalf("after the upgrade the data directory is format %d, want 4", got)
	}
	b, err := os.ReadFile(filepath.Join(in.data, "auth", "groups", auth.AnonymousGroup+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var g struct {
		Grants map[string]string `json:"grants"`
	}
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	if g.Grants[auth.AllRepos] != "read" || len(g.Grants) != 1 {
		t.Fatalf("anonymous's grants after the upgrade: %v, want *: read alone", g.Grants)
	}
}

// dataFormat is the data directory's format, from its marker.
func dataFormat(t *testing.T, data string) int {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(data, "kissmirror.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct{ Format int }
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	return doc.Format
}
