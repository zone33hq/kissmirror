package pypi

import (
	"strings"
	"testing"

	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/metrics"
)

func filterPage(files ...File) *Page { return &Page{Name: "x", Files: files} }

func TestFilterKeepsTheUpstreamsOwnHostAndItsFileHosts(t *testing.T) {
	up := &config.Upstream{Name: "pypi.org", URL: "https://pypi.example/simple/", FileHosts: []string{"files.example"}}
	repo := &config.Repo{Name: "pypi"}
	p := filterPage(
		File{Filename: "own.whl", URL: "https://pypi.example/p/own.whl"},
		File{Filename: "listed.whl", URL: "https://files.example/p/listed.whl"},
		File{Filename: "case.whl", URL: "https://FILES.EXAMPLE/p/case.whl"},
		File{Filename: "foreign.whl", URL: "https://evil.example/p/foreign.whl"},
		File{Filename: "also-foreign.whl", URL: "https://evil.example/p/also.whl"},
		File{Filename: "other.whl", URL: "https://other.example/p/other.whl"},
		File{Filename: "ftp.whl", URL: "ftp://pypi.example/p/ftp.whl"},
	)
	events := metrics.NewEvents()
	Filter(p, up, repo, events)
	if got := names(p); strings.Join(got, ",") != "own.whl,listed.whl,case.whl" {
		t.Fatalf("kept %v", got)
	}
	// One event per host, whatever the number of files it hosted.
	var warned []string
	for _, ev := range events.Recent() {
		if ev.Upstream != "pypi.org" {
			t.Errorf("event of another upstream: %+v", ev)
		}
		warned = append(warned, ev.Message)
	}
	if len(warned) != 2 {
		t.Fatalf("events: %v", warned)
	}
	joined := strings.Join(warned, "\n")
	if !strings.Contains(joined, "evil.example") || !strings.Contains(joined, "other.example") {
		t.Errorf("events do not name the hosts: %v", warned)
	}
}

func TestFilterDropsUnusableNamesAndDeniedFiles(t *testing.T) {
	up := &config.Upstream{Name: "u", URL: "https://p.example/simple/"}
	repo := &config.Repo{Name: "pypi", Deny: []string{"evil-*"}}
	p := filterPage(
		File{Filename: "good-1.whl", URL: "https://p.example/good-1.whl"},
		File{Filename: "evil-1.whl", URL: "https://p.example/evil-1.whl"},
		File{Filename: "..", URL: "https://p.example/dots"},
		File{Filename: "", URL: "https://p.example/empty"},
		File{Filename: "a/b.whl", URL: "https://p.example/a/b.whl"},
		File{Filename: strings.Repeat("n", 300) + ".whl", URL: "https://p.example/long"},
		File{Filename: "bad\x01.whl", URL: "https://p.example/ctrl"},
	)
	Filter(p, up, repo, nil)
	if got := names(p); len(got) != 1 || got[0] != "good-1.whl" {
		t.Fatalf("kept %v", got)
	}
}

func TestFilterDropsEverythingWhenTheUpstreamURLIsUnusable(t *testing.T) {
	up := &config.Upstream{Name: "u", URL: "://not a url"}
	p := filterPage(File{Filename: "x.whl", URL: "https://p.example/x.whl"})
	Filter(p, up, &config.Repo{Name: "pypi"}, nil)
	if len(p.Files) != 0 {
		t.Fatalf("kept %v with no upstream host to compare against", names(p))
	}
}

func TestOnceEventsSaysItOnce(t *testing.T) {
	events := metrics.NewEvents()
	once := newOnceEvents(events)
	for range 5 {
		once.Add(metrics.Event{Level: "warn", Repo: "pypi", Upstream: "u", Message: "same"})
	}
	once.Add(metrics.Event{Level: "warn", Repo: "pypi", Upstream: "u", Message: "other"})
	if got := len(events.Recent()); got != 2 {
		t.Fatalf("%d events, want 2", got)
	}
}

func TestOnceEventsToleratesNoSink(t *testing.T) {
	newOnceEvents(nil).Add(metrics.Event{Message: "x"}) // must not panic
}

func names(p *Page) []string {
	var out []string
	for _, f := range p.Files {
		out = append(out, f.Filename)
	}
	return out
}

// A link with userinfo passes the host check but is not a URL KissMirror may
// fetch: Go's client turns userinfo into an Authorization header on a request
// that carries none, so an upstream page could make this instance send a
// credential. The configuration refuses credentials in an upstream's url for
// the same reason.
func TestFilterDropsAFileURLWithUserinfo(t *testing.T) {
	up := &config.Upstream{Name: "u", URL: "https://p.example/simple/", FileHosts: []string{"files.example"}}
	repo := &config.Repo{Name: "pypi"}
	p := &Page{Files: []File{
		{Filename: "a-1.whl", URL: "https://user:pw@p.example/packages/a-1.whl"},
		{Filename: "b-1.whl", URL: "https://user@files.example/packages/b-1.whl"},
		{Filename: "c-1.whl", URL: "https://p.example/packages/c-1.whl"},
	}}
	Filter(p, up, repo, nil)
	if len(p.Files) != 1 || p.Files[0].Filename != "c-1.whl" {
		t.Fatalf("kept %+v, want only c-1.whl", p.Files)
	}
}
