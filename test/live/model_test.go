//go:build live

package live

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"
)

// The Docker Model Runner row of the live suite (AI spec §4): the models of
// Docker Hub's ai/ namespace are OCI artifacts, and the demo set's docker
// repo serves them to the Model Runner with no entry of their own. The
// runner is its own container, docker/model-runner, which `docker model`
// drives over HTTP; MODEL_RUNNER_REGISTRY_MIRRORS names mirrors for Docker
// Hub, tried in order before registry-1.docker.io, as containerd's hosts
// are. The runner falls back to Docker Hub when the mirror fails, so the row
// asserts on the mirror's counters, not on the runner's answer alone.
//
// This row is live, not a matrix row: the runner image is about 1 GB and
// built for linux/amd64 only (it runs emulated on an arm64 host), and it
// takes a real GGUF model, which the fixture registry does not serve. The
// test drives the runner's API (POST /models/create, what `docker model
// pull` sends) rather than the CLI plugin, which a CI runner's Docker does
// not ship.

// modelRunnerImage is docker/model-runner:latest, pinned by its index digest,
// taken on 2026-09-28 with
//
//	docker buildx imagetools inspect docker/model-runner:latest
const modelRunnerImage = "docker/model-runner@sha256:5bdc2bac71c1b70453f7dec5b527031bc6d8d99b8d1b2a10a8bcca073ae257a3"

// aiModel is the smallest model of Docker Hub's ai/ namespace that the
// runner serves: SmolLM2 135M, Q4_0, one 87 MiB GGUF layer.
const aiModel = "ai/smollm2:135M-Q4_0"

func TestLiveDockerModel(t *testing.T) {
	requireDocker(t)
	requireDockerHub(t)
	in := start(t)
	// The image is linux/amd64 only: pulled for that platform, which is what
	// an arm64 host runs emulated.
	if out, err := exec.Command("docker", "pull", "-q", "--platform", "linux/amd64", modelRunnerImage).CombinedOutput(); err != nil {
		t.Fatalf("docker pull %s: %v\n%s", modelRunnerImage, err, out)
	}

	cold := in.metrics(t)
	began := time.Now()
	in.modelPull(t)
	afterCold := in.metrics(t)
	fetched := upstreamBytes(afterCold) - upstreamBytes(cold)
	if fetched < 80<<20 {
		t.Errorf("the cold pull fetched %s from Docker Hub through the mirror, less than the model: "+
			"the runner went around it", humanBytes(fetched))
	}
	t.Logf("cold: %s fetched from Docker Hub in %s", humanBytes(fetched), time.Since(began).Round(time.Millisecond))

	// Warm: a fresh runner, with no model of its own. The tag is
	// revalidated (a HEAD) once its ttl ran out; no blob comes from Docker
	// Hub again.
	before := in.metrics(t)
	began = time.Now()
	in.modelPull(t)
	after := in.metrics(t)
	if got := upstreamBytes(after) - upstreamBytes(before); got > maxWarmUpstreamBytes {
		t.Errorf("the warm pull fetched %s from Docker Hub.\nupstream requests by class, before: %v\nafter: %v",
			humanBytes(got), byClass(before), byClass(after))
	}
	if hits(after) == hits(before) {
		t.Errorf("the warm pull produced no cache hit at all: the runner went around the mirror")
	}
	t.Logf("warm: %.0f hits, %s from Docker Hub, in %s", hits(after)-hits(before),
		humanBytes(upstreamBytes(after)-upstreamBytes(before)), time.Since(began).Round(time.Millisecond))
}

// modelPull starts a fresh runner whose Docker Hub mirror is the instance,
// asks it for aiModel as `docker model pull` does, and removes it.
func (in *instance) modelPull(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), perStep)
	defer cancel()
	name := fmt.Sprintf("km-model-runner-%d", time.Now().UnixNano())
	args := []string{"run", "-d", "--name", name, "--platform", "linux/amd64", "-p", "127.0.0.1::12434",
		"-e", "MODEL_RUNNER_REGISTRY_MIRRORS=" + in.host}
	args = append(args, in.netArgs...)
	args = append(args, modelRunnerImage)
	if out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput(); err != nil {
		t.Fatalf("docker run model-runner: %v\n%s", err, out)
	}
	defer func() {
		if out, err := exec.Command("docker", "rm", "-f", name).CombinedOutput(); err != nil {
			t.Logf("docker rm %s: %v\n%s", name, err, out)
		}
	}()
	// With --network host (Linux), -p is ignored and the runner listens on
	// the host's own port; docker port then has nothing to report and
	// exits 1 saying so (Docker 28.0 and 29.10 both do), so it is not asked.
	base := "http://127.0.0.1:12434"
	if !slices.Contains(in.netArgs, "host") {
		port, err := exec.CommandContext(ctx, "docker", "port", name, "12434/tcp").Output()
		if err != nil {
			t.Fatalf("docker port: %v", err)
		}
		base = "http://" + strings.TrimSpace(strings.SplitN(string(port), "\n", 2)[0])
	}
	deadline := time.Now().Add(2 * time.Minute)
	for {
		resp, err := http.Get(base + "/models")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		if time.Now().After(deadline) {
			logs, _ := exec.Command("docker", "logs", name).CombinedOutput()
			t.Fatalf("the model runner never answered /models: %v\n%s", err, tail(string(logs), 30))
		}
		time.Sleep(200 * time.Millisecond)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/models/create",
		strings.NewReader(`{"from":"`+aiModel+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /models/create: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte("Model pulled successfully")) {
		logs, _ := exec.Command("docker", "logs", name).CombinedOutput()
		t.Fatalf("the runner did not pull %s (%d):\n%s\n%s", aiModel, resp.StatusCode, tail(string(body), 10), tail(string(logs), 30))
	}
}
