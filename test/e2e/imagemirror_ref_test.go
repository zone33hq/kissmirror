//go:build e2e

package e2e

import "testing"

func TestMirrorRef(t *testing.T) {
	const host = "demo.example.org"
	for _, c := range []struct{ host, ref, want string }{
		{"", "python:3.13-slim", ""},
		{host, "python:3.13-slim", host + "/library/python:3.13-slim"},
		{host, "python@sha256:8d9d", host + "/library/python@sha256:8d9d"},
		{host, "library/python:3.13", host + "/library/python:3.13"},
		{host, "curlimages/curl:8.10.1", host + "/curlimages/curl:8.10.1"},
		{host, "docker.io/moby/buildkit:v0.20.0", host + "/moby/buildkit:v0.20.0"},
		{host, "ghcr.io/astral-sh/uv:0.8@sha256:ab", host + "/ghcr/astral-sh/uv:0.8@sha256:ab"},
		{host, "quay.io/podman/stable:v5", host + "/quay/podman/stable:v5"},
		{host, "registry.access.redhat.com/ubi9/ubi:9.6", host + "/redhat/ubi9/ubi:9.6"},
		{host, "cgr.dev/chainguard/wolfi-base:latest", host + "/cgr/chainguard/wolfi-base:latest"},
		{host, "mcr.microsoft.com/dotnet/sdk:9.0", ""},
		{host, "localhost:5000/app:1", ""},
	} {
		if got := mirrorRef(c.host, c.ref); got != c.want {
			t.Errorf("mirrorRef(%q, %q) = %q, want %q", c.host, c.ref, got, c.want)
		}
	}
}

func TestBaseMirrorRefPinsTheDigest(t *testing.T) {
	const host, digest = "demo.example.org", "sha256:8d9d"
	for _, c := range []struct {
		host string
		base Base
		want string
	}{
		{"", Base{Ref: "python:3.13-slim", Digest: digest}, ""},
		{host, Base{Ref: "python:3.13-slim"}, ""},
		{host, Base{Ref: "python:3.13-slim", Digest: digest}, host + "/library/python@" + digest},
		{host, Base{Ref: "curlimages/curl:8.10.1", Digest: digest}, host + "/curlimages/curl@" + digest},
		{host, Base{Ref: "ghcr.io/astral-sh/uv:0.8", Digest: digest}, host + "/ghcr/astral-sh/uv@" + digest},
		{host, Base{Ref: "ghcr.io/astral-sh/uv", Digest: digest}, host + "/ghcr/astral-sh/uv@" + digest},
		{host, Base{Ref: "mcr.microsoft.com/dotnet/sdk:9.0", Digest: digest}, ""},
		{host, Base{Ref: "localhost:5000/app:1", Digest: digest}, ""},
	} {
		if got := baseMirrorRef(c.host, &c.base); got != c.want {
			t.Errorf("baseMirrorRef(%q, %+v) = %q, want %q", c.host, c.base, got, c.want)
		}
	}
}

func TestRunRefFollowsWhatWasPulled(t *testing.T) {
	const ref = "python@sha256:8d9d"
	if got := runRef(ref); got != ref {
		t.Errorf("before any pull through the mirror, runRef(%q) = %q", ref, got)
	}
	mirrored.Store(ref, "demo.example.org/library/"+ref)
	defer mirrored.Delete(ref)
	if got, want := runRef(ref), "demo.example.org/library/"+ref; got != want {
		t.Errorf("after a pull through the mirror, runRef(%q) = %q, want %q", ref, got, want)
	}
}
