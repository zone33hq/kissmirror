package store

import (
	"errors"
	"path"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateRepoAndUpstream(t *testing.T) {
	for _, name := range []string{"pypi", "tools-2", "0day"} {
		if err := ValidateRepo(name); err != nil {
			t.Errorf("ValidateRepo(%q): %v", name, err)
		}
	}
	for _, name := range []string{"", "PyPI", "_status", "-x", "a.b", "a/b", "a b", strings.Repeat("a", 251)} {
		if err := ValidateRepo(name); err == nil {
			t.Errorf("ValidateRepo(%q): want an error", name)
		}
	}
	// "v2" is reserved: Docker clients ask for /v2/ at the host root.
	err := ValidateRepo("v2")
	if err == nil || !strings.Contains(err.Error(), "/v2/") {
		t.Errorf("ValidateRepo(\"v2\") = %v, want an error that says why", err)
	}
	if err := ValidateRepo("v20"); err != nil {
		t.Errorf("only \"v2\" itself is reserved: %v", err)
	}
	for _, name := range []string{"pypi.org", "internal", "files.pythonhosted.org", "up-1"} {
		if err := ValidateUpstream(name); err != nil {
			t.Errorf("ValidateUpstream(%q): %v", name, err)
		}
	}
	for _, name := range []string{"", ".", "..", ".hidden", "Up", "a/b", "a_b"} {
		if err := ValidateUpstream(name); err == nil {
			t.Errorf("ValidateUpstream(%q): want an error", name)
		}
	}
}

func TestValidateKey(t *testing.T) {
	good := []string{
		"simple/requests/page",
		"files/requests/requests-2.32.3-py3-none-any.whl",
		"files/requests/requests-2.32.3-py3-none-any.whl.metadata",
		"dist/v20.1.0/node-v20.1.0.tar.gz",
		".well-known/x", "a", "naïve/ключ",
		strings.Repeat("a", MaxSegment),
	}
	for _, key := range good {
		if err := ValidateKey(key); err != nil {
			t.Errorf("ValidateKey(%q): %v", key, err)
		}
	}
	bad := []string{
		"", "/", "/a", "a/", "a//b", ".", "..", "a/./b", "a/../b", "../etc/passwd",
		"a\\b", "a\x00b", "a\nb", "a\x7fb", "bad\xffutf8",
		// C1 controls, which arrive as two UTF-8 bytes: U+0085 (NEL) and
		// U+009F, invisible in a file name and refused like the C0 ones.
		"a\u0085b", "a\u009fb", "\u0080",
		strings.Repeat("a", MaxSegment+1),
		strings.Repeat("ab/", MaxKey/3+1) + "x",
	}
	for _, key := range bad {
		err := ValidateKey(key)
		if !errors.Is(err, ErrInvalidKey) {
			t.Errorf("ValidateKey(%q) = %v, want ErrInvalidKey", key, err)
		}
	}
}

func TestIDValidate(t *testing.T) {
	ok := ID{Repo: "pypi", Upstream: "pypi.org", Key: "simple/requests/page"}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := ok.String(); got != "pypi/pypi.org/simple/requests/page" {
		t.Errorf("String() = %q", got)
	}
	for _, id := range []ID{
		{Repo: "PyPI", Upstream: "pypi.org", Key: "a"},
		{Repo: "pypi", Upstream: "..", Key: "a"},
		{Repo: "pypi", Upstream: "pypi.org", Key: "../a"},
	} {
		if err := id.Validate(); !errors.Is(err, ErrInvalidKey) {
			t.Errorf("%+v: got %v, want ErrInvalidKey", id, err)
		}
	}
}

// FuzzValidateKey checks that a key that passes validation is already clean
// and stays inside the directory it is joined to.
func FuzzValidateKey(f *testing.F) {
	f.Add("files/requests/requests-2.32.3.tar.gz")
	f.Add("../../etc/passwd")
	f.Add("a//b")
	f.Fuzz(func(t *testing.T, key string) {
		if ValidateKey(key) != nil {
			t.Skip()
		}
		if path.Clean(key) != key {
			t.Fatalf("valid key %q is not clean", key)
		}
		root := filepath.FromSlash("/data/objects/repo/upstream")
		joined := filepath.Join(root, filepath.FromSlash(key))
		if !strings.HasPrefix(joined, root+string(filepath.Separator)) {
			t.Fatalf("valid key %q escapes: %q", key, joined)
		}
	})
}
