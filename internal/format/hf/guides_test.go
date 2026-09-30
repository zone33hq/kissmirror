package hf

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/guides"
)

// wantGuideSnippets is the fixed vocabulary of survey §9.3: the client
// matrix runs each identifier, so a guide that loses one breaks the matrix.
var wantGuideSnippets = map[string][]string{
	"shell":      {"hf.env"},
	"python":     {"hf.python", "transformers.python", "datasets.python"},
	"cli":        {"hf.cli"},
	"vllm":       {"vllm.docker"},
	"ollama":     {"ollama.gguf"},
	"dockerfile": {"dockerfile.hf"},
	"limits":     {"repos.hf.yaml"},
}

func hfRepo(edit func(*config.Repo)) *config.Repo {
	r := &config.Repo{Name: "huggingface", Format: config.FormatHF, Refuse: []string{config.HFClassPickle, config.HFClassRemoteCode},
		Upstreams: []*config.Upstream{{Preset: "huggingface.co", Name: "huggingface.co", URL: "https://huggingface.co/"}}}
	if edit != nil {
		edit(r)
	}
	return r
}

// render renders every guide into env -> the rendered guide.
func render(t *testing.T, d guides.Data) map[string]guides.Guide {
	t.Helper()
	out := map[string]guides.Guide{}
	for _, tpl := range Templates() {
		g, err := tpl.Render(d)
		if err != nil {
			t.Fatalf("%s: %v", tpl.Env(), err)
		}
		out[tpl.Env()] = g
	}
	return out
}

func snippet(g guides.Guide, id string) string {
	for _, s := range g.Snippets {
		if s.ID == id {
			return s.Body
		}
	}
	return ""
}

func TestGuidesCoverTheEnvironments(t *testing.T) {
	reg := guides.New()
	for _, tpl := range Templates() {
		reg.Add(config.FormatHF, tpl)
	}
	if envs := reg.Envs(config.FormatHF); strings.Join(envs, ",") != "shell,python,cli,vllm,ollama,dockerfile,limits" {
		t.Fatalf("environments: %v", envs)
	}
	all := render(t, guides.Data{Host: "https://mirror.example", Repo: hfRepo(nil)})
	for env, ids := range wantGuideSnippets {
		g := all[env]
		if g.Format != config.FormatHF || g.Purpose == "" || g.Check == "" || len(g.Pitfalls) == 0 {
			t.Errorf("%s: %+v", env, g)
		}
		if len(g.Snippets) != len(ids) {
			t.Errorf("%s: %d snippets", env, len(g.Snippets))
		}
		for _, id := range ids {
			if snippet(g, id) == "" {
				t.Errorf("%s: no snippet %s", env, id)
			}
		}
	}
}

// Every snippet names the repo's endpoint and leaves out the classes it
// refuses, which a whole-repo download would stop at (§8.2).
func TestGuidesEndpointAndExcludes(t *testing.T) {
	all := render(t, guides.Data{Host: "https://mirror.example", Repo: hfRepo(nil)})
	for env, ids := range wantGuideSnippets {
		for _, id := range ids {
			if env != "limits" && !strings.Contains(snippet(all[env], id), "https://mirror.example/huggingface") {
				t.Errorf("%s/%s does not name the endpoint:\n%s", env, id, snippet(all[env], id))
			}
		}
	}
	cli := snippet(all["cli"], "hf.cli")
	for _, want := range []string{`export HF_ENDPOINT=https://mirror.example/huggingface`, `export HF_HUB_DISABLE_XET=1`, `--exclude "*.[bB][iI][nN]"`, `--exclude "*.[pP][yY]"`, `hf download "${MODEL:-hf-internal-testing/tiny-random-bert}"`} {
		if !strings.Contains(cli, want) {
			t.Errorf("hf.cli lacks %q:\n%s", want, cli)
		}
	}
	if strings.Contains(cli, `"*.h5"`) {
		t.Errorf("keras is not refused, and not excluded:\n%s", cli)
	}
	if py := snippet(all["python"], "hf.python"); !strings.Contains(py, `ignore_patterns=["*.[bB][iI][nN]", "*.[cC][kK][pP][tT]", "*.[dD][iI][lL][lL]", "*.[jJ][oO][bB][lL][iI][bB]", "*.[nN][pP][yY]", "*.[nN][pP][zZ]", "*.[pP][iI][cC][kK][lL][eE]", "*.[pP][kK][lL]", "*.[pP][tT]", "*.[pP][tT][hH]", "*.[pP][yY]"]`) {
		t.Errorf("hf.python:\n%s", py)
	}
	off := render(t, guides.Data{Host: "http://mirror.example:8080", Insecure: true, Repo: hfRepo(func(r *config.Repo) { r.Refuse = []string{} })})
	if cli := snippet(off["cli"], "hf.cli"); strings.Contains(cli, "--exclude") || !strings.Contains(cli, "http://mirror.example:8080/huggingface") {
		t.Errorf("no policy:\n%s", cli)
	}
	if !strings.Contains(strings.Join(off["cli"].Pitfalls, "\n"), "plain http") {
		t.Error("no plain http pitfall")
	}
}

