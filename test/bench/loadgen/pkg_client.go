package main

import (
	"bytes"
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
	"time"
)

// The client of the package formats: one keep-alive HTTP client per bench
// client, and the requests of an install, read and checked. A format's
// install and prepare are written with it; the phases give each of their
// clients one.

// pkgConns is the number of connections a package client keeps (bench
// packages spec §4: "up to three"), as npm, pip and apt open a few.
const pkgConns = 3

// metadataLimit bounds how much of a metadata document is read: the
// mirror's own limit on an npm document is 64 MiB, and a body longer than
// the tree says is a failure anyway.
const metadataLimit = 128 << 20

// pkgClientOptions say where and how a package client asks.
type pkgClientOptions struct {
	// Mirror is the mirror's base URL, the scheme and host; Prefix is the
	// bench repo's path under it, without slashes.
	Mirror string
	Prefix string
	// Timeout is the deadline of one request.
	Timeout time.Duration
	// VerifyFiles hashes every file and compares its digest: seed and cold
	// do, and the warm run does not, where hashing every byte on the client
	// would make it the bottleneck of a throughput figure. Metadata is
	// always checked (bench packages spec §4).
	VerifyFiles bool
	Insecure    bool
	// FilesOnly is cold --lockfile: an install asks for its files only.
	FilesOnly bool
	// MetadataOnly is run --metadata-only: an install's files are not asked
	// for (file answers a Skipped fetch), so that a client loops on the
	// metadata an install reads, which is what a render cache serves and
	// what whole installs cannot show once the files fill the link.
	MetadataOnly bool
}

// pkgFetch is one request of an install, as the phases account for it. N is
// the number of body bytes read, which a failed request reports too.
type pkgFetch struct {
	Class   string
	Path    string // relative to the repo's prefix
	Elapsed time.Duration
	N       int64
	Cache   string
	Status  int
	Err     error
	// Skipped is a file a metadata-only client did not ask for: no request
	// was made, and the phases leave it out of every figure.
	Skipped bool
}

// fetchesErr is the failure of an install: the first fetch that failed.
func fetchesErr(fs []pkgFetch) error {
	for _, f := range fs {
		if f.Err != nil {
			return f.Err
		}
	}
	return nil
}

// pkgClient is one bench client of a package format.
type pkgClient struct {
	o      pkgClientOptions
	client *http.Client
	base   string       // Mirror/Prefix: every URL of the repo starts with it
	doc    bytes.Buffer // the last metadata document read, reused
	buf    []byte
	hash   hash.Hash
}

func newPkgClient(o pkgClientOptions) *pkgClient {
	base := strings.TrimSuffix(o.Mirror, "/")
	if p := strings.Trim(o.Prefix, "/"); p != "" {
		base += "/" + p
	}
	return &pkgClient{o: o, client: newClient(o.Insecure, pkgConns), base: base, buf: make([]byte, 1<<20), hash: sha256.New()}
}

func (c *pkgClient) close() { c.client.CloseIdleConnections() }

// filesOnly reports whether the installs ask for their files only.
func (c *pkgClient) filesOnly() bool { return c.o.FilesOnly }

// repoBase is the URL the repo's paths are under, without a trailing slash:
// what a mirror that rewrites its documents' URLs writes in front of them.
func (c *pkgClient) repoBase() string { return c.base }

// url is the absolute URL of a path of the repo.
func (c *pkgClient) url(path string) string { return c.base + "/" + strings.TrimPrefix(path, "/") }

// pathOf is the repo path of an absolute URL a document gave, and false
// when the URL is not under the repo: a document that sends its client
// elsewhere, which for a mirror is a rewrite that did not happen.
func (c *pkgClient) pathOf(u string) (string, bool) {
	rest, ok := strings.CutPrefix(u, c.base+"/")
	if !ok || rest == "" {
		return "", false
	}
	if p, err := url.PathUnescape(rest); err == nil {
		rest = p
	}
	return rest, true
}

// checkPkgMirror refuses a --mirror with a path: the package formats take
// the mirror's base URL and choose the repo with --prefix, as oci does.
func checkPkgMirror(mirror string) error {
	u, err := url.Parse(mirror)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return fmt.Errorf("loadgen: --mirror %q is not a URL such as http://host:8080", mirror)
	}
	if u.Path != "" && u.Path != "/" {
		return fmt.Errorf("loadgen: --mirror %q has a path: for the package formats it is the mirror's base URL, such as %s://%s, "+
			"and the repo is chosen by --prefix (the format's name by default)", mirror, u.Scheme, u.Host)
	}
	return nil
}

