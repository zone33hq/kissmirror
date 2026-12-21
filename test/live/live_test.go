//go:build live

// Package live is the live end-to-end suite of spec §13.1: the real binary,
// with no configuration file, against the real pypi.org, with pip, uv and
// poetry in containers.
//
//	make e2e-live
//
// It is the acceptance criterion of §13.2 item 1 run as a test: "with no
// configuration file, pip, uv and poetry install a real project of 50 or more
// dependencies, one large wheel included. A second run downloads no file from
// the upstream."
//
// "Downloads no file" is read as bytes: the warm run is allowed the few
// hundred kilobytes of a `simple/` page whose ttl ran out and that changed on
// pypi.org in the meantime, and nothing of the size of a distribution. See
// maxWarmUpstreamBytes.
//
// No configuration file is the point, so the binary is started with `--data`
// alone: the built-in pypi repo and its pypi.org preset are what answer, and
// the listener is the default `:8080` of internal/config/defaults.yaml. On a
// machine where a default port is taken, the binary is given a configuration
// file that moves the two listeners to free ports, as the e2e harness does,
// and sets nothing else: the built-in repos and their presets still answer,
// and the log says which of the two ways the run went.
//
// The clients run the environment variables the guides publish (§11.7,
// internal/format/pypi/guides): PIP_INDEX_URL and PIP_TRUSTED_HOST, and
// UV_DEFAULT_INDEX and UV_INSECURE_HOST, and for Poetry `poetry source add
// --priority=primary`. The images are the offline matrix's own rows, read from
// test/e2e/matrix.yaml by id and pinned by digest, so the dependency bot that
// bumps them bumps this suite too.
//
// It is skipped without the network or without Docker, unless
// KISSMIRROR_E2E_REQUIRE=1 says that such a machine is a failure. It runs
// nightly in CI and never blocks a release (§13.1).
package live

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

// defaultProject is what the suite installs. jupyterlab because:
//   - its dependency graph is 50 to 60 distributions, which is what §13.2
//     item 1 asks for, and they are ordinary packages, not a curated list;
//   - every one of them publishes a wheel for every supported Python, so no
//     container needs a compiler and a failure is the mirror's, not gcc's;
//   - it carries a large wheel of its own (about 11 MiB) plus debugpy and
//     pyzmq, so the run exercises a big download as well as many small ones;
//   - it is a stable, long-lived project on pypi.org: a nightly suite that
//     depends on something fashionable ends up testing the fashion.
//
// KISSMIRROR_LIVE_PROJECT overrides it (a pinned version, or a project whose
// resolution your own upstream is known to serve).
const defaultProject = "jupyterlab"

// minDependencies is the floor of §13.2 item 1.
const minDependencies = 50

// perStep is the timeout of one container. A cold install of jupyterlab
// through a cold mirror pulls tens of megabytes from pypi.org.
const perStep = 20 * time.Minute

// defaultListen and defaultAdminListen are what internal/config/defaults.yaml
// listens on when there is no configuration file. They are repeated here rather
// than imported because the point of the suite is that nothing configures the
// binary.
const (
	defaultListen      = ":8080"
	defaultAdminListen = "127.0.0.1:8081"
)

