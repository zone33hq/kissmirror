//go:build live

package live

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/admin"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/format/pypi"
	"github.com/jonhicks/kissmirror/internal/guides"
)

// The PyTorch and NVIDIA case of the live suite (AI spec §4): the catalogue's
// PyTorch indexes, one per variant, and NVIDIA's, listed by their bare
// names, with pip and uv running the pypi guide's own environment snippets
// (internal/format/pypi/guides) rendered for each repo.
//
// A PyTorch page links to four hosts (checked on 2026-09-28): its own, with
// relative /whl/ links (certifi), download-r2.pytorch.org (torchvision,
// with PEP 658 core metadata, 2 to 8 MB; torchvision stopped at 2.11 and has
// no cu132 build), files.pythonhosted.org (filelock) and
// pypi.nvidia.com (nvidia-nvtx-cu12). One small project from each is
// downloaded without its dependencies, so that a file host the preset
// lacks shows as a missing file and a warning event, and the core metadata
// the installers ask for first is asserted stored. torch itself (about
// 200 MB for the CPU build) is downloaded only when KISSMIRROR_LIVE_TORCH=1.

// pytorchVariants are the catalogue's PyTorch entries, with the client that
// runs each: pip for three, uv for the last, so that both installers go
// through the pages and the file hosts.
var pytorchVariants = []struct{ repo, client string }{
	{"pytorch-cpu", "pip"},
	{"pytorch-cu126", "pip"},
	{"pytorch-cu130", "pip"},
	{"pytorch-cu132", "uv"},
}

// pytorchProjects are the four projects, one per host a PyTorch page links
// to.
var pytorchProjects = []string{"torchvision", "filelock", "nvidia-nvtx-cu12", "certifi"}

func TestLivePyTorch(t *testing.T) {
	requireDocker(t)
	requirePyTorchHosts(t)
	repos := []string{"nvidia-pypi"}
	for _, v := range pytorchVariants {
		repos = append(repos, v.repo)
	}
	cfgPath, cfg := pypiConfig(t, repos)
	in := launch(t, binary(t), "--config", cfgPath)
	if in == nil {
		return
	}
	reg := guides.New()
	for _, tpl := range pypi.Guides() {
		reg.Add(config.FormatPyPI, tpl)
	}
	images := map[string]string{"pip": matrixImage(t, "pip-latest"), "uv": matrixImage(t, "uv")}
	for name, ref := range images {
		pull(t, name, ref)
	}
	snippet := func(t *testing.T, env, id, repo string) string {
		t.Helper()
		s, err := reg.Snippet(env, id, guides.DataForConfig(in.host, cfg.Repo(repo), cfg))
		if err != nil {
			t.Fatal(err)
		}
		return s.Body
	}

	for _, v := range pytorchVariants {
		t.Run(v.repo, func(t *testing.T) {
			start := time.Now()
			var script string
			switch v.client {
			case "pip":
				script = snippet(t, "pip", "pip.env", v.repo) + "\n" +
					"cd /tmp && pip download --no-deps --no-cache-dir -v " + strings.Join(pytorchProjects, " ") + "\n"
			case "uv":
				script = snippet(t, "uv", "uv.env", v.repo) + "\n" +
					"export UV_NO_CACHE=1\ncd /tmp && uv venv -q v && . v/bin/activate\n" +
					"uv pip install -v --no-deps " + strings.Join(pytorchProjects, " ") + "\n"
			}
			out := in.pypiRun(t, images[v.client], "set -e\n"+script+"echo KM-OK\n")
			if v.client == "pip" && !strings.Contains(out, "Obtaining dependency information for torchvision from "+in.host+"/"+v.repo+"/files/") {
				t.Errorf("pip did not take torchvision's core metadata from the mirror:\n%s", tail(out, 30))
			}
			// pip reads the core metadata before it downloads a wheel, even
			// without dependencies; uv with --no-deps does not ask for it
			// (checked with uv 0.9.30), so its run proves the files only.
			var withMetadata []string
			if v.client == "pip" {
				withMetadata = []string{"torchvision"}
			}
			in.assertPyPIRepo(t, v.repo, pytorchProjects, withMetadata)
			t.Logf("%s with %s: %s", v.repo, v.client, time.Since(start).Round(100*time.Millisecond))
		})
	}

	t.Run("nvidia-pypi", func(t *testing.T) {
		start := time.Now()
		out := in.pypiRun(t, images["pip"], "set -e\n"+snippet(t, "pip", "pip.env", "nvidia-pypi")+"\n"+
			"cd /tmp && pip download --no-deps --no-cache-dir nvidia-nvtx-cu12\necho KM-OK\n")
		if !strings.Contains(out, "Saved ./nvidia_nvtx_cu12-") {
			t.Errorf("pip saved no nvidia-nvtx-cu12 wheel:\n%s", tail(out, 30))
		}
		in.assertPyPIRepo(t, "nvidia-pypi", []string{"nvidia-nvtx-cu12"}, nil)
		t.Logf("nvidia-pypi with pip: %s", time.Since(start).Round(100*time.Millisecond))
	})

	// torch itself, cold then warm: the warm download reaches no upstream.
	t.Run("torch", func(t *testing.T) {
		if os.Getenv("KISSMIRROR_LIVE_TORCH") != "1" {
			t.Skip("KISSMIRROR_LIVE_TORCH=1 downloads torch for CPU, about 200 MB, twice")
		}
		script := "set -e\n" + snippet(t, "pip", "pip.env", "pytorch-cpu") + "\n" +
			"cd /tmp && pip download --no-deps --no-cache-dir torch\necho KM-OK\n"
		start := time.Now()
		in.pypiRun(t, images["pip"], script)
		cold := time.Since(start)
		before := in.metrics(t)
		start = time.Now()
		in.pypiRun(t, images["pip"], script)
		after := in.metrics(t)
		if got := upstreamBytes(after) - upstreamBytes(before); got > maxWarmUpstreamBytes {
			t.Errorf("the warm torch download pulled %s from the upstream", humanBytes(got))
		}
		t.Logf("torch: cold %s, warm %s", cold.Round(100*time.Millisecond), time.Since(start).Round(100*time.Millisecond))
	})
}

