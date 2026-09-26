//go:build bench

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The benchmark with a token (auth spec §12.1, acceptance criterion 8)
// against the real binary: anonymous closed with the CLI, a service
// account's token read from KISSMIRROR_TOKEN on every request of the seed,
// the run and the scrape. Without it the mirror refuses the files; with it
// the run sees hits only, and the mirror's metrics are readable to it. The
// figure itself is `make bench` with TOKEN=1, beside the anonymous one.
func TestRunWithATokenAgainstAClosedInstance(t *testing.T) {
	bin := mirrorBinary(t)
	dir := t.TempDir()
	tree := filepath.Join(dir, "tree")
	m := &manifest{V: manifestVersion, Seed: 5,
		Small: classSpec{Count: 20, Size: 4 << 10}, Large: classSpec{Count: 1, Size: 1 << 20}}
	for i := range m.Small.Count {
		m.Files = append(m.Files, seedie{Path: fmt.Sprintf("small/%06d.bin", i), Size: m.Small.Size, Class: classSmall})
	}
	m.Files = append(m.Files, seedie{Path: "large/0000.bin", Size: m.Large.Size, Class: classLarge})
	if err := generate(tree, m, io.Discard); err != nil {
		t.Fatal(err)
	}
	upstream, upAddr, err := serveTree(tree, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { upstream.Close() })
	addr, admin := serveWithAdmin(t, bin, dir, "http://"+upAddr+"/")
	mirror := "http://" + addr + "/bench/"

	cli := func(args ...string) string {
		t.Helper()
		out, err := exec.Command(bin, append(args, "--admin", "http://"+admin)...).Output()
		if err != nil {
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				t.Fatalf("kissmirror %s: %v\n%s", strings.Join(args, " "), err, ee.Stderr)
			}
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	cli("group", "revoke", "anonymous", "*")
	cli("group", "create", "bench-readers")
	cli("group", "grant", "bench-readers", "*", "read")
	cli("sa", "create", "bench", "--description", "the load generator")
	cli("sa", "groups", "bench", "bench-readers")
	token := cli("token", "create", "bench", "--name", "benchmark")

	saved := authorization
	t.Cleanup(func() { authorization = saved })
	ctx := context.Background()
	c := newClient(false, 1)
	if _, err := get(ctx, c, mirror, m.Files[0], make([]byte, 1<<16), time.Minute); err == nil || !strings.Contains(err.Error(), "status 401") {
		t.Fatalf("anonymous against the closed instance: %v, want a 401", err)
	}

	t.Setenv(tokenEnv, token)
	setAuthorization()
	rep, err := fill(ctx, mirror, m, 4, 4, time.Minute, false, testWriter{t})
	if err != nil {
		t.Fatalf("fill with the token: %v", err)
	}
	if rep.Misses != len(m.Files) {
		t.Errorf("fill: %d misses over %d files", rep.Misses, len(m.Files))
	}
	res, err := load(ctx, loadOptions{
		Mirror: mirror, Manifest: m, Pools: m.byClass(), Clients: 4, Duration: 2 * time.Second,
		Mix: mix{Small: 90, Large: 10}, Seed: 1, Timeout: time.Minute, Label: "token",
		MetricsURL: metricsURL(mirror), Scrape: true,
	}, testWriter{t})
	if err != nil {
		t.Fatalf("load with the token: %v", err)
	}
	if res.Total.Requests == 0 || res.Total.Errors != 0 {
		t.Fatalf("the run with the token: %d requests, %d errors: %v", res.Total.Requests, res.Total.Errors, res.ErrorSamples)
	}
	if len(res.MetricsTotals) == 0 {
		t.Error("the run could not read the closed instance's metrics with the token")
	}
}
