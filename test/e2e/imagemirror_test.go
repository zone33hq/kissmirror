//go:build e2e

package e2e

import (
	"strings"
	"sync"
)

// imageMirrorEnv names the KissMirror host the rows' own images are pulled
// through (CI spec §3.4), such as demo.example.org. Unset, they are pulled
// from their registries. The docker CLI must already be logged in to it.
const imageMirrorEnv = "KISSMIRROR_E2E_IMAGE_MIRROR"

// mirrorRepos maps a registry to the path prefix of the oci repo that proxies
// it on the mirror. Docker Hub takes the bare form, as the oci guides say of
// an instance whose default oci repo is docker: a reference that starts with
// docker/ would name Docker Hub's docker/ namespace instead.
var mirrorRepos = map[string]string{
	"docker.io":                  "",
	"ghcr.io":                    "ghcr/",
	"quay.io":                    "quay/",
	"registry.access.redhat.com": "redhat/",
	"cgr.dev":                    "cgr/",
}

// mirrorRef is ref as named through the mirror at host, or "" when host is
// empty or ref's registry has no repo there (that image is pulled directly).
func mirrorRef(host, ref string) string {
	if host == "" {
		return ""
	}
	registry, rest := "docker.io", ref
	if first, after, ok := strings.Cut(ref, "/"); ok && (strings.ContainsAny(first, ".:") || first == "localhost") {
		registry, rest = first, after
	}
	prefix, ok := mirrorRepos[registry]
	if !ok {
		return ""
	}
	if registry == "docker.io" {
		name, _, _ := strings.Cut(rest, "@")
		name, _, _ = strings.Cut(name, ":")
		if !strings.Contains(name, "/") {
			rest = "library/" + rest
		}
	}
	return host + "/" + prefix + rest
}

// baseMirrorRef is a snippet's base image as named through the mirror at host
// by the digest the matrix records, or "" when there is no digest or no repo
// for its registry: pinned, the mirror cannot substitute a base image any
// more than a row's own (CI spec §3.4).
func baseMirrorRef(host string, b *Base) string {
	if b.Digest == "" {
		return ""
	}
	name, _, _ := strings.Cut(b.Ref, "@")
	if i := strings.LastIndex(name, ":"); i > strings.LastIndex(name, "/") {
		name = name[:i]
	}
	return mirrorRef(host, name+"@"+b.Digest)
}

// mirrored holds, for each reference pull fetched through the mirror, the
// name it was fetched as. A reference the mirror did not serve was pulled
// directly and is not in it: the mirror speeds CI up and must not be what
// fails it (CI spec §3.4).
var mirrored sync.Map

// runRef is the reference a row's container runs from: the mirror's name for
// the image when pull fetched it through the mirror, because a digest
// reference cannot be tagged under another name, so the original name is not
// there locally.
func runRef(ref string) string {
	if m, ok := mirrored.Load(ref); ok {
		return m.(string)
	}
	return ref
}
