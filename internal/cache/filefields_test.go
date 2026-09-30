package cache

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/zone33hq/kissmirror/internal/store"
)

// /answered/<upstream>/<name>?sha256=<hex>&etag=<quoted>&mutable=1 is an
// immutable file of the package "pkg" answered with FileRequest.ETag and
// FileRequest.Mutable as the query gives them: what the hf format asks for
// a blob under a branch URL (survey U5).
func init() {
	testRoutes["/answered/"] = func(g *rig, w http.ResponseWriter, r *http.Request, rest string) {
		upName, name, _ := strings.Cut(rest, "/")
		up := g.upstream(upName)
		q := r.URL.Query()
		g.eng.ServeFile(w, r, FileRequest{
			Repo: g.repo, Upstream: up, Key: "files/pkg/" + name, Kind: store.KindFile, Package: "pkg",
			Resolve: func(context.Context) (string, string, error) {
				return up.URL + "files/" + name, "sha256:" + q.Get("sha256"), nil
			},
			ETag: q.Get("etag"), Mutable: q.Get("mutable") == "1",
		})
	}
}

// gitETag stands for the ETag the Hub gives a regular file, its git blob
// sha1, which is not the sha256 the store names the bytes by.
const gitETag = `"0123456789abcdef0123456789abcdef01234567"`

func answeredPath(body string, extra string) string {
	return "/answered/up/model.json?sha256=" + sum(body) + extra
}

// With neither field set, a file is answered as it always was: no ETag on a
// fill, the sha256 on a hit, a year of caching, and a pass-through relays
// the upstream's ETag and no Cache-Control.
func TestAFileRequestWithoutETagOrMutableIsUnchanged(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	body := strings.Repeat("config ", 100)
	g.ups["up"].serve("/files/model.json", body)
	path := answeredPath(body, "")

	resp, _ := g.mustGet(path, "Range", "bytes=0-5")
	if resp.StatusCode != http.StatusPartialContent || resp.Header.Get("ETag") != `"`+sum(body)[:16]+`"` || resp.Header.Get("Cache-Control") != "" {
		t.Fatalf("relayed: %d %v", resp.StatusCode, resp.Header)
	}
	resp, _ = g.prime(path, rawID("up", "files/pkg/model.json"))
	if resp.Header.Get("ETag") != "" || resp.Header.Get("Cache-Control") != immutableCache {
		t.Fatalf("filled: %v", resp.Header)
	}
	resp, _ = g.mustGet(path)
	if resp.Header.Get("ETag") != `"`+sum(body)+`"` || resp.Header.Get("Cache-Control") != immutableCache {
		t.Fatalf("hit: %v", resp.Header)
	}
}

// ETag replaces the sha256 on a hit, and http.ServeContent evaluates the
// client's conditions against it: If-None-Match gets a 304 and If-Range a
// 206 for the value the client was given, and nothing for the sha256.
func TestETagIsTheValidatorOfAHit(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	body := strings.Repeat("config ", 100)
	g.ups["up"].serve("/files/model.json", body)
	path := answeredPath(body, "&etag="+urlQuery(gitETag))
	resp, got := g.prime(path, rawID("up", "files/pkg/model.json"))
	if got != body || resp.Header.Get("ETag") != gitETag || resp.Header.Get("Cache-Control") != immutableCache {
		t.Fatalf("filled: %v", resp.Header)
	}
	resp, got = g.mustGet(path)
	if got != body || resp.Header.Get("ETag") != gitETag || resp.Header.Get(CacheHeader) != "hit" {
		t.Fatalf("hit: %v", resp.Header)
	}
	if resp, got = g.mustGet(path, "If-None-Match", gitETag); resp.StatusCode != http.StatusNotModified || got != "" {
		t.Errorf("If-None-Match of the ETag: %d", resp.StatusCode)
	}
	if resp, _ = g.mustGet(path, "If-None-Match", `"`+sum(body)+`"`); resp.StatusCode != http.StatusOK {
		t.Errorf("the sha256 is no longer the validator: %d", resp.StatusCode)
	}
	resp, got = g.mustGet(path, "Range", "bytes=0-5", "If-Range", gitETag)
	if resp.StatusCode != http.StatusPartialContent || got != "config" || resp.Header.Get("ETag") != gitETag {
		t.Errorf("If-Range of the ETag: %d %q", resp.StatusCode, got)
	}
	if resp, got = g.mustGet(path, "Range", "bytes=0-5", "If-Range", `"`+sum(body)+`"`); resp.StatusCode != http.StatusOK || got != body {
		t.Errorf("If-Range of another validator is the whole file: %d", resp.StatusCode)
	}
	if n := g.ups["up"].hitsOf("/files/model.json"); n != 1 {
		t.Errorf("the upstream was asked %d times", n)
	}
}