func TestLive(t *testing.T) {
	requireDocker(t)
	requireNetwork(t)
	in := start(t)

	project := os.Getenv("KISSMIRROR_LIVE_PROJECT")
	if project == "" {
		project = defaultProject
	}
	t.Logf("installing %q through %s", project, in.index())

	for _, c := range clients(t) {
		t.Run(c.name, func(t *testing.T) {
			pull(t, c.name, c.ref)
			// Cold: the mirror has nothing, so it fetches from pypi.org.
			cold := in.metrics(t)
			out := in.run(t, c, project)
			deps := dependencies(t, out)
			if deps < minDependencies {
				t.Errorf("%s installed %d distributions, and §13.2 item 1 wants at least %d: pick a "+
					"bigger KISSMIRROR_LIVE_PROJECT", c.name, deps, minDependencies)
			}
			afterCold := in.metrics(t)
			fetched := upstreamBytes(afterCold) - upstreamBytes(cold)
			if fetched == 0 {
				t.Errorf("the cold run fetched nothing from the upstream: the cache was already warm, "+
					"so the warm assertion below would prove nothing (%s)", c.name)
			}
			t.Logf("%s cold: %d distributions, %s fetched from the upstream in %.0f 2xx answers",
				c.name, deps, humanBytes(fetched), upstream2xx(afterCold)-upstream2xx(cold))

			// Warm: a second, identical container. Every distribution it asks
			// for is in the store, so the mirror must download no file.
			//
			// What is counted is BYTES, not 2xx answers: between the cold run
			// and this one, the ten-minute ttl of a `simple/` page can run out,
			// and a page that changed on pypi.org since (any of the project's
			// ~60 dependencies releasing anything is enough) answers 200 rather
			// than 304. That is metadata being refreshed, which the criterion
			// allows; a nightly that failed on it would be failing on somebody
			// else's release. A distribution is another matter: the smallest
			// wheel in the graph is bigger than the pages put together, so a
			// single file downloaded again lands far above the threshold.
			before := in.metrics(t)
			in.run(t, c, project)
			after := in.metrics(t)
			if got := upstreamBytes(after) - upstreamBytes(before); got > maxWarmUpstreamBytes {
				t.Errorf("the warm run pulled %s from the upstream, and §13.2 item 1 wants no file downloaded "+
					"(pages are allowed, up to %s).\nupstream requests by class, before: %v\nafter: %v",
					humanBytes(got), humanBytes(maxWarmUpstreamBytes), byClass(before), byClass(after))
			}
			if got := hits(after) - hits(before); got == 0 {
				t.Errorf("the warm run produced no cache hit at all: it did not go through the mirror")
			}
			t.Logf("%s warm: %.0f hits, %s from the upstream, %.0f 2xx and %.0f 304s", c.name,
				hits(after)-hits(before), humanBytes(upstreamBytes(after)-upstreamBytes(before)),
				upstream2xx(after)-upstream2xx(before),
				upstreamClass(after, "304")-upstreamClass(before, "304"))
		})
	}
}

// client is one row of the matrix, reduced to what this suite runs.
type client struct {
	name       string
	ref        string // image@digest
	entrypoint string
	env        []string
	script     string // rendered with the index and the host name
}

// clients reads test/e2e/matrix.yaml and takes the three rows this suite
// drives: the latest pip, uv and poetry. The digests are the matrix's, so the
// bot that bumps them (spec §13.1) bumps the live suite with it.
func clients(t *testing.T) []client {
	t.Helper()
	type row struct {
		ID         string   `yaml:"id"`
		Image      string   `yaml:"image"`
		Digest     string   `yaml:"digest"`
		Entrypoint string   `yaml:"entrypoint"`
		Env        []string `yaml:"env"`
	}
	var m struct {
		Rows []row `yaml:"rows"`
	}
	path := filepath.Join(repoRoot(t), "test", "e2e", "matrix.yaml")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(b, &m); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	byID := map[string]row{}
	for _, r := range m.Rows {
		byID[r.ID] = r
	}
	want := []struct {
		id, name, script string
	}{
		{"pip-latest", "pip", pipScript},
		{"uv", "uv", uvScript},
		{"poetry", "poetry", poetryScript},
	}
	var out []client
	for _, w := range want {
		r, ok := byID[w.id]
		if !ok {
			t.Fatalf("%s has no row %q: the live suite reuses the matrix's images by digest", path, w.id)
		}
		if r.Digest == "" {
			t.Fatalf("row %q has no digest", w.id)
		}
		entry := r.Entrypoint
		if entry == "" {
			entry = "/bin/sh"
		}
		out = append(out, client{
			name: w.name, ref: r.Image + "@" + r.Digest, entrypoint: entry,
			env: r.Env, script: w.script,
		})
	}
	return out
}

// The scripts. Each one configures the client exactly as the guide of §11.7
// publishes it, installs the project and prints the number of distributions
// that ended up installed, which is what the 50-dependency criterion counts.
const (
	pipScript = `set -e
export PIP_INDEX_URL={{INDEX}}
export PIP_TRUSTED_HOST={{HOSTNAME}}
python3 -m pip --version
python3 -m pip install --no-cache-dir --disable-pip-version-check {{PROJECT}}
echo "KM-DEPS=$(python3 -m pip list --format=freeze | wc -l)"
echo KM-OK
`

	uvScript = `set -e
export UV_DEFAULT_INDEX={{INDEX}}
export UV_INSECURE_HOST={{HOSTNAME}}
uv --version
uv venv /tmp/venv
uv pip install --python /tmp/venv/bin/python --no-cache {{PROJECT}}
echo "KM-DEPS=$(uv pip list --python /tmp/venv/bin/python | tail -n +1 | wc -l)"
echo KM-OK
`

	// Poetry itself is installed through the mirror, which is the honest
	// order: a machine that has no PyPI access has no other way to get it.
	// The project's Python range starts at the image's own interpreter: a
	// fixed floor fails the resolve the day the project drops that version,
	// as jupyterlab 4.7 did with 3.10.
	poetryScript = `set -e
export PIP_INDEX_URL={{INDEX}}
export PIP_TRUSTED_HOST={{HOSTNAME}}
python3 -m pip install --quiet --no-cache-dir --disable-pip-version-check poetry
poetry --version
mkdir -p /tmp/proj && cd /tmp/proj
poetry init -n --name km-live --python ">=$(python3 -c 'import sys; print("%d.%d" % sys.version_info[:2])'),<4.0"
poetry source add --priority=primary kissmirror {{INDEX}}
poetry add {{PROJECT}}
echo "KM-DEPS=$(/tmp/proj/.venv/bin/python -m pip list --format=freeze | wc -l)"
echo KM-OK
`
)

