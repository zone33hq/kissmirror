package cache

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/store"
	"github.com/zone33hq/kissmirror/internal/upstream"
)

// AcceptManifests is the fixed Accept list of spec §6.3.
const AcceptManifests = "application/vnd.oci.image.index.v1+json, application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.docker.distribution.manifest.v2+json"

// tagType is the Content-Type of a tag object.
const tagType = "application/json"

// maxTagObject bounds the read of a held tag object, which is a digest, a
// media type and a size.
const maxTagObject = 64 << 10

// TagRequest names a tag of an image (OCI spec §6.3).
type TagRequest struct {
	Repo *config.Repo
	Name string
	Tag  string
	URL  func(*config.Upstream) string // <upstream url>v2/<name>/manifests/<tag>
}

// TagInfo is what a tag resolves to: the manifest to serve, and where it
// comes from.
type TagInfo struct {
	Upstream  *config.Upstream
	Hex       string
	MediaType string
	Size      int64
	Result    Result // Hit, Miss, Stale, ... for the tag lookup, for the request log
}

// tagBody is the tag object, a small JSON pointer to a manifest (OCI spec
// §6.3).
type tagBody struct {
	Digest    string `json:"digest"`
	MediaType string `json:"media_type"`
	Size      int64  `json:"size"`
}

// ResolveTag runs the step-1 lookup (candidates, freshness by ttl, revalidation, stale, negative cache,
// breaker) on the tag object tags/<name>/-/<tag>. Revalidation is a HEAD on URL(up) with AcceptManifests
// comparing Docker-Content-Digest: unchanged bumps checked_at; changed refetches. A fill is a GET with
// AcceptManifests: the body is verified against Docker-Content-Digest when sent (else its own digest is
// taken), committed as the manifest object manifests/<name>/-/sha256/<hex> (Kind manifest, Content-Type kept),
// and then the tag object is written with {digest, media_type, size}. Errors map like FileRequest.Resolve.
//
// The lookup is the one of pages (Page, spec §6.3 of step 1), with flights
// that make concurrent lookups of one tag one upstream request; only the
// request of the flight differs, through LookupRequest.fetch (tagFetch).
// The negative cache is keyed by "<name>:<tag>", so that a tag that does not
// exist says nothing about the other tags of the image; pins and the deny
// list match the name alone. The errors are ErrDenied, ErrNotFound,
// ErrUpstream, ErrClosed and the caller's own; a key the store would refuse
// (a name or a tag the format should have refused) wraps
// store.ErrInvalidKey.
func (e *Engine) ResolveTag(ctx context.Context, q TagRequest) (TagInfo, error) {
	if Denied(q.Repo, q.Name) {
		return TagInfo{}, ErrDenied
	}
	key := tagKey(q.Name, q.Tag)
	if err := store.ValidateKey(key); err != nil {
		return TagInfo{}, fmt.Errorf("cache: tag %.80q of %.80q: %w", q.Tag, q.Name, err)
	}
	lq := LookupRequest{
		Repo: q.Repo, Name: q.Name + ":" + q.Tag, Key: key, Kind: store.KindTag,
		Package: q.Name, URL: q.URL, ContentType: tagType,
	}
	lq.fetch = e.tagFetch(q, lq)
	for _, up := range Candidates(q.Repo, q.Name) {
		info, v, err := e.resolveTag(ctx, lq, up)
		if err != nil {
			return TagInfo{}, err
		}
		switch v {
		case served:
			return info, nil
		case stop:
			return TagInfo{}, ErrUpstream
		}
	}
	return TagInfo{}, ErrNotFound
}

// tagKey is the key of a tag object (OCI spec §6.3, review 1, F6):
// tags/<name>/-/<tag>. The "-" segment ends the name, which no name segment
// and no tag can be, so that the tag v1 of org/app and the tags of the image
// org/app/v1 never need one path as a file and as a directory.
func tagKey(name, tag string) string { return "tags/" + name + "/-/" + tag }