// pypiConfig writes the configuration of the case: the repos listed by their
// bare names, which is how a user turns them on (defaults first-run spec
// §2.1), so that the catalogue's definitions are what runs.
func pypiConfig(t *testing.T, repos []string) (string, *config.Config) {
	t.Helper()
	var b strings.Builder
	fmt.Fprintf(&b, "listen: \"0.0.0.0:0\"\nadmin_listen: \"127.0.0.1:0\"\ndata: %q\nshutdown_drain: 0s\nrepos:\n", t.TempDir())
	for _, r := range repos {
		fmt.Fprintf(&b, "  %s:\n", r)
	}
	path := filepath.Join(t.TempDir(), "kissmirror.yaml")
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(config.Options{Path: path})
	if err != nil {
		t.Fatalf("the case's configuration: %v", err)
	}
	for _, r := range repos {
		if repo := cfg.Repo(r); repo == nil || !repo.Builtin {
			t.Fatalf("%s is not a built-in repo: %+v", r, repo)
		}
	}
	return path, cfg
}

// pypiRun runs one script in a fresh container of the image.
func (in *instance) pypiRun(t *testing.T, ref, script string) string {
	t.Helper()
	args := append([]string{"run", "--rm", "-i"}, in.netArgs...)
	args = append(args, "--entrypoint", "/bin/sh", ref, "-s")
	ctx, cancel := context.WithTimeout(context.Background(), perStep)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", args...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	cmd.Stdin = strings.NewReader(script)
	err := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("timed out after %s:\n%s", perStep, tail(out.String(), 40))
	}
	if err != nil || !strings.Contains(out.String(), "KM-OK") {
		t.Fatalf("%v:\n%s", err, tail(out.String(), 60))
	}
	return out.String()
}

// assertPyPIRepo checks what the mirror holds for a repo after its case: a
// distribution file of every project, the core metadata of the projects
// that advertise it, and no event saying that a page's files were dropped
// for their host (pypi.Filter's warning, which is how a missing file_hosts
// entry shows).
func (in *instance) assertPyPIRepo(t *testing.T, repo string, projects, withMetadata []string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	res, err := admin.New(in.admin).Objects(ctx, admin.ObjectsQuery{Repo: repo, Walk: true})
	if err != nil {
		t.Fatalf("admin objects of %s: %v", repo, err)
	}
	files, metadata := map[string]bool{}, map[string]bool{}
	for _, o := range res.Objects {
		segs := strings.Split(o.Key, "/")
		if len(segs) != 3 || segs[0] != "files" {
			continue
		}
		switch o.Kind {
		case "file":
			files[segs[1]] = true
		case "metadata":
			metadata[segs[1]] = true
		}
	}
	for _, p := range projects {
		if !files[p] {
			t.Errorf("%s holds no file of %s (%d objects)", repo, p, len(res.Objects))
		}
	}
	for _, p := range withMetadata {
		if !metadata[p] {
			t.Errorf("%s holds no core metadata of %s: the installer did not get it through the mirror", repo, p)
		}
	}
	resp, err := http.Get("http://" + in.addr + "/_status")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var status struct {
		Events []struct{ Level, Repo, Message string }
	}
	if err := json.NewDecoder(resp.Body).Decode(&status); err != nil {
		t.Fatal(err)
	}
	for _, ev := range status.Events {
		if strings.Contains(ev.Message, "are not served") {
			t.Errorf("%s: %s", ev.Repo, ev.Message)
		}
	}
	t.Logf("%s: %d objects, files of %d projects, core metadata of %d", repo, len(res.Objects), len(files), len(metadata))
}

// requirePyTorchHosts skips the case when the indexes cannot be reached.
func requirePyTorchHosts(t *testing.T) {
	t.Helper()
	c := &http.Client{Timeout: 15 * time.Second}
	for _, u := range []string{"https://download.pytorch.org/whl/cpu/torchvision/", "https://pypi.nvidia.com/nvidia-nvtx-cu12/"} {
		resp, err := c.Get(u)
		if err != nil {
			skipOrFail(t, fmt.Sprintf("%s is not reachable: %v", u, err))
			return
		}
		resp.Body.Close()
		if resp.StatusCode >= 400 {
			skipOrFail(t, fmt.Sprintf("%s answered %d", u, resp.StatusCode))
			return
		}
	}
}
