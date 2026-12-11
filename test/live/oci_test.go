//go:build live

package live

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

// The Docker Hub row of the live suite (OCI spec §11, acceptance criterion
// 11): dockerd pulls one real image through the mirror, which runs with no
// configuration file, so that the built-in docker repo and its docker.io
// preset are what answer. A second, fresh dockerd pulls it again and nothing
// is fetched from Docker Hub; and the pull budget Docker Hub states in its
// headers is on /_metrics afterwards.
//
// Docker Hub counts every manifest GET against an anonymous budget of 100
// per six hours per address, so the image is small and pulled cold once.

// alpineImage is alpine:3.20, pinned by its manifest-list digest, taken on
// 2026-09-24 with
//
//	docker buildx imagetools inspect alpine:3.20
//
// A pull by digest is what makes the warm pull a strict test: the objects it
// asks for are immutable, so the warm pull may fetch nothing at all.
const alpineImage = "alpine@sha256:d9e853e87e55526f6b2917df91a2115c36dd7c696a35be12163d44e6e2a4b6bc"

// dindRow is the matrix row whose Docker-in-Docker image this suite runs, so
// that the bot that bumps the matrix's digests bumps this row too.
const dindRow = "dockerd-mirror"

func TestLiveDockerHub(t *testing.T) {
	requireDocker(t)
	requireDockerHub(t)
	liveDockerHub(t, start(t))
}

// liveDockerHub is the row itself, against a running instance.
func liveDockerHub(t *testing.T, in *instance) {
	dind := matrixImage(t, dindRow)
	pull(t, "dind", dind)

	host, netArgs := in.daemonHost()
	t.Logf("pulling %s through %s from Docker Hub", alpineImage, host)

	cold := in.metrics(t)
	in.dockerPull(t, dind, host, netArgs, alpineImage)
	afterCold := in.metrics(t)
	fetched := upstreamBytes(afterCold) - upstreamBytes(cold)
	if fetched == 0 {
		t.Errorf("the cold pull fetched nothing from Docker Hub: it did not go through the mirror")
	}
	t.Logf("cold: %s fetched from Docker Hub in %.0f 2xx answers", humanBytes(fetched),
		upstream2xx(afterCold)-upstream2xx(cold))

	// Acceptance criterion 11: Docker Hub's pull budget, from the headers of
	// its manifest answers, on the gauges of OCI spec §7.3.
	limit := series(afterCold, "kissmirror_upstream_ratelimit_limit", `repo="docker"`, `upstream="docker.io"`)
	remaining := series(afterCold, "kissmirror_upstream_ratelimit_remaining", `repo="docker"`, `upstream="docker.io"`)
	if limit <= 0 {
		t.Errorf("kissmirror_upstream_ratelimit_limit{repo=\"docker\"} is %g after a pull from Docker Hub: "+
			"the ratelimit-limit header was not read, or Docker Hub no longer sends it", limit)
	}
	t.Logf("Docker Hub's pull budget for this address: %g of %g left", remaining, limit)

	// Warm: a fresh dockerd, with nothing of its own, pulls the same digest.
	before := in.metrics(t)
	in.dockerPull(t, dind, host, netArgs, alpineImage)
	after := in.metrics(t)
	if got := upstreamBytes(after) - upstreamBytes(before); got != 0 {
		t.Errorf("the warm pull fetched %s from Docker Hub, and an image pulled by digest is immutable: "+
			"it must come from the store whole.\nupstream requests by class, before: %v\nafter: %v",
			humanBytes(got), byClass(before), byClass(after))
	}
	if got := hits(after) - hits(before); got == 0 {
		t.Errorf("the warm pull produced no cache hit at all: it did not go through the mirror")
	}
	t.Logf("warm: %.0f hits, %s from Docker Hub", hits(after)-hits(before),
		humanBytes(upstreamBytes(after)-upstreamBytes(before)))
}

// daemonHost is how a dockerd inside a container reaches the instance. Never
// the host's network, even on Linux: a dockerd that shares it takes over the
// host's own bridge and firewall rules. The host gateway is where the
// default listener, which binds every interface, is reached instead.
func (in *instance) daemonHost() (string, []string) {
	_, port, _ := net.SplitHostPort(in.addr)
	return "http://host.docker.internal:" + port, []string{"--add-host=host.docker.internal:host-gateway"}
}

// dockerPull starts a fresh dockerd whose daemon.json is the Docker Engine
// guide's for a plain-HTTP instance (internal/format/oci/guides), and pulls
// the image through it: a Docker Hub reference through registry-mirrors, or
// <host:port>/<repo>/<name> through a named repo.
func (in *instance) dockerPull(t *testing.T, dind, host string, netArgs []string, image string) {
	t.Helper()
	hostPort := strings.TrimPrefix(host, "http://")
	script := fmt.Sprintf(`set -e
mkdir -p /etc/docker
cat > /etc/docker/daemon.json <<'KM_EOF'
{
  "registry-mirrors": ["%s"],
  "insecure-registries": ["%s"]
}
KM_EOF
# dind mounts an empty tmpfs over /tmp; nothing of this script lives there.
dind dockerd --host=unix:///var/run/docker.sock >/var/log/dockerd.log 2>&1 &
i=0
until docker info >/dev/null 2>&1; do
  i=$((i+1))
  if [ $i -gt 600 ]; then cat /var/log/dockerd.log; exit 1; fi
  sleep 0.1
done
docker pull %s
docker image inspect %s >/dev/null
echo KM-OK
`, host, hostPort, image, image)

	args := []string{"run", "--rm", "-i", "--privileged"}
	args = append(args, netArgs...)
	args = append(args, "--entrypoint", "/bin/sh", dind, "-s")
	ctx, cancel := context.WithTimeout(context.Background(), perStep)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", args...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	cmd.Stdin = strings.NewReader(script)
	err := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("docker pull: timed out after %s:\n%s", perStep, tail(out.String(), 40))
	}
	if err != nil || !strings.Contains(out.String(), "KM-OK") {
		t.Fatalf("docker pull through the mirror: %v:\n%s", err, tail(out.String(), 60))
	}
	t.Logf("%s", tail(out.String(), 12))
}