// resolveTag is the lookup of one candidate. A tag object that is replaced
// or removed between the lookup and the read of its bytes is looked up
// again; one that cannot be read is invalidated, so that the next look asks
// the upstream and rewrites it.
func (e *Engine) resolveTag(ctx context.Context, lq LookupRequest, up *config.Upstream) (TagInfo, verdict, error) {
	for round := 0; round < 3; round++ {
		page, v, err := e.page(ctx, lq, up, nil, false)
		if err != nil || v != served {
			return TagInfo{}, v, err
		}
		b, err := page.Body()
		if err != nil {
			continue
		}
		t, hex, ok := parseTag(b)
		if !ok {
			id := lq.id(up)
			e.log.Warn("unreadable tag object, asked again", "id", id.String())
			if err := e.Invalidate(ctx, id); err != nil {
				e.log.Warn("tag object not invalidated", "id", id.String(), "err", err)
			}
			continue
		}
		return TagInfo{Upstream: up, Hex: hex, MediaType: t.MediaType, Size: t.Size, Result: page.Result}, served, nil
	}
	return TagInfo{}, stop, nil
}

// parseTag reads a tag object and the hex of the digest it points to.
func parseTag(b []byte) (tagBody, string, bool) {
	var t tagBody
	if err := json.Unmarshal(b, &t); err != nil {
		return tagBody{}, "", false
	}
	hex, ok := strings.CutPrefix(t.Digest, "sha256:")
	if !ok || !isDigestHex(hex) || t.Size < 0 {
		return tagBody{}, "", false
	}
	return t, hex, true
}

// tagFetch is the request of a tag's flight (LookupRequest.fetch). With a
// tag held, it is a HEAD with the fixed Accept list: a Docker-Content-Digest
// equal to the held one is a 304, which bumps checked_at and downloads
// nothing, and costs nothing of Docker Hub's pull budget (OCI spec §6.3); a
// HEAD that is not a 200 is answered as the lookup answers any status. A
// digest that changed, a HEAD that gives none, or no tag held, is a GET
// with the same list, whose manifest fillTag commits.
//
// The fixed list, not the client's Accept, is what makes a tag one object:
// the stored answer is the richest the upstream has, an index when one
// exists, and every client gets the same digest for the same tag.
//
// A registry's refusal of the image is its "not found" (imageStatus), and is
// answered as a 404 from here on: this hook is what makes a lookup a
// registry's, so it is where the registry's way of saying it is translated.
func (e *Engine) tagFetch(q TagRequest, lq LookupRequest) func(context.Context, *config.Upstream, *store.Meta) (*upstream.PageResponse, error) {
	return func(ctx context.Context, up *config.Upstream, held *store.Meta) (*upstream.PageResponse, error) {
		c := e.client(q.Repo.Name, up)
		rawurl := q.URL(up)
		accept := http.Header{"Accept": {AcceptManifests}}
		if digest := e.heldTagDigest(ctx, lq.id(up), held); digest != "" {
			resp, err := c.Fetch(ctx, http.MethodHead, rawurl, accept)
			if err != nil {
				return nil, err
			}
			upstream.Drain(resp.Body)
			resp.Body.Close()
			switch {
			case resp.StatusCode != http.StatusOK:
				return &upstream.PageResponse{Status: imageStatus(resp.StatusCode, resp.Header), Header: resp.Header}, nil
			case resp.Header.Get("Docker-Content-Digest") == digest:
				return &upstream.PageResponse{Status: http.StatusNotModified, Header: resp.Header}, nil
			}
		}
		page, err := c.Page(ctx, rawurl, accept)
		if err != nil {
			return nil, err
		}
		if page.Status = imageStatus(page.Status, page.Header); page.Status != http.StatusOK {
			return page, nil
		}
		return e.fillTag(ctx, q, up, rawurl, page)
	}
}

// imageStatus is the status a lookup acts on for a registry's answer about
// an image (review 1, F2). A registry that knows the client is who it says
// and still refuses the image is saying that it has no such image for it:
// Docker Hub answers 401 for an image that does not exist or is private,
// even to a token it has just issued for that very scope, and registries
// answer 403 for a repository that is not theirs to show. Both are a 404:
// the next candidate is asked and the answer is remembered for
// not_found_ttl, as for any "not found" (OCI spec §7.1).
//
// A 401 counts only with a Bearer challenge, which says that the token
// protocol ran and failed on the scope (the client retried once with a
// token, and this is the registry's second answer). A 401 without one is
// step 1's Basic authentication refusing the configured credentials: a
// misconfiguration that must show as the upstream failure it is, and not
// as every image of the upstream being gone.
func imageStatus(status int, h http.Header) int {
	switch {
	case status == http.StatusForbidden:
		return http.StatusNotFound
	case status == http.StatusUnauthorized && bearerChallenged(h):
		return http.StatusNotFound
	}
	return status
}