var depsRE = regexp.MustCompile(`KM-DEPS=(\d+)`)

func dependencies(t *testing.T, out string) int {
	t.Helper()
	m := depsRE.FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("the container never printed KM-DEPS:\n%s", tail(out, 40))
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// instance is the running binary and how a container reaches it.
type instance struct {
	addr    string // 127.0.0.1:8080, as the test reaches it
	admin   string // 127.0.0.1:port of the admin listener
	host    string // scheme://host:port, as a container reaches it
	netArgs []string
}

func (in *instance) index() string { return in.host + "/pypi/simple/" }

// hostname is what pip's trusted-host and uv's insecure-host take: the name
// alone, never host:port (the pip guide's own pitfall).
func (in *instance) hostname() string {
	h, _, err := net.SplitHostPort(strings.TrimPrefix(strings.TrimPrefix(in.host, "http://"), "https://"))
	if err != nil {
		return strings.TrimPrefix(in.host, "http://")
	}
	return h
}

// movedListeners is the whole configuration file of a run on a machine where
// a default listener is taken: the listeners of the e2e harness, on ports the
// system picks, and nothing else, so that the built-in repos and their
// presets are still what answer.
const movedListeners = `listen: "0.0.0.0:0"
admin_listen: "127.0.0.1:0"
`

// start runs the real binary with no configuration file, on the default
// listener, and waits for /_health: the demo set, pypi and docker, is what
// answers. A test of another built-in repo names it in listed, and the binary
// is then given a file that lists those repos by their bare names and sets
// nothing else, which is how a user turns one on (defaults first-run spec
// §2.1): the catalogue's definitions and their presets still answer. When a
// default listener is taken, the file also carries movedListeners; the port
// the binary took is read from its log either way.
func start(t *testing.T, listed ...string) *instance {
	t.Helper()
	bin := binary(t)
	data := t.TempDir()
	args := []string{"--data", data}
	var file strings.Builder
	// The binary refuses to start when a listener is taken, and with no
	// configuration file neither can be moved.
	for _, addr := range []string{defaultListen, defaultAdminListen} {
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			t.Logf("%s is taken (%v): the listeners move to free ports through a configuration file "+
				"that sets nothing else", addr, err)
			file.WriteString(movedListeners)
			break
		}
		ln.Close()
	}
	if len(listed) > 0 {
		file.WriteString("repos:\n")
		for _, name := range listed {
			file.WriteString("  " + name + ":\n")
		}
	}
	if file.Len() > 0 {
		cfg := filepath.Join(t.TempDir(), "kissmirror.yaml")
		if err := os.WriteFile(cfg, []byte(file.String()), 0o600); err != nil {
			t.Fatal(err)
		}
		args = append(args, "--config", cfg)
	}

	return launch(t, bin, args...)
}