// matrixImage is the image of one matrix row, pinned by its digest.
func matrixImage(t *testing.T, id string) string {
	t.Helper()
	var m struct {
		Rows []struct {
			ID     string `yaml:"id"`
			Image  string `yaml:"image"`
			Digest string `yaml:"digest"`
		} `yaml:"rows"`
	}
	path := filepath.Join(repoRoot(t), "test", "e2e", "matrix.yaml")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(b, &m); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	for _, r := range m.Rows {
		if r.ID == id && r.Digest != "" {
			return r.Image + "@" + r.Digest
		}
	}
	t.Fatalf("%s has no row %q with a digest: the live suite reuses the matrix's images", path, id)
	return ""
}

// series sums the series of one family whose labels hold every fragment.
func series(m map[string]float64, name string, labels ...string) float64 {
	var sum float64
	for s, v := range m {
		if s != name && !strings.HasPrefix(s, name+"{") {
			continue
		}
		ok := true
		for _, l := range labels {
			if !strings.Contains(s, l) {
				ok = false
			}
		}
		if ok {
			sum += v
		}
	}
	return sum
}

// requireDockerHub skips the row when Docker Hub cannot be reached. Its API
// answers /v2/ with 401 to an anonymous client, which is an answer.
func requireDockerHub(t *testing.T) {
	t.Helper()
	c := &http.Client{Timeout: 15 * time.Second}
	resp, err := c.Get("https://registry-1.docker.io/v2/")
	if err != nil {
		skipOrFail(t, fmt.Sprintf("Docker Hub is not reachable: %v", err))
		return
	}
	resp.Body.Close()
	if resp.StatusCode >= 500 {
		skipOrFail(t, fmt.Sprintf("Docker Hub answered %d", resp.StatusCode))
	}
}

// nvcrImage is NVIDIA's distroless Go image v4.1.4 on nvcr.io, pinned by its
// index digest (13.7 MB for linux/arm64, taken on 2026-09-28 with
//
//	docker buildx imagetools inspect nvcr.io/nvidia/distroless/go:v4.1.4
//
// ): public, so pulled with the anonymous token nvcr.io/proxy_auth gives,
// and small.
const nvcrImage = "nvidia/distroless/go@sha256:965c2a14a594d7d467bbe9a6517d958cee22ed035333097bdc216da68fd55ba5"

// The nvcr row of the live suite (AI spec §4): the catalogue's nvcr entry,
// listed by its bare name, serves a public NGC image to a fresh dockerd
// through <mirror>/nvcr/<name>, anonymously; a second, fresh dockerd pulls
// it again and nothing is fetched from nvcr.io. dockerd sends its Accept as
// one line per media type, and nvcr.io answers a platform manifest 404 to
// the first line alone: the cold pull is also the check that every line is
// forwarded (Plan S ruling S18) and that the 8 KiB bound leaves a real
// client's list alone.
func TestLiveNVCR(t *testing.T) {
	requireDocker(t)
	requireRegistry(t, "https://nvcr.io/v2/")
	in := start(t, "docker", "nvcr")
	dind := matrixImage(t, dindRow)
	pull(t, "dind", dind)
	host, netArgs := in.daemonHost()
	image := strings.TrimPrefix(host, "http://") + "/nvcr/" + nvcrImage

	cold := in.metrics(t)
	began := time.Now()
	in.dockerPull(t, dind, host, netArgs, image)
	afterCold := in.metrics(t)
	fetched := upstreamBytes(afterCold) - upstreamBytes(cold)
	if fetched == 0 {
		t.Errorf("the cold pull fetched nothing from nvcr.io: it did not go through the mirror")
	}
	t.Logf("cold: %s fetched from nvcr.io in %s", humanBytes(fetched), time.Since(began).Round(time.Millisecond))

	before := in.metrics(t)
	began = time.Now()
	in.dockerPull(t, dind, host, netArgs, image)
	after := in.metrics(t)
	if got := upstreamBytes(after) - upstreamBytes(before); got != 0 {
		t.Errorf("the warm pull fetched %s from nvcr.io, and an image pulled by digest is immutable.\n"+
			"upstream requests by class, before: %v\nafter: %v", humanBytes(got), byClass(before), byClass(after))
	}
	if hits(after) == hits(before) {
		t.Errorf("the warm pull produced no cache hit at all: it did not go through the mirror")
	}
	t.Logf("warm: %.0f hits, nothing from nvcr.io, in %s", hits(after)-hits(before), time.Since(began).Round(time.Millisecond))
}

// requireRegistry skips a row when its registry cannot be reached. A
// registry answers /v2/ with 401 to an anonymous client, which is an answer.
func requireRegistry(t *testing.T, v2 string) {
	t.Helper()
	c := &http.Client{Timeout: 15 * time.Second}
	resp, err := c.Get(v2)
	if err != nil {
		skipOrFail(t, fmt.Sprintf("%s is not reachable: %v", v2, err))
		return
	}
	resp.Body.Close()
	if resp.StatusCode >= 500 {
		skipOrFail(t, fmt.Sprintf("%s answered %d", v2, resp.StatusCode))
	}
}