// bearerChallenged reports whether an answer carries a Bearer challenge.
func bearerChallenged(h http.Header) bool {
	for _, v := range h.Values("WWW-Authenticate") {
		scheme, _, _ := strings.Cut(strings.TrimSpace(v), " ")
		if strings.EqualFold(scheme, "Bearer") {
			return true
		}
	}
	return false
}

// heldTagDigest returns the digest the held tag object points to, or "" when
// there is none to compare: nothing held, a copy that changed since the
// lookup saw it, or one that cannot be read.
func (e *Engine) heldTagDigest(ctx context.Context, id store.ID, held *store.Meta) string {
	if held == nil {
		return ""
	}
	obj, cur, err := e.store.Open(ctx, id)
	if err != nil {
		return ""
	}
	defer obj.Close()
	if !sameCopy(cur, held) {
		return ""
	}
	b, err := io.ReadAll(io.LimitReader(obj, maxTagObject))
	if err != nil {
		return ""
	}
	t, _, ok := parseTag(b)
	if !ok {
		return ""
	}
	return t.Digest
}

// fillTag verifies the manifest a tag named, commits it as the manifest
// object, and returns the tag object that points to it, which the flight
// then commits: manifest first, tag second, so that a tag object that exists
// named a manifest that was stored (OCI spec §6.3). A manifest already held
// is not written again. Under low disk neither is stored (keepPage), and the
// tag is still answered from memory.
//
// The body is verified against Docker-Content-Digest when the upstream sends
// one, and otherwise named by its own digest. A digest that is not sha256 is
// an upstream error (the brief's amendment to OCI spec §6.1), and so is a
// mismatch, which is counted and announced like a hash mismatch of a fill.
func (e *Engine) fillTag(ctx context.Context, q TagRequest, up *config.Upstream, rawurl string, page *upstream.PageResponse) (*upstream.PageResponse, error) {
	sum := sha256.Sum256(page.Body)
	digest := hex.EncodeToString(sum[:])
	if d := page.Header.Get("Docker-Content-Digest"); d != "" && d != "sha256:"+digest {
		if want, ok := strings.CutPrefix(d, "sha256:"); ok && isDigestHex(want) {
			e.m.hashMismatch.Inc(q.Repo.Name, up.Name)
			e.event("warn", q.Repo.Name, up.Name, "digest mismatch on the manifest of %s:%s, discarded", q.Name, q.Tag)
			return nil, fmt.Errorf("cache: %s sent the manifest of %s:%s with the digest sha256:%s, not %s", up.Name, q.Name, q.Tag, digest, d)
		}
		return nil, fmt.Errorf("cache: %s named the manifest of %s:%s with %.80q, which is not a sha256 digest", up.Name, q.Name, q.Tag, d)
	}
	mediaType := manifestMediaType(page)
	mid := store.ID{Repo: q.Repo.Name, Upstream: up.Name, Key: manifestKey(q.Name, digest)}
	if e.heldMeta(ctx, mid) == nil {
		now := e.now()
		e.keepPage(ctx, mid, page.Body, &store.Meta{
			Repo: mid.Repo, Upstream: mid.Upstream, Key: mid.Key,
			Kind: store.KindManifest, Name: q.Name, URL: rawurl,
			Size: int64(len(page.Body)), SHA256: digest, ContentType: mediaType,
			FetchedAt: now, CheckedAt: now,
		})
	}
	body, err := json.Marshal(tagBody{Digest: "sha256:" + digest, MediaType: mediaType, Size: int64(len(page.Body))})
	if err != nil {
		return nil, fmt.Errorf("cache: %w", err)
	}
	return &upstream.PageResponse{Status: http.StatusOK, Header: http.Header{"Content-Type": {tagType}}, Body: body}, nil
}

// manifestMediaType is the media type of a manifest: the upstream's
// Content-Type, else the mediaType field every current manifest carries,
// else the OCI manifest type.
func manifestMediaType(page *upstream.PageResponse) string {
	if ct := strings.TrimSpace(page.Header.Get("Content-Type")); ct != "" {
		return ct
	}
	var doc struct {
		MediaType string `json:"mediaType"`
	}
	if json.Unmarshal(page.Body, &doc) == nil && doc.MediaType != "" {
		return doc.MediaType
	}
	return ociManifestType
}
