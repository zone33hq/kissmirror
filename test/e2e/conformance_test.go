//go:build e2e

package e2e

import (
	"bufio"
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// The OCI distribution-spec conformance suite (Plan S ruling S19): its
// released v1.1.1, built from its tag in a pinned Go image, run against the
// real binary with a hosted oci repo, its four workflows (pull, push,
// content discovery, content management). Its namespaces are two images of
// the one hosted repo, so that its cross-repository mount is a mount inside
// the repo (201); nothing is mounted automatically, so its mount without
// `from` is a 202 (OCI_AUTOMATIC_CROSSMOUNT=0). It runs in `make e2e` and on
// its own as `make conformance`: the suite itself takes a few seconds, its
// first build a minute (the module and build caches then live in a docker
// volume).

const (
	// conformanceGo is the image the suite is built and run in, pinned by
	// its index digest (every platform).
	conformanceGo = "golang:1.26@sha256:6c2a5538f964f1c82f97ad14988bf05de100d922d159d0e398b54c7b0ca0c6c9"
	// conformanceTag and conformanceCommit are the release the suite is
	// built from, and the commit that tag must name.
	conformanceSource = "https://github.com/opencontainers/distribution-spec"
	conformanceTag    = "v1.1.1"
	conformanceCommit = "a139cc423184af6078077b9b7ee336eddbd03f8f"
	// conformanceCache is the docker volume of the Go module and build
	// caches, so that a second run builds nothing.
	conformanceCache = "kissmirror-e2e-conformance-cache"
	// conformanceRepo is the hosted oci repo the suite pushes to.
	conformanceRepo = "conformance"
	// conformanceMinPassed is the fewest specs v1.1.1 passes against a
	// registry that does all four workflows: 74 of its 79 run here (the five
	// others are skipped by configuration, as against the reference
	// registries). Fewer means the suite ran less than it should.
	conformanceMinPassed = 74
)

func TestOCIConformance(t *testing.T) {
	ok, why := dockerAvailable()
	if !ok {
		if os.Getenv("KISSMIRROR_E2E_REQUIRE") == "1" {
			t.Fatalf("KISSMIRROR_E2E_REQUIRE=1 and %s", why)
		}
		t.Skipf("skipping the conformance suite: %s", why)
	}
	if os.Getenv("KISSMIRROR_E2E_TIER") == "edge" {
		t.Skip("the edge tier runs the development releases' rows alone")
	}
	if os.Getenv("KISSMIRROR_E2E_TIER") == "quick" {
		// The quick tier never needs the network (matrix.yaml), and the
		// suite's first build clones it and fetches its modules: `make e2e`
		// and `make conformance` run it, once each (Plan S lane E).
		t.Skip("the quick tier needs no network, and the conformance suite's first build does: make e2e and make conformance run it")
	}
	dir := t.TempDir()
	out := filepath.Join(dir, "out")
	if err := os.MkdirAll(out, 0o777); err != nil {
		t.Fatal(err)
	}
	// Built first: a build that fails says nothing about the binary.
	start := time.Now()
	build := fmt.Sprintf(`set -e
git clone -q --depth 1 --branch %s %s /src
test "$(git -C /src rev-parse HEAD)" = %s
cd /src/conformance
CGO_ENABLED=0 go test -c -o /out/conformance.test
chmod -R a+rwX /out`, conformanceTag, conformanceSource, conformanceCommit)
	if text, code := conformanceDocker(t, "-v", out+":/out", "-v", conformanceCache+":/cache",
		"-e", "GOCACHE=/cache/build", "-e", "GOMODCACHE=/cache/mod", conformanceGo, "sh", "-c", build); code != 0 {
		t.Fatalf("building the conformance suite %s failed (%d):\n%s", conformanceTag, code, text)
	}
	t.Logf("the conformance suite %s (%s) built in %s", conformanceTag, conformanceCommit[:12], time.Since(start).Round(time.Second))

	in := startConformance(t, dir)
	for _, args := range [][]string{
		{"group", "create", "e2e-conformance", "--description", "the conformance suite"},
		{"group", "grant", "e2e-conformance", conformanceRepo, "delete"},
		{"sa", "create", "e2e-conformance", "--description", "the conformance suite"},
		{"sa", "groups", "e2e-conformance", "e2e-conformance"},
	} {
		in.cli(t, args...)
	}
	token := in.cli(t, "token", "create", "e2e-conformance", "--name", "conformance "+conformanceTag)

	host, netArgs := in.addr, []string{"--network", "host"}
	if runtime.GOOS != "linux" {
		_, port, _ := net.SplitHostPort(in.addr)
		host, netArgs = "host.docker.internal:"+port, []string{"--add-host=host.docker.internal:host-gateway"}
	}
	env := []string{
		"OCI_ROOT_URL=http://" + host,
		"OCI_NAMESPACE=" + conformanceRepo + "/conformance/repo1",
		"OCI_CROSSMOUNT_NAMESPACE=" + conformanceRepo + "/conformance/repo2",
		"OCI_USERNAME=e2e-conformance",
		"OCI_PASSWORD=" + token,
		"OCI_TEST_PULL=1", "OCI_TEST_PUSH=1", "OCI_TEST_CONTENT_DISCOVERY=1", "OCI_TEST_CONTENT_MANAGEMENT=1",
		"OCI_HIDE_SKIPPED_WORKFLOWS=0", "OCI_DEBUG=0",
		"OCI_DELETE_MANIFEST_BEFORE_BLOBS=0", "OCI_AUTOMATIC_CROSSMOUNT=0",
		"OCI_REPORT_DIR=/out",
	}
	args := append([]string{}, netArgs...)
	for _, e := range env {
		args = append(args, "-e", e)
	}
	args = append(args, "-v", out+":/out", "-w", "/out", conformanceGo, "sh", "-c", "/out/conformance.test -test.v; code=$?; chmod -R a+rwX /out; exit $code")
	start = time.Now()
	text, code := conformanceDocker(t, args...)
	took := time.Since(start).Round(100 * time.Millisecond)

	passed, failed, skipped, err := junitCounts(filepath.Join(out, "junit.xml"))
	if err != nil {
		t.Fatalf("the suite's report: %v (exit %d)\n%s", err, code, text)
	}
	t.Logf("conformance %s: %d passed, %d failed, %d skipped in %s", conformanceTag, passed, len(failed), skipped, took)
	if code != 0 || len(failed) > 0 || passed < conformanceMinPassed {
		t.Fatalf("the conformance suite %s failed (exit %d, %d passed, want %d): %s\n%s\n%s",
			conformanceTag, code, passed, conformanceMinPassed, strings.Join(failed, "; "), text, in.log.String())
	}
}

// conformanceDocker runs docker with args, and returns its output and exit
// code; a docker that cannot start is fatal.
func conformanceDocker(t *testing.T, args ...string) (string, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", append([]string{"run", "--rm"}, args...)...)
	b, err := cmd.CombinedOutput()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return string(b), ee.ExitCode()
		}
		t.Fatalf("docker %s: %v\n%s", strings.Join(args, " "), err, b)
	}
	return string(b), 0
}

