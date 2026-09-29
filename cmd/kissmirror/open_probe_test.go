package main

import (
	"fmt"
	"strings"
	"testing"
)

// serve logs the warning of Plan S ruling S48 at start: a fresh instance's
// anonymous group reads every proxy repo, so the main listener's /v2/ is
// open, and the hosted oci repo pushed to through it is named with the
// fix; the one with a port of its own is not.
func TestServeWarnsOfTheOpenProbe(t *testing.T) {
	data := t.TempDir()
	in := startServeHooks(t, data, fmt.Sprintf(`listen: "127.0.0.1:0"
admin_listen: "127.0.0.1:0"
data: %q
shutdown_drain: 0s
log: { format: json }
oci: { default_repo: docker }
repos:
  docker:
    format: oci
    upstreams:
      - name: hub
        url: "https://registry.invalid/"
  apps:
    type: hosted
    format: oci
  releases:
    type: hosted
    format: oci
    listen: "127.0.0.1:0"
`, data), serveHooks{})
	log := in.log.String()
	var line string
	for _, l := range strings.Split(log, "\n") {
		if strings.Contains(l, "/v2/ answers without asking for credentials") {
			line = l
		}
	}
	for _, want := range []string{`"level":"WARN"`, "anonymous may read the oci repo docker", "their pushes to apps fail (authentication required)",
		"give it a port of its own (listen:)", `"repos":["apps"]`, `"open":"docker"`} {
		if !strings.Contains(line, want) {
			t.Errorf("the warning lacks %q: %q\n%s", want, line, log)
		}
	}
}
