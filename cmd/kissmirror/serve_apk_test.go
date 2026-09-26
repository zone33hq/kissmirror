package main

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// An apk repo is served by the binary (apk spec §4): a key beside its
// packages comes through it as a revalidated object, and the repo is listed
// at /_status with its format, as every other format's repo is (apk spec §9
// acceptance 6; the dashboard has nothing format-specific, so this pins that
// apk is wired into serve like the others).
func TestServeAPK(t *testing.T) {
	up := upstreamServing(t, map[string]string{"/wolfi-signing.rsa.pub": "-----BEGIN PUBLIC KEY-----\n"})
	data := t.TempDir()
	body := fmt.Sprintf(`listen: "127.0.0.1:0"
admin_listen: "127.0.0.1:0"
data: %q
shutdown_drain: 0s
repos:
  corp:
    format: apk
    upstreams:
      - name: corp
        url: %q
`, data, up.URL+"/")
	in := startServeConfig(t, data, body)

	if resp, respBody := in.get("/corp/wolfi-signing.rsa.pub"); resp.StatusCode != http.StatusOK ||
		!strings.HasPrefix(respBody, "-----BEGIN PUBLIC KEY") {
		t.Errorf("the key through the mirror: %d %q", resp.StatusCode, respBody)
	}
	if resp, respBody := in.get("/_status"); resp.StatusCode != http.StatusOK ||
		!strings.Contains(respBody, `"name":"corp"`) || !strings.Contains(respBody, `"format":"apk"`) {
		t.Errorf("/_status does not list the apk repo: %d\n%s", resp.StatusCode, respBody)
	}
	if code := in.stop(); code != 0 {
		t.Fatalf("exit code %d: %s", code, in.log.String())
	}
}
