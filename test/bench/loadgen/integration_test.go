//go:build bench

// The load generator against the real binary, on loopback, for three seconds.
// It is behind the `bench` tag because it needs bin/kissmirror: the unit tests
// above run everywhere, this one runs where `make build` has run.
//
//	go test -tags bench ./test/bench/...
//
// What it proves is the contract the cloud bench rests on: the seed phase
// really fills the cache through the mirror (miss, then hit), the run phase
// only ever sees hits, and what the clients counted is what the mirror's own
// counters say. A figure is not asserted — three seconds on a laptop is not a
// measurement, and `make bench` is where a human reads one.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSeedAndRunAgainstTheBinary(t *testing.T) {
	bin := mirrorBinary(t)
	dir := t.TempDir()
	tree := filepath.Join(dir, "tree")

	m := &manifest{V: manifestVersion, Seed: 3,
		Small: classSpec{Count: 40, Size: 4 << 10}, Large: classSpec{Count: 2, Size: 1 << 20}}
	for i := range m.Small.Count {
		m.Files = append(m.Files, seedie{Path: fmt.Sprintf("small/%06d.bin", i), Size: m.Small.Size, Class: classSmall})
	}
	for i := range m.Large.Count {
		m.Files = append(m.Files, seedie{Path: fmt.Sprintf("large/%04d.bin", i), Size: m.Large.Size, Class: classLarge})
	}
	if err := generate(tree, m, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := writeManifest(tree, m); err != nil {
		t.Fatal(err)
	}

	upstream, addr, err := serveTree(tree, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { upstream.Close() })

	mirrorAddr := serve(t, bin, dir, "http://"+addr+"/")
	mirror := "http://" + mirrorAddr + "/bench/"

	// Seed: every file pulled once, then a sample re-checked. This is the
	// assertion that the bench measures hits and not a proxy.
	rep, err := fill(context.Background(), mirror, m, 4, 4, time.Minute, false, testWriter{t})
	if err != nil {
		t.Fatalf("fill: %v", err)
	}
	if rep.Misses != len(m.Files) {
		t.Errorf("fill: %d misses over %d files; a first fill misses every one", rep.Misses, len(m.Files))
	}
	if rep.Bytes != m.bytes() {
		t.Errorf("fill: %d bytes, want %d", rep.Bytes, m.bytes())
	}

	// Run: three seconds, four clients, the default mix. The mirror's counters
	// are read here as well as by the run itself: see the assertion below.
	before, err := scrape(metricsURL(mirror), false)
	if err != nil {
		t.Fatalf("scrape: %v", err)
	}
	res, err := load(context.Background(), loadOptions{
		Mirror: mirror, Manifest: m, Pools: m.byClass(), Clients: 4, Duration: 3 * time.Second,
		Mix: mix{Small: 90, Large: 10}, Seed: 1, Timeout: time.Minute, Label: "loopback",
		MetricsURL: metricsURL(mirror), Scrape: true,
	}, testWriter{t})
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if res.Total.Requests == 0 {
		t.Fatal("the run made no request")
	}
	if res.Total.Errors != 0 {
		t.Fatalf("%d errors in a run against a filled cache: %v", res.Total.Errors, res.ErrorSamples)
	}
	// The mix is a share of the clients (90:10 over four clients is three and
	// one), so both classes are exercised for the whole run rather than one of
	// them for the first second.
	if res.Classes[classSmall].Clients != 3 || res.Classes[classLarge].Clients != 1 {
		t.Errorf("90:10 over 4 clients gave %d small and %d large clients, want 3 and 1",
			res.Classes[classSmall].Clients, res.Classes[classLarge].Clients)
	}
	if res.Classes[classSmall].Requests == 0 || res.Classes[classLarge].Requests == 0 {
		t.Errorf("the mix served %d small and %d large requests; both classes must be exercised",
			res.Classes[classSmall].Requests, res.Classes[classLarge].Requests)
	}
	if res.Total.P50Seconds <= 0 || res.Total.P99Seconds < res.Total.P50Seconds {
		t.Errorf("percentiles are not ordered: p50 %v, p99 %v", res.Total.P50Seconds, res.Total.P99Seconds)
	}

	// The mirror's own counters over the same window: the seed's re-checks
	// are outside it, so the mirror counts at least what the clients did and
	// no more than the run plus the scrapes' own bookkeeping. It records a
	// request when its handler finishes, which can be a moment after the
	// client saw the last byte (and, for a request the deadline cut, after
	// the client gave up), so the run's own scrape at the deadline may be a
	// few requests short of the clients' figure; the assertion polls until
	// the mirror has caught up instead of reading it at one instant.
	if len(res.MetricsTotals) == 0 {
		t.Fatal("the run scraped no metrics")
	}
	families := []string{"kissmirror_client_requests_total", "kissmirror_client_response_bytes_total"}
	wantReq, wantBytes := float64(res.Total.Requests), float64(res.Total.Bytes)
	var got, bytesGot float64
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		after, err := scrape(metricsURL(mirror), false)
		if err != nil {
			t.Fatalf("scrape: %v", err)
		}
		d := delta(before, after, families)
		got, bytesGot = total(d, families[0]), total(d, families[1])
		if got >= wantReq && bytesGot >= wantBytes {
			break
		}
		if time.Now().After(deadline) {
			t.Errorf("the mirror counted %.0f requests and %s of body, the clients made %d and read %s",
				got, human(bytesGot), res.Total.Requests, human(wantBytes))
			break
		}
	}
	t.Log(res.Markdown())
}