// A pass-through answers with the ETag too, never the upstream's: the Hub's
// CDN names an LFS file by its Xet hash, which the client must not see. The
// conditions on the ETag are the mirror's: none reaches the upstream, and an
// If-Range that names the ETag keeps the Range.
func TestETagOfAPassThrough(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	body := strings.Repeat("weights ", 100)
	up := g.ups["up"]
	up.serve("/files/model.json", body)
	path := answeredPath(body, "&etag="+urlQuery(gitETag))

	resp, got := g.mustGet(path, "Range", "bytes=0-6", "If-Range", gitETag)
	if resp.StatusCode != http.StatusPartialContent || got != "weights" || resp.Header.Get("ETag") != gitETag || resp.Header.Get(CacheHeader) != "passthrough" {
		t.Fatalf("If-Range of the ETag: %d %q %v", resp.StatusCode, got, resp.Header)
	}
	if last := up.lastRequest(); last.Header.Get("If-Range") != "" || last.Header.Get("Range") != "bytes=0-6" {
		t.Errorf("the upstream got If-Range %q and Range %q", last.Header.Get("If-Range"), last.Header.Get("Range"))
	}
	resp, got = g.mustGet(path, "Range", "bytes=0-6", "If-Range", `"stale"`)
	if resp.StatusCode != http.StatusOK || got != body || resp.Header.Get("ETag") != gitETag {
		t.Fatalf("If-Range of another validator: %d, %d bytes", resp.StatusCode, len(got))
	}
	if up.lastRequest().Header.Get("Range") != "" {
		t.Error("a Range whose If-Range does not hold must not reach the upstream")
	}
	resp, _, _ = g.do(http.MethodHead, path, "If-None-Match", gitETag)
	if resp.Header.Get("ETag") != gitETag || up.lastRequest().Header.Get("If-None-Match") != "" {
		t.Errorf("HEAD: %v, upstream If-None-Match %q", resp.Header, up.lastRequest().Header.Get("If-None-Match"))
	}
	// If-Modified-Since must also be stripped so that an upstream 304 on a
	// date never carries the format's ETag: the client would keep a stale
	// file under the new validator (Plan U Task 2 review I1).
	up.handle("/files/dated.json", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, strings.Repeat("cache ", 50))
	})
	body2 := strings.Repeat("cache ", 50)
	path2 := "/answered/up/dated.json?sha256=" + sum(body2) + "&etag=" + urlQuery(gitETag)
	resp, _ = g.mustGet(path2, "Range", "bytes=0-5", "If-Modified-Since", "Wed, 21 Oct 2015 07:28:00 GMT")
	if resp.Header.Get("ETag") != gitETag || up.lastRequest().Header.Get("If-Modified-Since") != "" {
		t.Errorf("If-Modified-Since: %v, upstream If-Modified-Since %q", resp.Header, up.lastRequest().Header.Get("If-Modified-Since"))
	}
	// An answer that is not the file carries no ETag at all.
	up.handle("/files/refused.json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"upstream"`)
		http.Error(w, "no", http.StatusForbidden)
	})
	resp, _ = g.mustGet("/answered/up/refused.json?sha256="+sum("x")+"&etag="+urlQuery(gitETag), "Range", "bytes=0-1")
	if resp.StatusCode != http.StatusForbidden || resp.Header.Get("ETag") != "" {
		t.Errorf("a relayed refusal: %d %v", resp.StatusCode, resp.Header)
	}
}

// Mutable answers no-cache, on a fill, a hit and a pass-through alike: the
// file under a branch URL may be another one after the next revalidation,
// and a cache in front must not keep it for a year (the tagURL rule, OCI
// spec §6.3). Its ETag stays, so that such a cache revalidates it.
func TestMutableIsAnsweredNoCache(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	body := strings.Repeat("config ", 100)
	g.ups["up"].serve("/files/model.json", body)
	path := answeredPath(body, "&mutable=1&etag="+urlQuery(gitETag))
	resp, _ := g.mustGet(path, "Range", "bytes=0-5")
	if resp.StatusCode != http.StatusPartialContent || resp.Header.Get("Cache-Control") != "no-cache" {
		t.Fatalf("relayed: %d %v", resp.StatusCode, resp.Header)
	}
	resp, _ = g.prime(path, rawID("up", "files/pkg/model.json"))
	if resp.Header.Get("Cache-Control") != "no-cache" || resp.Header.Get("ETag") != gitETag {
		t.Fatalf("filled: %v", resp.Header)
	}
	resp, _ = g.mustGet(path)
	if resp.Header.Get("Cache-Control") != "no-cache" || resp.Header.Get("ETag") != gitETag || resp.Header.Get(CacheHeader) != "hit" {
		t.Fatalf("hit: %v", resp.Header)
	}
	// The same object under its own URL is immutable again: the answer
	// depends on the request, not on the copy.
	resp, _ = g.mustGet(answeredPath(body, ""))
	if resp.Header.Get("Cache-Control") != immutableCache {
		t.Errorf("under its own URL: %v", resp.Header)
	}
}

// An ETag that is not a quoted strong entity tag is a bug of the format: it
// is refused before anything is fetched, never sent to a client.
func TestAnUnquotedETagIsRefused(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/files/model.json", "x")
	for _, etag := range []string{"abc", `W/"abc"`, `"a"b"`, `"`, `"a` + "\n" + `"`} {
		resp, _ := g.mustGet(answeredPath("x", "&etag=") + urlQuery(etag))
		if resp.StatusCode != http.StatusInternalServerError {
			t.Errorf("%q: %d", etag, resp.StatusCode)
		}
	}
	if n := g.ups["up"].totalHits(); n != 0 {
		t.Errorf("the upstream was asked %d times", n)
	}
}

func urlQuery(s string) string {
	r := strings.NewReplacer("\"", "%22", "/", "%2F", "\n", "%0A")
	return r.Replace(s)
}
