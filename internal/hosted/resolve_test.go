package hosted

import (
	"errors"
	"os"
	"testing"

	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/store"
)

// resolvedUpload is an npm upload whose key, package, version and tags the
// format knows only once the body is read (Plan R lane B ruling 1), as a
// yarn publish sends the tarball before the version.
func (g *rig) resolvedUpload(body string, r Resolved, err error) (Upload, *Staged) {
	u := g.upload("", body)
	u.Package, u.Kind = "", store.KindFile
	var seen Staged
	u.Resolve = func(st Staged) (Resolved, error) {
		b, rerr := os.ReadFile(st.Path)
		if rerr != nil || string(b) != body {
			g.t.Errorf("Resolve saw %q, %v", b, rerr)
		}
		seen = st
		return r, err
	}
	return u, &seen
}

// Resolve names the key once the body is staged and hashed, before the
// package lock (Plan R lane B ruling 1): the upload is then published as
// any other, under its package's lock, with its version's identity, its
// tags and its record.
func TestResolveNamesTheKeyOnceTheBodyIsRead(t *testing.T) {
	g := npmRig(t)
	u, seen := g.resolvedUpload("tarball", Resolved{Key: NPMKey("@corp/lib", "1.0.0-beta.1"), Package: "@corp/lib",
		Name: "@corp/lib", Version: "1.0.0-beta.1", Tags: []string{"beta"}}, nil)
	resolved := make(chan struct{})
	inner := u.Resolve
	u.Resolve = func(st Staged) (Resolved, error) {
		defer close(resolved)
		return inner(st)
	}
	unlock := g.eng.PackageLock("tools", "@corp/lib")
	done := make(chan error, 1)
	go func() { _, err := g.svc.Publish(ctx, u); done <- err }()
	<-resolved
	if !blocked(done) {
		unlock()
		t.Fatal("the publish did not wait for the resolved package's lock")
	}
	unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if seen.SHA256 != sum("tarball") || seen.Size != 7 {
		t.Errorf("Resolve saw %+v", seen)
	}
	m, err := g.st.Stat(ctx, g.id("@corp/lib/-/lib-1.0.0-beta.1.tgz"))
	if err != nil || m.Record.Package != "@corp/lib" || m.Record.Version != "1.0.0-beta.1" || m.Name != "@corp/lib" {
		t.Fatalf("%+v %v", m, err)
	}
	wantTags(t, g.tags("@corp/lib"), map[string]string{"beta": "1.0.0-beta.1", "latest": "1.0.0-beta.1"})
	if calls := g.audit.recorded(); calls[0].action != audit.ActionPublish || calls[0].key != "@corp/lib/-/lib-1.0.0-beta.1.tgz" {
		t.Errorf("audit %+v", calls)
	}
	// The resolved version meets the checks of any other: a version that
	// folds to this one is refused.
	u, _ = g.resolvedUpload("other", Resolved{Key: NPMKey("@corp/lib", "1.0.0-BETA.1"), Package: "@corp/lib", Version: "1.0.0-BETA.1"}, nil)
	var sf *SameFileError
	if _, err := g.svc.Publish(ctx, u); !errors.As(err, &sf) {
		t.Fatalf("a folded version: %v", err)
	}
}

// What Resolve refuses is refused, audited, and a body it finds failed is
// counted failed, unaudited; a key it names that is no key, a package that
// is not its key's and a tag no pointer can carry are refused too. Nothing
// is staged after any of them.
func TestResolveRefusals(t *testing.T) {
	g := npmRig(t)
	good := Resolved{Key: NPMKey("demo", "1.0.0"), Package: "demo", Version: "1.0.0"}
	for name, c := range map[string]struct {
		r       Resolved
		err     error
		want    error
		audited string
	}{
		"body":        {err: ErrBody, want: ErrBody},
		"refused":     {err: errors.New("npm: the version is not a canonical semver version"), want: nil, audited: "npm: the version is not a canonical semver version"},
		"no key":      {r: Resolved{Key: "../x", Package: "../x", Version: "1"}, want: ErrInvalid, audited: "invalid key"},
		"package":     {r: Resolved{Key: good.Key, Package: "other", Version: "1.0.0"}, want: ErrInternal, audited: "package mismatch"},
		"invalid tag": {r: Resolved{Key: good.Key, Package: "demo", Version: "1.0.0", Tags: []string{"a/b"}}, want: ErrInvalid, audited: "invalid tag"},
	} {
		g.audit.reset()
		failed := g.uploads(resultFailed)
		u, _ := g.resolvedUpload("t", c.r, c.err)
		_, err := g.svc.Publish(ctx, u)
		switch {
		case err == nil:
			t.Errorf("%s: published", name)
		case c.want != nil && !errors.Is(err, c.want):
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
		calls := g.audit.recorded()
		switch {
		case c.audited == "":
			if len(calls) != 0 || g.uploads(resultFailed) != failed+1 {
				t.Errorf("%s: audit %+v, failed %d", name, calls, g.uploads(resultFailed)-failed)
			}
		case len(calls) != 1 || calls[0].detail["reason"] != c.audited:
			t.Errorf("%s: audit %+v", name, calls)
		}
		if !g.tmpIsEmpty() {
			t.Errorf("%s: something was left staged", name)
		}
	}
	if rows, _ := g.svc.Rows(ctx, "tools", "demo"); len(rows) != 0 {
		t.Errorf("rows %+v", rows)
	}
}
