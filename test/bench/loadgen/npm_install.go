package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
)

// One npm install (bench packages spec §4.1), as npm does it for a package
// it has no lockfile entry for: the packument with npm's Accept, which the
// mirror answers with the abbreviated document, then the latest version's
// tarball at the URL that document gives. The URL is read from the document
// as it was served, so an install also checks that the mirror rewrote it to
// point at itself; with a lockfile (cold --lockfile), npm ci asks for the
// tarballs only, at the URLs the lockfile recorded.

func init() { registerPkgFormat(npmFormat{}) }

// npmAccept is npm's own Accept for a packument.
var npmAccept = http.Header{"Accept": []string{npmInstallAccept + "; q=1.0, application/json; q=0.8, */*"}}

func (npmFormat) repoYAML(upstream string) string {
	return "format: npm\nupstreams:\n  - name: seed\n    url: \"" + upstream + "\"\n    ttl: 8760h\n"
}

func (npmFormat) metadataRow() string {
	return "the abbreviated packument, rendered from the render cache (and rendered again, from the stored document, beyond it) " +
		"with every dist.tarball pointed at the mirror"
}

// prepare: npm has nothing to do before its installs.
func (npmFormat) prepare(context.Context, *pkgClient, []pkgObject) []pkgFetch { return nil }

func (npmFormat) install(ctx context.Context, c *pkgClient, p *pkgPackage) []pkgFetch {
	doc, tarball := p.Metadata[0], p.Files[0]
	if c.filesOnly() {
		return []pkgFetch{c.file(ctx, c.url(tarball.Path), tarball)}
	}
	// The name as npm sends it: a scope's slash encoded, in lower case.
	f, body := c.metadata(ctx, strings.Replace(p.Name, "/", "%2f", 1), p.Name, npmAccept)
	if f.Err != nil {
		return []pkgFetch{f}
	}
	if err := npmVerify(body, doc, c.repoBase()); err != nil {
		f.Err = fmt.Errorf("loadgen: get %s: %w", p.Name, err)
		return []pkgFetch{f}
	}
	u, ok := npmTarballURL(body, tarball.Path[strings.LastIndex(tarball.Path, "/")+1:])
	if path, under := c.pathOf(u); !ok || !under || path != tarball.Path {
		f.Err = fmt.Errorf("loadgen: get %s: the latest version's dist.tarball is %q, not %s: the mirror did not point it at itself",
			p.Name, u, c.url(tarball.Path))
		return []pkgFetch{f}
	}
	return []pkgFetch{f, c.file(ctx, u, tarball)}
}

// npmVerify checks a packument as the mirror serves it against the tree's
// document: the mirror copies the upstream's bytes and writes its own base
// (the scheme, host and repo prefix the client used) in front of every
// tarball's path, so putting the placeholder back in place of the base must
// give the stored document exactly — its length and its sha256. A version
// the mirror dropped, a field it changed or a tarball it left pointing at
// the upstream fails the digest.
func npmVerify(body []byte, want pkgObject, base string) error {
	h := sha256.New()
	var n int64
	b, ph := []byte(base), []byte(npmPlaceholder)
	for rest := body; ; {
		i := bytes.Index(rest, b)
		if i < 0 {
			h.Write(rest)
			n += int64(len(rest))
			break
		}
		h.Write(rest[:i])
		h.Write(ph)
		n += int64(i + len(ph))
		rest = rest[i+len(b):]
	}
	if n != want.Size {
		return fmt.Errorf("%d bytes with the mirror's base %s put back as the upstream's, want %d", n, base, want.Size)
	}
	if "sha256:"+hex.EncodeToString(h.Sum(nil)) != want.Digest {
		return fmt.Errorf("the document with the mirror's base %s put back as the upstream's is not the tree's %s", base, want.Digest)
	}
	return nil
}

// npmTarballURL reads the dist.tarball whose file is file out of a served
// document: the last "tarball" value that ends in /-/<file>, which in a
// generated document is the latest version's, near the end. It reads the
// bytes rather than decoding the document: a warm run asks for tens of
// megabytes of packuments a second, and the digest has already been
// checked.
func npmTarballURL(body []byte, file string) (string, bool) {
	end := bytes.LastIndex(body, []byte("/-/"+file+`"`))
	if end < 0 {
		return "", false
	}
	end += len("/-/" + file)
	key := []byte(`"tarball":"`)
	start := bytes.LastIndex(body[:end], key)
	if start < 0 {
		return "", false
	}
	u := string(body[start+len(key) : end])
	if strings.ContainsAny(u, `"\`) {
		return "", false
	}
	return u, true
}
