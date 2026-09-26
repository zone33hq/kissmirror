//go:build live

package live

import (
	"net/http"
	"os/exec"
	"strings"
	"testing"
)

// tokenProject is what the closed-repo case installs: a small real project,
// since what is under test is the token on pypi.org's traffic, not the size
// of the graph, which TestLive covers.
const tokenProject = "requests"

// A closed repo against the real pypi.org (auth spec §12.1, the live leg of
// Plan K): the anonymous group closed with the CLI, a service account's
// token in pip's index-url as the pip guide writes it, and a real install
// through it. Without the token the same index is a 401.
func TestLiveWithAToken(t *testing.T) {
	requireDocker(t)
	requireNetwork(t)
	in := start(t)
	bin := binary(t)
	cli := func(args ...string) string {
		t.Helper()
		out, err := exec.Command(bin, append(args, "--admin", "http://"+in.admin)...).Output()
		if err != nil {
			t.Fatalf("kissmirror %s: %v", strings.Join(args, " "), err)
		}
		return strings.TrimSpace(string(out))
	}
	cli("group", "revoke", "anonymous", "*")
	cli("group", "create", "live-readers")
	cli("group", "grant", "live-readers", "pypi", "read")
	cli("sa", "create", "live-ci", "--description", "the live suite")
	cli("sa", "groups", "live-ci", "live-readers")
	t.Setenv("KISSMIRROR_TOKEN", cli("token", "create", "live-ci", "--name", "live suite"))

	resp, err := http.Get("http://" + in.addr + "/pypi/simple/" + tokenProject + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous on the closed pypi repo: %d, want 401", resp.StatusCode)
	}

	// The latest pip, with the token in its environment by name: docker
	// takes the value from this process's.
	c := clients(t)[0]
	c.env = append(c.env, "KISSMIRROR_TOKEN")
	c.script = strings.ReplaceAll(tokenScript, "{{TOKEN_INDEX}}",
		strings.Replace(in.index(), "://", "://token:${KISSMIRROR_TOKEN}@", 1))
	pull(t, c.name, c.ref)
	out := in.run(t, c, tokenProject)
	if !strings.Contains(out, "KM-IMPORT-OK") {
		t.Errorf("pip with the token did not install %s:\n%s", tokenProject, tail(out, 30))
	}
}

// tokenScript is the pip guide's "with a token" index-url, in pip's
// environment variable.
const tokenScript = `set -e
export PIP_INDEX_URL="{{TOKEN_INDEX}}"
export PIP_TRUSTED_HOST={{HOSTNAME}}
python3 -m pip install --no-cache-dir --disable-pip-version-check {{PROJECT}}
python3 -c "import requests; print('KM-IMPORT-OK ' + requests.__version__)"
echo KM-OK
`
