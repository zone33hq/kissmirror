package admin

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/index"
	"github.com/zone33hq/kissmirror/internal/store"
)

// hostedEngine is the rig's engine with one more repo, a hosted one, as
// the configuration of an instance with hosted repos resolves it.
type hostedEngine struct {
	Engine
	hosted string
}

func (e hostedEngine) Repo(name string) *config.Repo {
	if name == e.hosted {
		return &config.Repo{Name: name, Format: config.FormatRaw, Type: config.TypeHosted}
	}
	return e.Engine.Repo(name)
}

// putHosted commits a hosted object, with its record, and indexes it, the
// way an upload does.
func (g *rig) putHosted(repo, key, body string) store.ID {
	g.t.Helper()
	id := store.ID{Repo: repo, Upstream: store.HostedUpstream, Key: key}
	tmp, err := g.st.TempFile()
	if err != nil {
		g.t.Fatal(err)
	}
	tmp.WriteString(body)
	sum := sha256.Sum256([]byte(body))
	now := time.Now()
	m := &store.Meta{
		Kind: store.KindRaw, Size: int64(len(body)), SHA256: hex.EncodeToString(sum[:]),
		ContentType: "application/octet-stream", FetchedAt: now, CheckedAt: now,
		Record: &store.Record{PublishedAt: now, PublishedBy: store.Publisher{Actor: "ci"}},
	}
	if err := g.st.Commit(ctx, id, tmp, m); err != nil {
		g.t.Fatal(err)
	}
	if err := g.ix.Upsert(index.RowFromMeta(m, now)); err != nil {
		g.t.Fatal(err)
	}
	return id
}

// A purge or an invalidate of a hosted repo is refused as an invalid request
// (Plan P ruling R9), whoever calls the service; and a purge never deletes a
// hosted object of a repo that is no longer configured as hosted, refusing
// the whole selection before it deletes anything (hosted spec §2).
func TestPurgeAndInvalidateRefuseHosted(t *testing.T) {
	g := newRig(t, func(d *Deps) { d.Engine = hostedEngine{Engine: d.Engine, hosted: "uploads"} })
	seed(g)
	up := g.putHosted("uploads", "dir/f.txt", "an original")
	s := g.service()

	_, err := s.Purge(ctx, PurgeRequest{Repo: "uploads", All: true})
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "repo uploads is hosted: delete with DELETE /uploads/<path> (the delete level), which leaves a tombstone") {
		t.Fatalf("purge of a hosted repo: %v", err)
	}
	_, err = s.Invalidate(ctx, InvalidateRequest{Repo: "uploads"})
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "repo uploads is hosted") {
		t.Fatalf("invalidate of a hosted repo: %v", err)
	}
	if !g.exists(up) || !g.indexed(up) {
		t.Fatal("the hosted object went")
	}

	// tools is a proxy repo now, but holds an original from when it was
	// hosted: the purge deletes neither it nor the proxy objects around it.
	old := g.putHosted("tools", "was-hosted.txt", "an older original")
	for _, walk := range []bool{false, true} {
		_, err = s.Purge(ctx, PurgeRequest{Repo: "tools", All: true, Walk: walk})
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "holds hosted objects") {
			t.Fatalf("purge over a hosted row (walk %v): %v", walk, err)
		}
	}
	if !g.exists(old) || !g.exists(store.ID{Repo: "tools", Upstream: "up", Key: "notes/readme.txt"}) {
		t.Fatal("a refused purge deleted something")
	}
	// A selection without the hosted row is purged as ever.
	res, err := s.Purge(ctx, PurgeRequest{Repo: "tools", Glob: "notes/*"})
	if err != nil || res.Deleted != 1 {
		t.Fatalf("a proxy purge: %+v, %v", res, err)
	}
	if !g.exists(old) {
		t.Fatal("the hosted object went with the proxy purge")
	}
}
