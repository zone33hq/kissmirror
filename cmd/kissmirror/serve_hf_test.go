package main

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// An hf repo is served by the binary (AI spec §5): a file comes through it
// verified against the git blob sha1 its commit's info gives, a refused
// class is a 403 PolicyRefused counted in kissmirror_hf_refused_total, and
// the repo is listed at /_status with its format, as every other format's
// repo is (the dashboard, /_status and the admin UI have nothing specific
// to a format; this pins that hf is wired into serve like the others).
func TestServeHF(t *testing.T) {
	const config = `{"model_type":"bert"}`
	const sha = "f171d7baecaf37b5da5a3616d8833b9969753535"
	h := sha1.New()
	fmt.Fprintf(h, "blob %d\x00%s", len(config), config)
	blobID := hex.EncodeToString(h.Sum(nil))
	up := upstreamServing(t, map[string]string{
		"/api/models/org/tiny/revision/main": `{"_id":"x","id":"org/tiny","sha":"` + sha + `","gated":false}`,
		"/api/models/org/tiny/revision/" + sha: `{"_id":"x","id":"org/tiny","sha":"` + sha + `","gated":false,"siblings":[` +
			`{"rfilename":"config.json","blobId":"` + blobID + `","size":` + fmt.Sprint(len(config)) + `},` +
			`{"rfilename":"pytorch_model.bin","blobId":"` + blobID + `","size":1,"lfs":{"sha256":"` + strings.Repeat("a", 64) + `","size":1}}]}`,
		"/org/tiny/resolve/" + sha + "/config.json": config,
	})
	data := t.TempDir()
	body := fmt.Sprintf(`listen: "127.0.0.1:0"
admin_listen: "127.0.0.1:0"
data: %q
shutdown_drain: 0s
repos:
  huggingface:
    format: hf
    upstreams:
      - name: hub
        url: %q
`, data, up.URL+"/")
	in := startServeConfig(t, data, body)

	if resp, respBody := in.get("/huggingface/org/tiny/resolve/main/config.json"); resp.StatusCode != http.StatusOK || respBody != config ||
		resp.Header.Get("ETag") != `"`+blobID+`"` || resp.Header.Get("X-Repo-Commit") != sha {
		t.Errorf("the file through the mirror: %d %q %v", resp.StatusCode, respBody, resp.Header)
	}
	if resp, _ := in.get("/huggingface/org/tiny/resolve/main/pytorch_model.bin"); resp.StatusCode != http.StatusForbidden ||
		resp.Header.Get("X-Error-Code") != "PolicyRefused" {
		t.Errorf("a pickle: %d %v", resp.StatusCode, resp.Header)
	}
	if resp, respBody := in.get("/_metrics"); resp.StatusCode != http.StatusOK ||
		!strings.Contains(respBody, `kissmirror_hf_refused_total{repo="huggingface",class="pickle"} 1`) {
		t.Errorf("the refusal is not counted:\n%s", respBody)
	}
	if resp, respBody := in.get("/_status"); resp.StatusCode != http.StatusOK ||
		!strings.Contains(respBody, `"name":"huggingface"`) || !strings.Contains(respBody, `"format":"hf"`) {
		t.Errorf("/_status does not list the hf repo: %d\n%s", resp.StatusCode, respBody)
	}
	if code := in.stop(); code != 0 {
		t.Fatalf("exit code %d: %s", code, in.log.String())
	}
}

// `client-config` prints each hf guide, the format being registered with
// the binary (survey §9.3's snippet ids).
func TestClientConfigHF(t *testing.T) {
	path := writeConfig(t, "data: /d\nrepos:\n  huggingface:\n")
	for env, ids := range map[string][]string{
		"shell":      {"hf.env"},
		"python":     {"hf.python", "transformers.python", "datasets.python"},
		"cli":        {"hf.cli"},
		"vllm":       {"vllm.docker"},
		"ollama":     {"ollama.gguf"},
		"dockerfile": {"dockerfile.hf"},
		"limits":     {"repos.hf.yaml"},
	} {
		code, out, errs := runCLI("client-config", "huggingface", "--env", env, "--config", path, "--host", "http://mirror.example:8080")
		if code != 0 {
			t.Fatalf("%s: code %d, stderr %q", env, code, errs)
		}
		for _, id := range ids {
			if !strings.Contains(out, "["+id+"]") {
				t.Errorf("%s: no snippet %s:\n%s", env, id, out)
			}
		}
	}
}