// The mirror refuses a class whatever the case of the file name, and
// huggingface_hub matches ignore_patterns and --exclude with fnmatch, which
// is case-sensitive on Linux: each pattern matches every case, so that a
// whole-repo download of MODEL.BIN leaves it out too (the review of Plan U,
// U-M9).
func TestExcludesMatchEveryCase(t *testing.T) {
	for in, want := range map[string]string{"*.bin": "*.[bB][iI][nN]", "*.h5": "*.[hH]5", "*.py": "*.[pP][yY]"} {
		if got := caseless(in); got != want {
			t.Errorf("%s: %s", in, got)
		}
	}
	text := strings.Join(render(t, guides.Data{Host: "https://m", Repo: hfRepo(nil)})["cli"].Pitfalls, "\n")
	if !strings.Contains(text, "(*.bin *.ckpt") || !strings.Contains(text, "in any case") {
		t.Errorf("the policy pitfall:\n%s", text)
	}
}

// The vLLM snippet names the image by its release, as its own pitfall asks,
// and says the client matrix does not run it (U-M9).
func TestGuidesVLLMPinned(t *testing.T) {
	g := render(t, guides.Data{Host: "https://m", Repo: hfRepo(nil)})["vllm"]
	if s := snippet(g, "vllm.docker"); !strings.Contains(s, "vllm/vllm-openai:v0.30.0 ") || strings.Contains(s, ":latest") {
		t.Errorf("vllm.docker:\n%s", s)
	}
	if text := strings.Join(g.Pitfalls, "\n"); !strings.Contains(text, "not run by the client matrix") {
		t.Errorf("vllm pitfalls:\n%s", text)
	}
}

// The limits guide names the other hosts the Hub was seen redirecting files
// to, that deny and allow match a dataset under datasets/, and how to see
// why a file a client calls missing was refused (U-M9, U-M11, survey U23).
func TestGuidesLimitsAdditions(t *testing.T) {
	text := strings.Join(render(t, guides.Data{Host: "https://m", Repo: hfRepo(nil)})["limits"].Pitfalls, "\n")
	for _, want := range []string{
		"cas-bridge.xethub.hf.co", "cdn-lfs.hf.co", "cdn-lfs-us-1.hf.co", "as seen on 2026-09-28",
		"deny: [some-org/*] does not deny datasets/some-org/", "datasets/some-org/*",
		"curl -sI https://m/huggingface/<id>/resolve/main/<file>", "X-Error-Message",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("limits lacks %q:\n%s", want, text)
		}
	}
}