// launch runs `serve` with args and waits for /_health: start's binary with
// no configuration file (or with its listeners moved), or a case of its own
// with one (the apt case).
func launch(t *testing.T, bin string, args ...string) *instance {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, bin, append(append([]string{"serve"}, args...), "--allow-case-insensitive-fs")...)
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
		logged   strings.Builder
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
			logged.WriteString(line + "\n")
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
		t.Logf("kissmirror serve log (tail):\n%s", tail(logged.String(), 40))
	})

	in := &instance{}
	select {
	case addrs := <-listened:
		_, port, err := net.SplitHostPort(addrs[0])
		if err != nil {
			t.Fatalf("the listening address %q is not host:port: %v", addrs[0], err)
		}
		in.addr = "127.0.0.1:" + port
		if _, adminPort, err := net.SplitHostPort(addrs[1]); err == nil {
			in.admin = "127.0.0.1:" + adminPort
		}
		if runtime.GOOS == "linux" {
			in.netArgs = []string{"--network", "host"}
			in.host = "http://" + in.addr
		} else {
			in.netArgs = []string{"--add-host=host.docker.internal:host-gateway"}
			in.host = "http://host.docker.internal:" + port
		}
	case <-done:
		t.Fatal("kissmirror serve exited before it listened (its log is above)")
	case <-time.After(30 * time.Second):
		t.Fatal("kissmirror serve never logged a listening address")
	}

	deadline := time.Now().Add(30 * time.Second)
	for {
		resp, err := http.Get("http://" + in.addr + "/_health")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("/_health never answered 200: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Logf("kissmirror on %s (%s); containers reach it at %s", in.addr, strings.Join(args, " "), in.host)
	return in
}

// run executes one client's script in a fresh container. A fresh container per
// run is what makes the warm run real: the second one downloads everything
// again, and only the mirror stands between it and pypi.org.
func (in *instance) run(t *testing.T, c client, project string) string {
	t.Helper()
	script := strings.NewReplacer(
		"{{INDEX}}", in.index(),
		"{{HOSTNAME}}", in.hostname(),
		"{{PROJECT}}", project,
	).Replace(c.script)

	args := []string{"run", "--rm", "-i"}
	args = append(args, in.netArgs...)
	for _, e := range c.env {
		args = append(args, "-e", e)
	}
	args = append(args, "--entrypoint", c.entrypoint, c.ref, "-s")

	ctx, cancel := context.WithTimeout(context.Background(), perStep)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", args...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	cmd.Stdin = strings.NewReader(script)
	err := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("%s: timed out after %s:\n%s", c.name, perStep, tail(out.String(), 40))
	}
	if err != nil {
		t.Fatalf("%s: %v:\n%s", c.name, err, tail(out.String(), 60))
	}
	if !strings.Contains(out.String(), "KM-OK") {
		t.Fatalf("%s: the script did not reach its end:\n%s", c.name, tail(out.String(), 40))
	}
	return out.String()
}

// metrics is one /_metrics scrape, parsed into series → value.
func (in *instance) metrics(t *testing.T) map[string]float64 {
	t.Helper()
	resp, err := http.Get("http://" + in.addr + "/_metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]float64{}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		i := strings.LastIndexAny(line, " \t")
		if i < 0 {
			continue
		}
		v, err := strconv.ParseFloat(strings.TrimSpace(line[i+1:]), 64)
		if err != nil {
			continue
		}
		out[strings.TrimSpace(line[:i])] = v
	}
	return out
}

// maxWarmUpstreamBytes is what a warm run may still pull from pypi.org: the
// `simple/` pages whose ten-minute ttl ran out AND changed since the cold run.
// A project page is a few hundred KiB at most and only a handful can change in
// the minutes between the two runs; the project's own wheel is ~11 MiB and the
// smallest wheel in its graph is bigger than every page together. So the
// threshold separates "metadata was refreshed" from "a file was downloaded",
// which is what §13.2 item 1 asks about.
const maxWarmUpstreamBytes = 4 << 20

// upstreamBytes totals kissmirror_upstream_bytes_total: what the mirror really
// pulled over the network, whatever the answer's status. This is the honest
// reading of "downloads no file" — a 304 carries no body, a revalidated page
// that changed carries a small one, and a distribution carries a large one.
func upstreamBytes(m map[string]float64) float64 {
	var sum float64
	for series, v := range m {
		if series == "kissmirror_upstream_bytes_total" ||
			strings.HasPrefix(series, "kissmirror_upstream_bytes_total{") {
			sum += v
		}
	}
	return sum
}

// humanBytes is a byte count as a reader of the test log expects it.
func humanBytes(n float64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.2f GiB", n/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.2f MiB", n/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.2f KiB", n/(1<<10))
	}
	return fmt.Sprintf("%.0f B", n)
}

// upstream2xx totals kissmirror_upstream_requests_total{code_class="2xx"}:
// every answer with a body the mirror took. It is reported in the logs beside
// the byte figure; the assertions are on the bytes.
func upstream2xx(m map[string]float64) float64 { return upstreamClass(m, "2xx") }

func upstreamClass(m map[string]float64, class string) float64 {
	var sum float64
	for series, v := range m {
		if strings.HasPrefix(series, "kissmirror_upstream_requests_total{") &&
			strings.Contains(series, `code_class="`+class+`"`) {
			sum += v
		}
	}
	return sum
}

// byClass is the upstream counter broken down, for an error message.
func byClass(m map[string]float64) map[string]float64 {
	out := map[string]float64{}
	for _, class := range []string{"2xx", "304", "404", "4xx", "5xx", "error"} {
		if v := upstreamClass(m, class); v != 0 {
			out[class] = v
		}
	}
	return out
}