// errNotHere marks a first request answered 404 or 502, with both of its
// readings, as oci's errRouting does: the package is not there to be had, or
// the request never reached the bench repo.
var errNotHere = errors.New("the request did not reach the bench repo: " +
	"--mirror is the mirror's base URL (not …/npm/) and --prefix the repo's path, the format's name by default")

// do sends one GET and returns the answer, or the fetch that says why there
// is none. The caller reads and closes the body.
func (c *pkgClient) do(ctx context.Context, class, target, path string, header http.Header) (*http.Response, pkgFetch) {
	f := pkgFetch{Class: class, Path: path}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		f.Err = fmt.Errorf("loadgen: %w", err)
		return nil, f
	}
	for k, v := range header {
		req.Header[k] = v
	}
	authorize(req)
	resp, err := c.client.Do(req)
	if err != nil {
		f.Err = fmt.Errorf("loadgen: get %s: %w", target, err)
		return nil, f
	}
	f.Cache = resp.Header.Get(cacheHeader)
	f.Status = resp.StatusCode
	return resp, f
}

// metadata fetches a metadata document at a path of the repo, or at an
// absolute URL a document gave, and returns it read whole. The body is the
// client's own buffer, valid until its next metadata request. It checks the
// status only: whether the body is the tree's document is the format's
// question (verifyBody, or its own check when the mirror rewrites it).
func (c *pkgClient) metadata(ctx context.Context, target, path string, header http.Header) (f pkgFetch, body []byte) {
	start := time.Now()
	defer func() { f.Elapsed = time.Since(start) }()
	ctx, cancel := context.WithTimeout(ctx, c.o.Timeout)
	defer cancel()
	if !strings.Contains(target, "://") {
		target = c.url(target)
	}
	var resp *http.Response
	resp, f = c.do(ctx, classMetadata, target, path, header)
	if resp == nil {
		return f, nil
	}
	defer resp.Body.Close()
	c.doc.Reset()
	n, err := c.doc.ReadFrom(io.LimitReader(resp.Body, metadataLimit))
	f.N = n
	switch {
	case err != nil:
		f.Err = fmt.Errorf("loadgen: read %s: %w", target, err)
	case resp.StatusCode != http.StatusOK:
		f.Err = fmt.Errorf("loadgen: get %s: status %d", target, resp.StatusCode)
		if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusBadGateway {
			f.Err = fmt.Errorf("%w: the package is not there to be had, or %w", f.Err, errNotHere)
		}
	}
	return f, c.doc.Bytes()
}

// verifyBody checks a document served as the tree holds it: its length and
// its sha256.
func verifyBody(f *pkgFetch, body []byte, want pkgObject) {
	if f.Err != nil {
		return
	}
	if int64(len(body)) != want.Size {
		f.Err = fmt.Errorf("loadgen: get %s: %d bytes, want %d", f.Path, len(body), want.Size)
		return
	}
	if sum := sha256.Sum256(body); "sha256:"+hex.EncodeToString(sum[:]) != want.Digest {
		f.Err = fmt.Errorf("loadgen: get %s: the body's digest is not %s", f.Path, want.Digest)
	}
}

// file fetches a file at an absolute URL (or a path of the repo) and checks
// it against want: its length always, its sha256 when VerifyFiles. The body
// is read to the end into the client's buffer and dropped.
func (c *pkgClient) file(ctx context.Context, target string, want pkgObject) (f pkgFetch) {
	if c.o.MetadataOnly {
		return pkgFetch{Class: classFile, Path: want.Path, Skipped: true}
	}
	start := time.Now()
	defer func() { f.Elapsed = time.Since(start) }()
	ctx, cancel := context.WithTimeout(ctx, c.o.Timeout)
	defer cancel()
	if !strings.Contains(target, "://") {
		target = c.url(target)
	}
	var resp *http.Response
	resp, f = c.do(ctx, classFile, target, want.Path, nil)
	if resp == nil {
		return f
	}
	defer resp.Body.Close()
	var dst sink
	var w io.Writer = &dst
	if c.o.VerifyFiles {
		c.hash.Reset()
		w = io.MultiWriter(&dst, c.hash)
	}
	n, err := io.CopyBuffer(w, resp.Body, c.buf)
	f.N = n
	switch {
	case err != nil:
		f.Err = fmt.Errorf("loadgen: read %s: %w", target, err)
	case resp.StatusCode != http.StatusOK:
		f.Err = fmt.Errorf("loadgen: get %s: status %d", target, resp.StatusCode)
	case n != want.Size:
		f.Err = fmt.Errorf("loadgen: get %s: %d bytes, want %d", target, n, want.Size)
	case c.o.VerifyFiles && "sha256:"+hex.EncodeToString(c.hash.Sum(nil)) != want.Digest:
		f.Err = fmt.Errorf("loadgen: get %s: the body's digest is not %s", target, want.Digest)
	}
	return f
}