// The token is a KissMirror token, commented out so that the snippet runs
// anonymously as it is (auth spec §11, AI spec §8.3).
func TestGuidesToken(t *testing.T) {
	env := snippet(render(t, guides.Data{Host: "https://m", Repo: hfRepo(nil), Token: "km_secret"})["shell"], "hf.env")
	if !strings.Contains(env, "# export HF_TOKEN=km_secret") {
		t.Errorf("%s", env)
	}
	env = snippet(render(t, guides.Data{Host: "https://m", Repo: hfRepo(nil)})["shell"], "hf.env")
	if !strings.Contains(env, "# export HF_TOKEN="+guides.Placeholder) {
		t.Errorf("%s", env)
	}
}

// The shell snippet turns off the two client requests outside HF_ENDPOINT
// that a setting can turn off, so that an air-gapped site that sources it
// sees none of them refused (AI spec §9.1; survey U23). The hf CLI snippet
// keeps the bare environment.
func TestGuidesShellTurnsOffClientEgress(t *testing.T) {
	g := render(t, guides.Data{Host: "https://m", Repo: hfRepo(nil)})
	env := snippet(g["shell"], "hf.env")
	for _, want := range []string{"\nexport HF_HUB_DISABLE_UPDATE_CHECK=1\n", "\nexport HF_UPDATE_DOWNLOAD_COUNTS=0\n", "no route out"} {
		if !strings.Contains(env+"\n", want) {
			t.Errorf("hf.env lacks %q:\n%s", want, env)
		}
	}
	if cli := snippet(g["cli"], "hf.cli"); strings.Contains(cli, "HF_HUB_DISABLE_UPDATE_CHECK") {
		t.Errorf("hf.cli:\n%s", cli)
	}
}

// The limits guide says what the repo accepts, refuses and allows, what is
// not served, the egress hosts, the disk, and why a Hub token (§9.1; survey
// U14, U17, U23).
func TestGuidesLimits(t *testing.T) {
	g := render(t, guides.Data{Host: "https://m", Repo: hfRepo(func(r *config.Repo) {
		r.Gated = []string{"meta-llama/Llama-3.1-8B"}
		r.Allow = []config.HFAllow{{Repo: "old/model", Classes: []string{config.HFClassPickle}, Reason: "SEC-1"}}
	})})["limits"]
	text := strings.Join(g.Pitfalls, "\n")
	for _, want := range []string{
		"Gated repos this repo accepts: meta-llama/Llama-3.1-8B.",
		"refuses the files of class pickle, remote_code",
		"old/model may fetch pickle (SEC-1)",
		"Not served: Spaces", "Parquet conversion API", "git clone",
		"huggingface.co and us.aws.cdn.hf.co",
		"500 API requests per 5 minutes", "a Hub token raises it",
		"Disk:",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("limits lacks %q:\n%s", want, text)
		}
	}
	none := strings.Join(render(t, guides.Data{Host: "https://m", Repo: hfRepo(nil)})["limits"].Pitfalls, "\n")
	if !strings.Contains(none, "No gated repo is accepted") {
		t.Errorf("%s", none)
	}
}

// The limits guide lists what the clients ask outside HF_ENDPOINT, which an
// air-gapped site sees refused, with the setting that turns each off where
// one exists (checked with a logging proxy against huggingface_hub 1.33 and
// 2.0 and datasets 5.0.1), and how transformers reports a refused file,
// which is not with the mirror's reason (survey U23).
func TestGuidesLimitsClientEgress(t *testing.T) {
	text := strings.Join(render(t, guides.Data{Host: "https://mirror.example:8443", Repo: hfRepo(nil)})["limits"].Pitfalls, "\n")
	for _, want := range []string{
		"pypi.org", "HF_HUB_DISABLE_UPDATE_CHECK=1",
		"s3.amazonaws.com", "HF_UPDATE_DOWNLOAD_COUNTS=0",
		"datasets-server.mirror.example", "no setting turns it off",
		"does not appear to have a file named", "We couldn't connect to",
		"X-Error-Message", "hf: file refused",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("limits lacks %q:\n%s", want, text)
		}
	}
}