// junitCounts reads the suite's junit.xml: how many specs passed, the names
// of those that failed, and how many were skipped.
func junitCounts(path string) (passed int, failed []string, skipped int, err error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, nil, 0, err
	}
	var doc struct {
		Suites []struct {
			Cases []struct {
				Name    string    `xml:"name,attr"`
				Failure *struct{} `xml:"failure"`
				Error   *struct{} `xml:"error"`
				Skipped *struct{} `xml:"skipped"`
			} `xml:"testcase"`
		} `xml:"testsuite"`
	}
	if err := xml.Unmarshal(b, &doc); err != nil {
		return 0, nil, 0, err
	}
	for _, s := range doc.Suites {
		for _, c := range s.Cases {
			switch {
			case c.Failure != nil || c.Error != nil:
				failed = append(failed, c.Name)
			case c.Skipped != nil:
				skipped++
			case strings.HasPrefix(c.Name, "OCI Distribution Conformance Tests"):
				passed++
			}
		}
	}
	return passed, failed, skipped, nil
}

// startConformance runs the binary on an instance of one hosted oci repo
// and nothing else: no proxy repo, so no oci.default_repo (Plan S ruling
// S32). It returns the instance, with its address and its admin listener's.
func startConformance(t *testing.T, dir string) *instance {
	t.Helper()
	in := &instance{data: filepath.Join(dir, "data")}
	cfgPath := filepath.Join(dir, "kissmirror.yaml")
	cfg := fmt.Sprintf(`# Generated by test/e2e for the OCI conformance suite.
listen: "0.0.0.0:0"
admin_listen: "127.0.0.1:0"
data: %q
dashboard: false
shutdown_drain: 0s
log: { level: info, format: json }
repos:
  %s:
    type: hosted
    format: oci
`, in.data, conformanceRepo)
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, binary(t), "serve", "--config", cfgPath, "--allow-case-insensitive-fs")
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout = io.Discard
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	type listening struct{ Msg, Addr, Admin string }
	listened, done := make(chan listening, 1), make(chan struct{})
	var once sync.Once
	go func() {
		defer close(done)
		sc := bufio.NewScanner(stderr)
		sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
		for sc.Scan() {
			line := sc.Text()
			in.logMu.Lock()
			in.log.WriteString(line + "\n")
			in.logMu.Unlock()
			var rec listening
			if json.Unmarshal([]byte(line), &rec) == nil && rec.Msg == "listening" {
				once.Do(func() { listened <- rec })
			}
		}
	}()
	t.Cleanup(func() {
		cancel()
		<-done
		_ = cmd.Wait()
	})
	select {
	case rec := <-listened:
		_, port, err1 := net.SplitHostPort(rec.Addr)
		_, adminPort, err2 := net.SplitHostPort(rec.Admin)
		if err1 != nil || err2 != nil {
			t.Fatalf("the listening line %+v", rec)
		}
		in.addr, in.admin = "127.0.0.1:"+port, "127.0.0.1:"+adminPort
	case <-done:
		t.Fatalf("kissmirror serve exited before it listened:\n%s", in.log.String())
	case <-time.After(30 * time.Second):
		t.Fatal("kissmirror serve never logged a listening address")
	}
	in.waitHealthy(t)
	return in
}
