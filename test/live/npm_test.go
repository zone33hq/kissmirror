//go:build live

package live

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// The npm case of the live suite (npm spec §10): the binary with no
// configuration file, so that the built-in npm repo and its
// registry.npmjs.org preset answer; npm in the matrix's own node image
// installs a small real tree through it, then `npm view` and `npm audit`
// ask about it, and a second, fresh container installs the same tree from
// the lockfile the first one wrote without the mirror downloading a
// tarball again.

// npmRow is the matrix row whose image this case runs.
const npmRow = "npm-node24"

// npmProject is the tree: express 4 is some sixty packages, all of them
// plain JavaScript, on the public registry for a decade, and it has had
// advisories, which is what npm audit is asked about. The version is
// pinned, so that the warm run asks for exactly what the cold one fetched.
const npmProject = "express@4.21.2"

func TestLiveNPM(t *testing.T) {
	requireDocker(t)
	requireNPMRegistry(t)
	in := start(t, "npm")
	node := matrixImage(t, npmRow)
	pull(t, "node", node)
	registry := in.host + "/npm/"
	t.Logf("installing %s through %s", npmProject, registry)

	cold := in.metrics(t)
	out := in.npm(t, node, fmt.Sprintf(`set -e
cd /tmp && mkdir proj && cd proj
echo "registry=%s" > /root/.npmrc
npm init -y >/dev/null
npm install --no-fund --no-audit %s
echo "KM-DEPS=$(ls node_modules | wc -l)"
echo "KM-VIEW=$(npm view express@4.21.2 version)"
npm audit --json > audit.json || true
grep -q '"auditReportVersion"' audit.json && echo KM-AUDIT-OK
grep -o '"resolved": "[^"]*"' package-lock.json | head -1
echo "KM-PKG=$(base64 -w0 package.json)"
echo "KM-LOCK=$(base64 -w0 package-lock.json)"
echo KM-OK
`, registry, npmProject))
	for _, want := range []string{"KM-VIEW=4.21.2", "KM-AUDIT-OK", `"resolved": "` + registry} {
		if !strings.Contains(out, want) {
			t.Errorf("the cold run did not print %q:\n%s", want, tail(out, 40))
		}
	}
	if deps := dependencies(t, out); deps < 30 {
		t.Errorf("the tree has %d packages: express 4 has about sixty", deps)
	}
	afterCold := in.metrics(t)
	if fetched := upstreamBytes(afterCold) - upstreamBytes(cold); fetched == 0 {
		t.Errorf("the cold run fetched nothing from registry.npmjs.org: it did not go through the mirror")
	}
	pkg, lock := printed(t, out, "KM-PKG="), printed(t, out, "KM-LOCK=")

	// Warm: a fresh container installs from the package.json and the
	// lockfile the cold one wrote, whose resolved URLs name the mirror.
	// Every tarball is in the store. The package.json comes along because
	// npm ci installs what it and the lockfile agree on: beside a
	// package.json without dependencies, it installs nothing at all.
	before := in.metrics(t)
	out = in.npm(t, node, fmt.Sprintf(`set -e
cd /tmp && mkdir proj && cd proj
echo "registry=%s" > /root/.npmrc
echo %s | base64 -d > package.json
echo %s | base64 -d > package-lock.json
npm ci --no-fund --no-audit
echo "KM-DEPS=$(ls node_modules | wc -l)"
echo KM-OK
`, registry, pkg, lock))
	if deps := dependencies(t, out); deps < 30 {
		t.Errorf("the warm install has %d packages: it did not install the cold run's tree", deps)
	}
	after := in.metrics(t)
	if got := upstreamBytes(after) - upstreamBytes(before); got > maxWarmUpstreamBytes {
		t.Errorf("the warm install pulled %s from registry.npmjs.org, and every tarball was in the store "+
			"(documents are allowed, up to %s).\nupstream requests by class, before: %v\nafter: %v",
			humanBytes(got), humanBytes(maxWarmUpstreamBytes), byClass(before), byClass(after))
	}
	if got := hits(after) - hits(before); got < 30 {
		t.Errorf("the warm install produced %.0f hits: it did not go through the mirror", got)
	}
	t.Logf("warm: %.0f hits, %s from the upstream", hits(after)-hits(before), humanBytes(upstreamBytes(after)-upstreamBytes(before)))
}

// npm runs one script in a fresh container of the node image.
func (in *instance) npm(t *testing.T, image, script string) string {
	t.Helper()
	args := append([]string{"run", "--rm", "-i"}, in.netArgs...)
	args = append(args, "--entrypoint", "/bin/sh", image, "-s")
	ctx, cancel := context.WithTimeout(context.Background(), perStep)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", args...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	cmd.Stdin = strings.NewReader(script)
	err := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("npm: timed out after %s:\n%s", perStep, tail(out.String(), 40))
	}
	if err != nil || !strings.Contains(out.String(), "KM-OK") {
		t.Fatalf("npm through the mirror: %v:\n%s", err, tail(out.String(), 60))
	}
	return out.String()
}

// printed reads back a file the cold run printed after prefix,
// base64-encoded so that it survives the container's output as one line.
func printed(t *testing.T, out, prefix string) string {
	t.Helper()
	for _, line := range strings.Split(out, "\n") {
		if b, ok := strings.CutPrefix(strings.TrimSpace(line), prefix); ok && b != "" {
			return b
		}
	}
	t.Fatalf("the cold run printed no %s line:\n%s", strings.TrimSuffix(prefix, "="), tail(out, 40))
	return ""
}

// requireNPMRegistry skips the case when registry.npmjs.org cannot be
// reached.
func requireNPMRegistry(t *testing.T) {
	t.Helper()
	c := &http.Client{Timeout: 15 * time.Second}
	resp, err := c.Get("https://registry.npmjs.org/-/ping")
	if err != nil {
		skipOrFail(t, fmt.Sprintf("registry.npmjs.org is not reachable: %v", err))
		return
	}
	resp.Body.Close()
	if resp.StatusCode >= 500 {
		skipOrFail(t, fmt.Sprintf("registry.npmjs.org answered %d", resp.StatusCode))
	}
}