func hits(m map[string]float64) float64 {
	var sum float64
	for series, v := range m {
		if strings.HasPrefix(series, "kissmirror_client_requests_total{") && strings.Contains(series, `result="hit"`) {
			sum += v
		}
	}
	return sum
}

// requireDocker and requireNetwork: without either, the suite is skipped —
// unless KISSMIRROR_E2E_REQUIRE=1 says that such a machine is a failure
// (spec §13.1).
func requireDocker(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("docker"); err != nil {
		skipOrFail(t, "docker is not on PATH")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "docker", "info", "--format", "{{.ServerVersion}}").CombinedOutput(); err != nil {
		skipOrFail(t, fmt.Sprintf("docker info failed: %v: %s", err, strings.TrimSpace(string(out))))
	}
}

func requireNetwork(t *testing.T) {
	t.Helper()
	c := probeClient()
	req, err := http.NewRequest(http.MethodHead, "https://pypi.org/simple/", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Do(req)
	if err != nil {
		skipOrFail(t, fmt.Sprintf("pypi.org is not reachable: %v", err))
		return
	}
	resp.Body.Close()
	if resp.StatusCode >= 400 {
		skipOrFail(t, fmt.Sprintf("pypi.org answered %d", resp.StatusCode))
	}
}

// probeClient is the client of the require* reachability checks. A host
// that answers 429 or 503 is asked again a few times, after its Retry-After
// or a growing pause: a CI runner shares its address with many others, and
// Maven Central rate-limited one for a moment on 2026-12-16, which failed a
// nightly that said nothing about kissmirror. An answer that stays refused
// is returned as it is, so that a host refusing for good still fails the
// check under KISSMIRROR_E2E_REQUIRE=1.
func probeClient() *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.ResponseHeaderTimeout = 15 * time.Second
	return &http.Client{
		Timeout:   probeAttempts * (15*time.Second + probeMaxPause),
		Transport: &probeTransport{next: tr, pause: func(i int) time.Duration { return 5 * time.Second << i }},
	}
}

const (
	probeAttempts = 4
	probeMaxPause = 30 * time.Second
)

type probeTransport struct {
	next  http.RoundTripper
	pause func(attempt int) time.Duration // the wait after the attempt-th refusal, 0-based
}

// RoundTrip retries a request the checks send without a body, which can
// therefore be sent again as it is.
func (p *probeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	for i := 0; ; i++ {
		resp, err := p.next.RoundTrip(req)
		if err != nil || i == probeAttempts-1 ||
			(resp.StatusCode != http.StatusTooManyRequests && resp.StatusCode != http.StatusServiceUnavailable) {
			return resp, err
		}
		wait := retryAfter(resp.Header, p.pause(i))
		io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		resp.Body.Close()
		select {
		case <-time.After(wait):
		case <-req.Context().Done():
			return nil, req.Context().Err()
		}
	}
}

// retryAfter is a Retry-After given in seconds, capped at probeMaxPause, or
// fallback when there is none; the HTTP-date form is read as none.
func retryAfter(h http.Header, fallback time.Duration) time.Duration {
	n, err := strconv.Atoi(h.Get("Retry-After"))
	if err != nil || n < 0 {
		return min(fallback, probeMaxPause)
	}
	return min(time.Duration(n)*time.Second, probeMaxPause)
}

func skipOrFail(t *testing.T, why string) {
	t.Helper()
	if os.Getenv("KISSMIRROR_E2E_REQUIRE") == "1" {
		t.Fatalf("KISSMIRROR_E2E_REQUIRE=1 and %s", why)
	}
	t.Skip(why + " (set KISSMIRROR_E2E_REQUIRE=1 to make this a failure)")
}

func pull(t *testing.T, name, ref string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), perStep)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "docker", "pull", "--quiet", ref).CombinedOutput(); err != nil {
		t.Fatalf("docker pull %s (%s): %v: %s", ref, name, err, strings.TrimSpace(string(out)))
	}
}

// binary is what `make build` produced, or KISSMIRROR_BIN.
func binary(t *testing.T) string {
	t.Helper()
	if p := os.Getenv("KISSMIRROR_BIN"); p != "" {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("KISSMIRROR_BIN=%s: %v", p, err)
		}
		return p
	}
	p := filepath.Join(repoRoot(t), "bin", "kissmirror")
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("%s is missing: run `make build` first (or set KISSMIRROR_BIN)", p)
	}
	return p
}

func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.mod above the test directory")
		}
		dir = parent
	}
}

// tail keeps the last n lines of a long container log, which is where the
// failure is.
func tail(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) <= n {
		return strings.Join(lines, "\n")
	}
	return "…\n" + strings.Join(lines[len(lines)-n:], "\n")
}
