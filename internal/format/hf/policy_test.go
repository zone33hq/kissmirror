package hf

import (
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zone33hq/kissmirror/internal/config"
)

// The classes of AI spec §8.2, matched without case (U7).
func TestClassOf(t *testing.T) {
	for file, want := range map[string]string{
		"pytorch_model.bin": config.HFClassPickle, "MODEL.BIN": config.HFClassPickle, "a/b/c.pt": config.HFClassPickle,
		"x.pth": config.HFClassPickle, "x.ckpt": config.HFClassPickle, "x.pkl": config.HFClassPickle,
		"x.pickle": config.HFClassPickle, "x.joblib": config.HFClassPickle, "x.dill": config.HFClassPickle,
		"x.npy": config.HFClassPickle, "x.npz": config.HFClassPickle,
		"tf_model.h5": config.HFClassKeras, "m.keras": config.HFClassKeras,
		"modeling_x.py": config.HFClassRemoteCode, "squad.PY": config.HFClassRemoteCode,
		"model.safetensors": "", "m.gguf": "", "model.onnx": "", "flax_model.msgpack": "", "config.json": "",
		"tokenizer.json": "", "train.parquet": "", "data.arrow": "", "a.csv": "", "README.md": "", "bin": "", ".bin/x": "",
	} {
		if got := classOf(file); got != want {
			t.Errorf("classOf(%s) = %q, want %q", file, got, want)
		}
	}
}

// deny, gated and allow match any spelling of an id (U7), and allow lifts
// only the classes it lists for the repos it names (§8.2).
func TestPolicy(t *testing.T) {
	p := newPolicy(&config.Repo{
		Deny:   []string{"Evil-Org/*"},
		Gated:  []string{"meta-llama/Llama-3.1-8B", "google/gemma-*", "datasets/some-org/set"},
		Refuse: []string{config.HFClassPickle, config.HFClassRemoteCode},
		Allow:  []config.HFAllow{{Repo: "Legacy/*", Classes: []string{config.HFClassPickle}, Reason: "r"}},
	})
	if !p.denied("evil-org/x") || !p.denied("x/y", "EVIL-ORG/Y") || p.denied("good/x") {
		t.Error("deny")
	}
	if !p.accepted("META-LLAMA/llama-3.1-8b") || !p.accepted("google/gemma-3-1b") || !p.accepted("datasets/some-org/set") ||
		p.accepted("some-org/set") || p.accepted("meta-llama/Llama-3.2-1B") {
		t.Error("gated")
	}
	for _, c := range []struct {
		file, id, want string
	}{
		{"pytorch_model.bin", "a/b", config.HFClassPickle},
		{"pytorch_model.bin", "legacy/m", ""},
		{"modeling.py", "legacy/m", config.HFClassRemoteCode},
		{"tf_model.h5", "a/b", ""}, // keras is not refused here
		{"model.safetensors", "a/b", ""},
	} {
		if got := p.refused(c.file, c.id); got != c.want {
			t.Errorf("refused(%s, %s) = %q, want %q", c.file, c.id, got, c.want)
		}
	}
	off := newPolicy(&config.Repo{Refuse: []string{}})
	if off.refused("x.bin", "a/b") != "" {
		t.Error("refuse: [] refuses")
	}
}

// The verifier of U5b: a git blob sha1 or a sha256, and the size, with a
// body that runs past the size cut at the first byte over.
func TestHashVerifier(t *testing.T) {
	body := []byte("{\"model_type\":\"bert\"}\n")
	g := sha1.New()
	g.Write([]byte("blob 22\x00"))
	g.Write(body)
	gitsha := hex.EncodeToString(g.Sum(nil))
	s := sha256.Sum256(body)
	sum := hex.EncodeToString(s[:])

	for _, c := range []struct {
		algo, want string
		size       int64
		feed       []byte
		ok         bool
	}{
		{algoGitSHA1, gitsha, 22, body, true},
		{algoSHA256, sum, 22, body, true},
		{algoGitSHA1, gitsha, 22, append([]byte{}, body[:21]...), false},
		{algoSHA256, sum, 22, []byte(strings.Repeat("x", 22)), false},
		{algoGitSHA1, sum[:40], 22, body, false},
	} {
		v, err := newVerifier(c.algo, c.want, c.size)
		if err != nil {
			t.Fatal(err)
		}
		_, werr := v.Write(c.feed)
		if ok := werr == nil && v.Verify() == nil; ok != c.ok {
			t.Errorf("%s %d bytes: ok %v", c.algo, len(c.feed), ok)
		}
		if v.Name() != c.algo {
			t.Errorf("name %s", v.Name())
		}
	}
	v, _ := newVerifier(algoSHA256, sum, 22)
	if _, err := v.Write(body); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Write([]byte("x")); err == nil {
		t.Error("a byte past the size is written")
	}
	for _, c := range []struct {
		algo, want string
		size       int64
	}{{"md5", sum, 1}, {algoSHA256, "zz", 1}, {algoGitSHA1, sum, 1}, {algoSHA256, sum, -1}} {
		if _, err := newVerifier(c.algo, c.want, c.size); err == nil {
			t.Errorf("%+v: a verifier", c)
		}
	}
}

// Errors carry the code and the message where huggingface_hub reads them.
func TestWriteError(t *testing.T) {
	rec := httptest.NewRecorder()
	rec.Header().Set("ETag", `"x"`)
	rec.Header().Set("Content-Length", "99")
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	writeError(rec, r, http.StatusNotFound, codeEntryNotFound, "Entry not found\r\nX-Evil: 1", sha1Hex)
	h := rec.Result().Header
	if rec.Code != 404 || h.Get(headerErrorCode) != codeEntryNotFound || h.Get(headerErrorMessage) != "Entry not found  X-Evil: 1" ||
		h.Get(headerRepoCommit) != sha1Hex || h.Get("ETag") != "" || rec.Body.String() != `{"error":"Entry not found  X-Evil: 1"}` {
		t.Errorf("%d %v %s", rec.Code, h, rec.Body)
	}
	if long := headerText(strings.Repeat("é", 2000)); len(long) > maxMessage || !strings.HasSuffix(long, "é") {
		t.Errorf("cut %d", len(long))
	}
}
