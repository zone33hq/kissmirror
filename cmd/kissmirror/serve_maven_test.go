package main

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// A maven repo is served by the binary (maven spec §4): an artifact comes
// through it verified against the checksum file its upstream publishes
// beside it (§4.3), and the repo is listed at /_status with its format, as
// every other format's repo is (maven spec §9 acceptance 7; the dashboard
// has nothing format-specific, so this pins that maven is wired into serve
// like the others).
func TestServeMaven(t *testing.T) {
	const pom = "<project><artifactId>lib</artifactId></project>"
	sum := sha1.Sum([]byte(pom))
	up := upstreamServing(t, map[string]string{
		"/org/acme/lib/1.0/lib-1.0.pom":      pom,
		"/org/acme/lib/1.0/lib-1.0.pom.sha1": hex.EncodeToString(sum[:]),
	})
	data := t.TempDir()
	body := fmt.Sprintf(`listen: "127.0.0.1:0"
admin_listen: "127.0.0.1:0"
data: %q
shutdown_drain: 0s
repos:
  corp:
    format: maven
    upstreams:
      - name: corp
        url: %q
`, data, up.URL+"/")
	in := startServeConfig(t, data, body)

	if resp, respBody := in.get("/corp/org/acme/lib/1.0/lib-1.0.pom"); resp.StatusCode != http.StatusOK || respBody != pom {
		t.Errorf("the pom through the mirror: %d %q", resp.StatusCode, respBody)
	}
	if resp, respBody := in.get("/_status"); resp.StatusCode != http.StatusOK ||
		!strings.Contains(respBody, `"name":"corp"`) || !strings.Contains(respBody, `"format":"maven"`) {
		t.Errorf("/_status does not list the maven repo: %d\n%s", resp.StatusCode, respBody)
	}
	if code := in.stop(); code != 0 {
		t.Fatalf("exit code %d: %s", code, in.log.String())
	}
}
