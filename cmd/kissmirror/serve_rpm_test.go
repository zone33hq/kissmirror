package main

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// An rpm repo is served by the binary (rpm spec §4): a key beside its
// repositories comes through it as a revalidated object, and the repo is
// listed at /_status with its format, as every other format's repo is (rpm spec §9 acceptance 6; the dashboard has
// nothing format-specific, so this pins that rpm is wired into serve like
// the others).
func TestServeRPM(t *testing.T) {
	up := upstreamServing(t, map[string]string{"/RPM-GPG-KEY-acme": "-----BEGIN PGP PUBLIC KEY BLOCK-----\n"})
	data := t.TempDir()
	body := fmt.Sprintf(`listen: "127.0.0.1:0"
admin_listen: "127.0.0.1:0"
data: %q
shutdown_drain: 0s
repos:
  corp:
    format: rpm
    upstreams:
      - name: corp
        url: %q
`, data, up.URL+"/")
	in := startServeConfig(t, data, body)

	if resp, respBody := in.get("/corp/RPM-GPG-KEY-acme"); resp.StatusCode != http.StatusOK ||
		!strings.HasPrefix(respBody, "-----BEGIN PGP PUBLIC KEY BLOCK") {
		t.Errorf("the key through the mirror: %d %q", resp.StatusCode, respBody)
	}
	if resp, respBody := in.get("/_status"); resp.StatusCode != http.StatusOK ||
		!strings.Contains(respBody, `"name":"corp"`) || !strings.Contains(respBody, `"format":"rpm"`) {
		t.Errorf("/_status does not list the rpm repo: %d\n%s", resp.StatusCode, respBody)
	}
	if code := in.stop(); code != 0 {
		t.Fatalf("exit code %d: %s", code, in.log.String())
	}
}
