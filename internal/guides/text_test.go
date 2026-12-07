package guides

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zone33hq/kissmirror/internal/config"
)

func TestText(t *testing.T) {
	g := Guide{
		Format: "raw", Env: "curl", Title: "curl",
		Purpose:  "Download files through KissMirror.",
		Snippets: []Snippet{{ID: "curl", Title: "Download a file", Lang: "bash", Body: "curl -fLO http://m/tools/a.tgz"}},
		Check:    "curl -sI http://m/tools/a.tgz",
		Pitfalls: []string{"first", "second"},
	}
	out := Text(g)
	for _, want := range []string{
		"curl\n====\n",
		"Download files through KissMirror.",
		"Download a file  [curl]\n",
		"\ncurl -fLO http://m/tools/a.tgz\n", // flush left: it can be pasted
		"Check that traffic goes through KissMirror",
		"  - first\n  - second\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the text does not contain %q:\n%s", want, out)
		}
	}
	if strings.HasSuffix(out, "\n\n\n") {
		t.Errorf("the text ends with too many blank lines: %q", out[len(out)-6:])
	}
}

// A guide with nothing but a title must still render: a format may ship one
// before its prose is written.
func TestTextOfAnEmptyGuide(t *testing.T) {
	out := Text(Guide{Format: "raw", Env: "curl"})
	if out != "raw/curl\n========\n\n" {
		t.Fatalf("%q", out)
	}
}

func TestDataForHost(t *testing.T) {
	repo := &config.Repo{Name: "tools", Format: config.FormatRaw, Upstreams: []*config.Upstream{{Name: "up"}}}
	d := DataForHost("http://localhost:8080/", repo, "docker")
	if d.Host != "http://localhost:8080" || !d.Insecure || d.Pinned || d.DefaultRepo != "docker" {
		t.Errorf("%+v", d)
	}
	repo.Upstreams[0].Names = []string{"a/*"}
	if d := DataForHost("https://mirror.corp", repo, ""); d.Insecure || !d.Pinned || d.DefaultRepo != "" {
		t.Errorf("%+v", d)
	}
}

// DataForConfig is what the instance publishes: the configuration's default
// oci repo, and its repos to look the others up in (the apt guides name a
// companion repo only when it is listed).
func TestDataForConfig(t *testing.T) {
	repo := &config.Repo{Name: "tools", Format: config.FormatRaw, Upstreams: []*config.Upstream{{Name: "up"}}}
	cfg := &config.Config{Repos: []*config.Repo{repo}}
	cfg.OCI.DefaultRepo = "docker"
	d := DataForConfig("http://localhost:8080/", repo, cfg)
	if d.Host != "http://localhost:8080" || !d.Insecure || d.DefaultRepo != "docker" || d.Lookup == nil {
		t.Fatalf("%+v", d)
	}
	if d.Lookup("tools") != repo || d.Lookup("debian-security") != nil {
		t.Errorf("Lookup does not look in the configuration")
	}
	if DataForHost("http://localhost:8080", repo, "").Lookup != nil {
		t.Errorf("DataForHost has a configuration to look in")
	}
}

// HostFrom is what the guides put in every snippet, so a trusted reverse
// proxy in front of the instance must be able to change it — the scheme on
// its own as well as the host, which is the common TLS-terminating setup —
// and nobody else may.
func TestHostFrom(t *testing.T) {
	// Every case below connects from httptest's 192.0.2.1, which this
	// predicate is the operator naming as the proxy in front.
	trusted := Trusted(func(remote string) bool { return strings.HasPrefix(remote, "192.0.2.1:") })
	for _, tc := range []struct {
		name      string
		tls       bool
		host      string
		hdr       map[string]string
		untrusted bool
		want      string
	}{
		{name: "plain", host: "mirror.corp:8080", want: "http://mirror.corp:8080"},
		{name: "tls", tls: true, host: "mirror.corp", want: "https://mirror.corp"},
		{
			name: "proto alone", host: "mirror.corp:8080",
			hdr:  map[string]string{"X-Forwarded-Proto": "https"},
			want: "https://mirror.corp:8080",
		},
		{
			name: "host alone", host: "10.0.0.7:8080",
			hdr:  map[string]string{"X-Forwarded-Host": "mirror.corp"},
			want: "http://mirror.corp",
		},
		{
			name: "both, first value of each", host: "10.0.0.7:8080",
			hdr:  map[string]string{"X-Forwarded-Proto": "https, http", "X-Forwarded-Host": "mirror.corp, inner"},
			want: "https://mirror.corp",
		},
		{
			name: "a proto nobody speaks is ignored", host: "mirror.corp",
			hdr:  map[string]string{"X-Forwarded-Proto": "gopher"},
			want: "http://mirror.corp",
		},
		{
			name: "an untrusted peer decides nothing", host: "mirror.corp:8080",
			hdr:       map[string]string{"X-Forwarded-Proto": "https", "X-Forwarded-Host": "evil.example"},
			untrusted: true,
			want:      "http://mirror.corp:8080",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/_guides/", nil)
			r.Host = tc.host
			if tc.tls {
				r.TLS = &tls.ConnectionState{}
			}
			for k, v := range tc.hdr {
				r.Header.Set(k, v)
			}
			who := trusted
			if tc.untrusted {
				who = nil // no trusted_proxies at all: the default
			}
			if got := HostFrom(r, who); got != tc.want {
				t.Errorf("HostFrom = %q, want %q", got, tc.want)
			}
		})
	}
}

// TunnelURL (tunnel spec §10): the scheme of the listener, the host the client
// already uses, the port of tunnel.listen; "" with no tunnel listener.
func TestTunnelURL(t *testing.T) {
	for _, tc := range []struct {
		listen string
		tls    bool
		host   string
		want   string
	}{
		{":3128", true, "https://km.example:8443", "https://km.example:3128"},
		{":3128", false, "http://km.example/", "http://km.example:3128"},
		{"0.0.0.0:3128", false, "http://10.0.0.5:8080", "http://10.0.0.5:3128"},
		{":3128", false, "http://[::1]:8080", "http://[::1]:3128"},
		{"", true, "https://km.example", ""},
	} {
		cfg := &config.Config{Tunnel: config.Tunnel{Listen: tc.listen}}
		if tc.tls {
			cfg.TLS = config.TLS{Cert: "c", Key: "k"}
		}
		repo := &config.Repo{Name: "r", Format: config.FormatTunnel}
		if got := DataForConfig(tc.host, repo, cfg).TunnelURL; got != tc.want {
			t.Errorf("listen %q tls %v host %q: %q, want %q", tc.listen, tc.tls, tc.host, got, tc.want)
		}
	}
	if DataForHost("https://m", &config.Repo{Name: "r"}, "").TunnelURL != "" {
		t.Errorf("DataForHost has no configuration to read a tunnel listener from")
	}
}