// serve starts the real binary with a generated configuration whose only repo
// is the raw `bench` repo pointing at the tree server, and returns the address
// it listened on. It is the e2e harness's trick: `listen` names port 0 and the
// port is read from the first log line.
func serve(t *testing.T, bin, dir, upstream string) string {
	t.Helper()
	addr, _ := serveWithAdmin(t, bin, dir, upstream)
	return addr
}

// serveWithAdmin is serve, and the admin listener's address as well, for a
// test that sets identities up with the CLI.
func serveWithAdmin(t *testing.T, bin, dir, upstream string) (addr, admin string) {
	t.Helper()
	cfgPath := filepath.Join(dir, "kissmirror.yaml")
	cfg := fmt.Sprintf(`# Generated by the loadgen integration test.
listen: "127.0.0.1:0"
# Port 0 for the admin listener too: its default is a fixed 127.0.0.1:8081, and
# a second instance would refuse to start over the first.
admin_listen: "127.0.0.1:0"
data: %q
dashboard: false
shutdown_drain: 0s
log: { level: info, format: json }
repos:
  bench:
    format: raw
    upstreams:
      - name: tree
        url: %q
        # A year: the seed server is gone by the time the run starts, and a
        # revalidation in the middle of a measurement would measure the
        # upstream.
        ttl: 8760h
`, filepath.Join(dir, "data"), upstream)
	return serveConfigAdmin(t, bin, cfgPath, cfg)
}

// serveConfig writes a configuration, runs the binary on it and returns the
// address it listened on, once /_health answers.
func serveConfig(t *testing.T, bin, cfgPath, cfg string) string {
	t.Helper()
	addr, _ := serveConfigAdmin(t, bin, cfgPath, cfg)
	return addr
}

// serveConfigAdmin is serveConfig, and the admin listener's address.
func serveConfigAdmin(t *testing.T, bin, cfgPath, cfg string) (addr, admin string) {
	t.Helper()
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, bin, "serve", "--config", cfgPath, "--allow-case-insensitive-fs")
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout = io.Discard
	if err := cmd.Start(); err != nil {
		t.Fatalf("%s serve: %v", bin, err)
	}
	var (
		mu       sync.Mutex
		log      strings.Builder
		done     = make(chan struct{})
		listened = make(chan [2]string, 1)
	)
	go func() {
		defer close(done)
		sc := bufio.NewScanner(stderr)
		sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
		for sc.Scan() {
			line := sc.Text()
			mu.Lock()
			log.WriteString(line + "\n")
			mu.Unlock()
			var rec struct{ Msg, Addr, Admin string }
			if json.Unmarshal([]byte(line), &rec) == nil && rec.Msg == "listening" {
				select {
				case listened <- [2]string{rec.Addr, rec.Admin}:
				default:
				}
			}
		}
	}()
	t.Cleanup(func() {
		cancel()
		<-done
		_ = cmd.Wait()
		mu.Lock()
		defer mu.Unlock()
		t.Logf("kissmirror serve log:\n%s", log.String())
	})

	select {
	case a := <-listened:
		_, port, err := net.SplitHostPort(a[0])
		if err != nil {
			t.Fatalf("the listening address %q is not host:port: %v", a[0], err)
		}
		addr, admin = "127.0.0.1:"+port, a[1]
	case <-done:
		t.Fatal("kissmirror serve exited before it listened")
	case <-time.After(30 * time.Second):
		t.Fatal("kissmirror serve never logged a listening address")
	}

	deadline := time.Now().Add(30 * time.Second)
	for {
		resp, err := http.Get("http://" + addr + "/_health")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return addr, admin
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("/_health never answered 200: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// mirrorBinary is what `make build` produced, or KISSMIRROR_BIN. Without it the
// suite skips: the unit tests are what run everywhere.
func mirrorBinary(t *testing.T) string {
	t.Helper()
	if p := os.Getenv("KISSMIRROR_BIN"); p != "" {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("KISSMIRROR_BIN=%s: %v", p, err)
		}
		return p
	}
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		p := filepath.Join(dir, "bin", "kissmirror")
		if _, err := os.Stat(p); err == nil {
			return p
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Skip("bin/kissmirror is missing: run `make build` first (or set KISSMIRROR_BIN)")
		}
		dir = parent
	}
}

// testWriter sends the phases' progress into the test log.
type testWriter struct{ t *testing.T }

func (w testWriter) Write(p []byte) (int, error) {
	w.t.Logf("%s", strings.TrimRight(string(p), "\n"))
	return len(p), nil
}