// The example of the limits guide is a configuration that loads (§8.1).
func TestGuidesLimitsExampleLoads(t *testing.T) {
	yaml := snippet(render(t, guides.Data{Host: "https://m", Repo: hfRepo(nil)})["limits"], "repos.hf.yaml")
	dir := t.TempDir()
	token := filepath.Join(dir, "hf-token")
	if err := os.WriteFile(token, []byte("hf_x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "kissmirror.yaml")
	text := "data: " + dir + "\n" + strings.ReplaceAll(yaml, "/etc/kissmirror/hf-token", token)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(config.Options{Path: path})
	if err != nil {
		t.Fatalf("%v\n%s", err, text)
	}
	r := cfg.Repo("huggingface")
	if r == nil || len(r.Gated) != 2 || len(r.Refuse) != 2 || len(r.Allow) != 1 || r.Upstreams[0].Auth == nil {
		t.Errorf("%+v", r)
	}
}

// The shell snippets are shell, the Python ones Python (when the tools are
// there to say so).
func TestGuidesSyntax(t *testing.T) {
	all := render(t, guides.Data{Host: "https://m", Repo: hfRepo(nil)})
	for env, ids := range wantGuideSnippets {
		for _, id := range ids {
			var tpl guides.Snippet
			for _, s := range all[env].Snippets {
				if s.ID == id {
					tpl = s
				}
			}
			var cmd *exec.Cmd
			switch tpl.Lang {
			case "bash":
				cmd = exec.Command("bash", "-n")
			case "python":
				cmd = exec.Command("python3", "-c", "import sys, ast; ast.parse(sys.stdin.read())")
			default:
				continue
			}
			if _, err := exec.LookPath(cmd.Args[0]); err != nil {
				t.Logf("%s: no %s", id, cmd.Args[0])
				continue
			}
			cmd.Stdin = strings.NewReader(tpl.Body)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("%s: %v\n%s\n%s", id, err, out, tpl.Body)
			}
		}
	}
}

// The Ollama guide fetches one GGUF file through the mirror and imports it
// with ollama create, since ollama pull cannot go through KissMirror yet
// (AI spec §14.5): the file comes from ${MODEL} and ${GGUF}, with a tiny
// public default, and the Modelfile names the file hf downloaded. GGUF is
// no refused class, so nothing is excluded.
func TestGuidesOllama(t *testing.T) {
	g := render(t, guides.Data{Host: "https://mirror.example", Repo: hfRepo(nil)})["ollama"]
	s := snippet(g, "ollama.gguf")
	for _, want := range []string{
		"export HF_ENDPOINT=https://mirror.example/huggingface",
		`hf download "${MODEL:-bartowski/SmolLM2-135M-Instruct-GGUF}" "${GGUF:-SmolLM2-135M-Instruct-Q4_K_M.gguf}" --local-dir ./models`,
		"FROM ./models/${GGUF:-SmolLM2-135M-Instruct-Q4_K_M.gguf}",
		`ollama create "${NAME:-smollm2-135m}" -f Modelfile`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("ollama.gguf lacks %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "--exclude") || strings.Contains(s, "ollama pull") {
		t.Errorf("ollama.gguf:\n%s", s)
	}
	if c := classOf("models/" + exampleOllamaFile); c != "" {
		t.Errorf("a GGUF file is of class %q", c)
	}
	text := strings.Join(g.Pitfalls, "\n")
	for _, want := range []string{
		"`ollama pull` through KissMirror is not supported yet (the Ollama client needs the registry to redirect downloads to another host); download the GGUF through this repo instead.",
		"GGUF is no refused class",
		"The snippet writes ./models and a Modelfile in the current directory, and overwrites a Modelfile there: run it in an empty directory.",
		"Large models are published as split GGUFs (`*-00001-of-0000N.gguf`); ollama create needs a single-file quantisation, so pick one.",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("ollama pitfalls lack %q:\n%s", want, text)
		}
	}
}
