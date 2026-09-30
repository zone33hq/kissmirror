package server

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/format/oci"
)

// ServeCatalog makes the stub oci format a catalog too: it answers with the
// repos and prefixes the server chose.
func (echoFormat) ServeCatalog(w http.ResponseWriter, r *http.Request, repos []oci.CatalogRepo) {
	var parts []string
	for _, cr := range repos {
		parts = append(parts, cr.Repo.Name+"="+cr.Prefix)
	}
	io.WriteString(w, "catalog "+strings.Join(parts, ",")+" auth="+r.Header.Get("Authorization")+"\n")
}

// withHostedOCI is withOCI with two hosted oci repos, apps and secret.
func withHostedOCI(more func(*config.Config)) func(*rigOptions) {
	return withOCI(func(c *config.Config) {
		c.Repos = append(c.Repos,
			&config.Repo{Name: "apps", Type: config.TypeHosted, Format: config.FormatOCI},
			&config.Repo{Name: "secret", Type: config.TypeHosted, Format: config.FormatOCI})
		if more != nil {
			more(c)
		}
	})
}

// /v2/_catalog lists the hosted oci repos the caller may read (Plan S
// ruling S16), each by the prefix a client reaches it with: its name by
// rule 1, none as the default repo. Anonymous, who reads no hosted repo, is
// challenged; a bad token refused; a token that reads none gets an empty
// list. The format never sees the credentials. Without hosted oci repos the
// catalog is the default repo's, as before.
func TestCatalogOfHostedOCIRepos(t *testing.T) {
	g := newRig(t, withHostedOCI(nil), func(o *rigOptions) { o.Auth = true })
	reader := g.tokenWith("reader", false, map[string]auth.Level{"apps": auth.Read}, false)
	nobody := g.tokenWith("nobody", false, map[string]auth.Level{"ghcr": auth.Read}, false)
	resp, body := g.get("/v2/_catalog", "Authorization", basic(reader))
	if resp.StatusCode != http.StatusOK || body != "catalog apps=apps/ auth=\n" {
		t.Fatalf("reader: %d %q", resp.StatusCode, body)
	}
	resp, body = g.get("/v2/_catalog", "Authorization", basic(nobody))
	if resp.StatusCode != http.StatusOK || body != "catalog  auth=\n" {
		t.Fatalf("a token that reads none: %d %q", resp.StatusCode, body)
	}
	resp, body = g.get("/v2/_catalog")
	if resp.StatusCode != http.StatusUnauthorized || resp.Header.Get("WWW-Authenticate") == "" || !strings.Contains(body, "UNAUTHORIZED") {
		t.Fatalf("anonymous: %d %q", resp.StatusCode, body)
	}
	resp, _ = g.get("/v2/_catalog", "Authorization", basic("km_nottherighttoken"))
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("a bad token: %d", resp.StatusCode)
	}

	g = newRig(t, withHostedOCI(func(c *config.Config) { c.OCI.DefaultRepo = "apps" }))
	if resp, body := g.get("/v2/_catalog"); resp.StatusCode != http.StatusOK || body != "catalog apps=,secret=secret/ auth=\n" {
		t.Fatalf("apps as the default: %d %q", resp.StatusCode, body)
	}
	g = newRig(t, withOCI(nil))
	if resp, body := g.get("/v2/_catalog"); resp.StatusCode != http.StatusOK || body != "repo=docker path=/v2/_catalog\n" {
		t.Fatalf("proxy repos alone: %d %q", resp.StatusCode, body)
	}
}

// An instance of hosted oci repos alone has no default repo (Plan S ruling
// S32): the probe is still answered, to anonymous with the challenge (it
// reads none of them), to a token with 200, so that docker login works;
// rule 1 reaches the repos.
func TestProbeOfHostedOCIReposAlone(t *testing.T) {
	g := newRig(t, func(o *rigOptions) {
		o.Auth = true
		o.Configure = func(c *config.Config) {
			c.Repos = append(c.Repos, &config.Repo{Name: "apps", Type: config.TypeHosted, Format: config.FormatOCI})
		}
	})
	token := g.tokenWith("ci", false, map[string]auth.Level{"apps": auth.Write}, false)
	resp, _ := g.get("/v2/")
	if resp.StatusCode != http.StatusUnauthorized || resp.Header.Get("WWW-Authenticate") != `Basic realm="KissMirror"` {
		t.Fatalf("anonymous: %d %v", resp.StatusCode, resp.Header)
	}
	resp, body := g.get("/v2/", "Authorization", basic(token))
	if resp.StatusCode != http.StatusOK || body != "{}" {
		t.Fatalf("a token: %d %q", resp.StatusCode, body)
	}
	resp, body = g.get("/v2/apps/app/tags/list", "Authorization", basic(token))
	if resp.StatusCode != http.StatusOK || body != "repo=apps path=/v2/app/tags/list\n" {
		t.Fatalf("rule 1: %d %q", resp.StatusCode, body)
	}
	resp, _ = g.get("/v2/app/tags/list", "Authorization", basic(token))
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("a bare name without a default: %d", resp.StatusCode)
	}
}
