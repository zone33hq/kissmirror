package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// One pull, as a container runtime does it (bench OCI spec §5.4): the tag
// with the Accept list dockerd sends, the platform's manifest when the tag
// names an index, then the config and the layers, three at a time. All three
// phases pull this way — seed to fill, cold to storm, run to measure — so
// that what is measured is what a runner's `docker pull` asks of the mirror,
// minus the unpacking, which would dominate the figure and is not the
// mirror's.

// The classes of the oci format's requests, which are the rows of its
// report: every request for a tag, an index or a manifest is a manifest; every
// config and layer is a blob.
const (
	classManifest = "manifest"
	classBlob     = "blob"
)

// ociAccept is what dockerd accepts for a manifest: the OCI index and
// manifest, the Docker manifest list and the Docker manifest v2. dockerd
// sends them as four header lines; they are one comma-separated line here,
// which HTTP defines as the same header and which a server reading only the
// first line of a repeated header cannot misread.
var ociAccept = strings.Join([]string{
	mediaOCIIndex,
	mediaOCIManifest,
	"application/vnd.docker.distribution.manifest.list.v2+json",
	"application/vnd.docker.distribution.manifest.v2+json",
}, ", ")

// maxLayerDownloads is dockerd's default max-concurrent-downloads, and the
// number of connections a puller keeps, so that the three parallel layer
// downloads never queue behind each other.
const maxLayerDownloads = 3

// manifestLimit bounds how much of a manifest is read: a registry's own
// limit is 4 MiB, and a body longer than the tree says is a failure anyway.
const manifestLimit = 4 << 20

// pullOptions says where and how a puller pulls.
type pullOptions struct {
	// Mirror is the mirror's base URL, the scheme and host a runtime is
	// given, without /v2.
	Mirror string
	// Prefix is the repo's segment in the path (OCI spec §4.1), empty for
	// the mirror's default OCI repo: /v2/<prefix>/<repository>/...
	Prefix string
	// Timeout is the deadline of one request.
	Timeout time.Duration
	// VerifyBlobs hashes every config and layer and compares the digest.
	// Manifests and indexes are always hashed; blobs are hashed by seed and
	// cold, and not by the warm run, where hashing every byte on the client
	// would make the client the bottleneck of a throughput figure — the
	// mirror verifies digests on fill (OCI spec §6.2).
	VerifyBlobs bool
	Insecure    bool
	// MissHint is the first reading of a tag answered 404 or 502
	// (errRouting); empty is hintSeedFirst, the warm run's.
	MissHint string
}

// fetch is one request of a pull, as the phases account for it. N is the
// number of body bytes read, which a failed request reports too: a transfer
// the run's deadline cut has carried real bytes.
type fetch struct {
	Class   string
	Digest  string
	Elapsed time.Duration
	N       int64
	Cache   string
	Status  int
	Err     error
}

// errRouting marks a pull whose very first request, the tag, was answered
// 404 or 502. That has two readings, and the advice must name both, or a
// routing mistake sends someone to seed gigabytes again: the image is not
// there to be had (MissHint, which depends on the phase), or the request never
// reached the bench repo — the raw habit of a repo URL in --mirror, or a
// wrong --prefix, which is this error's text.
var errRouting = errors.New("the request did not reach the bench repo: " +
	"--mirror is the mirror's base URL (not …/bench/) and --prefix is the repo's segment, empty for the default oci repo")

// The first reading of errRouting, per phase. In run the cache should hold
// the image, so a miss means it was never seeded; in seed and cold the mirror
// is meant to fetch the image, so a miss means it could not.
const (
	hintSeedFirst = "the mirror has no such image (seed the cache first)"
	hintUpstream  = "the mirror could not fetch it from the seed registry (is the bench repo's upstream this registry?)"
)

// checkOCIMirror refuses a --mirror with a path: the distribution API is at
// /v2/ on the mirror's root, and the repo is chosen by --prefix, not by a
// repo URL as for raw.
func checkOCIMirror(mirror string) error {
	u, err := url.Parse(mirror)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return fmt.Errorf("loadgen: --mirror %q is not a URL such as http://host:8080", mirror)
	}
	if u.Path != "" && u.Path != "/" {
		return fmt.Errorf("loadgen: --mirror %q has a path: for images it is the mirror's base URL, such as %s://%s, "+
			"and the repo is chosen by --prefix (empty for the default oci repo)", mirror, u.Scheme, u.Host)
	}
	return nil
}

// puller pulls images for one client: one keep-alive HTTP client of three
// connections, and one read buffer per parallel download, reused from pull
// to pull so that a loop of pulls allocates nothing per byte.
type puller struct {
	o      pullOptions
	client *http.Client
	bufs   [maxLayerDownloads][]byte
	hashes [maxLayerDownloads]hash.Hash
}

func newPuller(o pullOptions) *puller {
	p := &puller{o: o, client: newClient(o.Insecure, maxLayerDownloads)}
	for i := range p.bufs {
		p.bufs[i] = make([]byte, 1<<20)
		p.hashes[i] = sha256.New()
	}
	return p
}

func (p *puller) close() { p.client.CloseIdleConnections() }

// ociURL is the URL of a manifest or blob of repository through the mirror.
func ociURL(mirror, prefix, repository, kind, ref string) string {
	u := strings.TrimSuffix(mirror, "/") + "/v2/"
	if prefix = strings.Trim(prefix, "/"); prefix != "" {
		u += prefix + "/"
	}
	return u + repository + "/" + kind + "/" + ref
}

// pull fetches one platform of an image, checking every body against the
// tree: its length always, its digest for the tag's document and the
// platform's manifest always and for blobs when VerifyBlobs. obs, when not
// nil, is told about every request as it ends, from one goroutine at a time.
// pull returns the first failure; after it, no new layer is started, and the
// downloads already running finish and are reported, so that one bad blob is
// one error and not three.
func (p *puller) pull(ctx context.Context, im *ociImage, platform string, obs func(fetch)) error {
	var plat *ociPlatform
	for i := range im.Platforms {
		if im.Platforms[i].Platform == platform {
			plat = &im.Platforms[i]
		}
	}
	if plat == nil {
		return fmt.Errorf("loadgen: %s:%s has no %s", im.Repository, im.Tag, platform)
	}
	var mu sync.Mutex
	report := func(f fetch) error {
		if obs != nil {
			mu.Lock()
			obs(f)
			mu.Unlock()
		}
		return f.Err
	}

	tag := ociURL(p.o.Mirror, p.o.Prefix, im.Repository, "manifests", im.Tag)
	tagFetch := p.get(ctx, 0, classManifest, tag, im.Digest, im.Size, true)
	if tagFetch.Status == http.StatusNotFound || tagFetch.Status == http.StatusBadGateway {
		hint := p.o.MissHint
		if hint == "" {
			hint = hintSeedFirst
		}
		tagFetch.Err = fmt.Errorf("%w: %s, or %w", tagFetch.Err, hint, errRouting)
	}
	if err := report(tagFetch); err != nil {
		return err
	}
	if im.indexed() {
		u := ociURL(p.o.Mirror, p.o.Prefix, im.Repository, "manifests", plat.Digest)
		if err := report(p.get(ctx, 0, classManifest, u, plat.Digest, plat.Size, true)); err != nil {
			return err
		}
	}
	blobURL := func(b ociBlob) string { return ociURL(p.o.Mirror, p.o.Prefix, im.Repository, "blobs", b.Digest) }
	if err := report(p.get(ctx, 0, classBlob, blobURL(plat.Config), plat.Config.Digest, plat.Config.Size, p.o.VerifyBlobs)); err != nil {
		return err
	}

	var (
		wg     sync.WaitGroup
		first  error
		failed bool
		work   = make(chan ociBlob)
	)
	for slot := range min(maxLayerDownloads, len(plat.Layers)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for l := range work {
				if err := report(p.get(ctx, slot, classBlob, blobURL(l), l.Digest, l.Size, p.o.VerifyBlobs)); err != nil {
					mu.Lock()
					if !failed {
						failed, first = true, err
					}
					mu.Unlock()
				}
			}
		}()
	}
	for _, l := range plat.Layers {
		mu.Lock()
		stop := failed
		mu.Unlock()
		if stop || ctx.Err() != nil {
			break
		}
		work <- l
	}
	close(work)
	wg.Wait()
	if first == nil && ctx.Err() != nil {
		first = ctx.Err()
	}
	return first
}

// get fetches one document or blob into the slot's buffer and checks it.
func (p *puller) get(ctx context.Context, slot int, class, target, digest string, size int64, verify bool) (f fetch) {
	f = fetch{Class: class, Digest: digest}
	start := time.Now()
	defer func() { f.Elapsed = time.Since(start) }()
	ctx, cancel := context.WithTimeout(ctx, p.o.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		f.Err = fmt.Errorf("loadgen: %w", err)
		return f
	}
	if class == classManifest {
		req.Header.Set("Accept", ociAccept)
	}
	authorize(req)
	resp, err := p.client.Do(req)
	if err != nil {
		f.Err = fmt.Errorf("loadgen: get %s: %w", target, err)
		return f
	}
	defer resp.Body.Close()
	f.Cache = resp.Header.Get(cacheHeader)
	f.Status = resp.StatusCode
	var body io.Reader = resp.Body
	if class == classManifest {
		body = io.LimitReader(resp.Body, manifestLimit)
	}
	var dst sink
	var w io.Writer = &dst
	h := p.hashes[slot]
	if verify {
		h.Reset()
		w = io.MultiWriter(&dst, h)
	}
	f.N, err = io.CopyBuffer(w, body, p.bufs[slot])
	switch {
	case err != nil:
		f.Err = fmt.Errorf("loadgen: read %s: %w", target, err)
	case resp.StatusCode != http.StatusOK:
		f.Err = fmt.Errorf("loadgen: get %s: status %d", target, resp.StatusCode)
	case f.N != size:
		f.Err = fmt.Errorf("loadgen: get %s: %d bytes, want %d", target, f.N, size)
	case verify && "sha256:"+hex.EncodeToString(h.Sum(nil)) != digest:
		f.Err = fmt.Errorf("loadgen: get %s: the body's digest is not %s", target, digest)
	}
	return f
}
