package hosted

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/authz"
	"github.com/zone33hq/kissmirror/internal/store"
)

// chunk is one chunk of the session id of the image app, sent by ci.
func (g *rig) chunk(id string, start int64, body string) OCIChunk {
	return OCIChunk{Repo: g.repo, Image: "app", ID: id, Start: start, Body: strings.NewReader(body), Length: int64(len(body)), Caller: ci}
}

func (g *rig) open(c authz.Caller) string {
	g.t.Helper()
	u, err := g.svc.OpenOCIUpload(ctx, c, g.repo, "app")
	if err != nil {
		g.t.Fatal(err)
	}
	return u.ID
}

func (g *rig) refusals(reason string) int {
	n := 0
	for _, c := range g.audit.recorded() {
		if c.action == audit.ActionPublish && c.result == audit.ResultRefused && c.detail["reason"] == reason {
			n++
		}
	}
	return n
}

// A session (Plan S ruling S4): chunks in order, with or without their
// start, its status, a chunk out of order refused (416, audited) with the
// session as it was, then the final PUT with the last chunk, whose digest
// is checked and whose bytes are published as the layer. The session ends
// with it, and its file with it.
func TestOCIUploadSession(t *testing.T) {
	g := ociRig(t)
	id := g.open(ci)
	if len(id) != 36 || id[14] != '4' {
		t.Fatalf("id %q", id)
	}
	if u, err := g.svc.AppendOCIUpload(ctx, g.chunk(id, 0, "hello ")); err != nil || u.Size != 6 {
		t.Fatalf("first chunk: %+v %v", u, err)
	}
	if u, err := g.svc.AppendOCIUpload(ctx, g.chunk(id, -1, "wor")); err != nil || u.Size != 9 {
		t.Fatalf("streamed chunk: %+v %v", u, err)
	}
	for _, start := range []int64{0, 6, 10} {
		u, err := g.svc.AppendOCIUpload(ctx, g.chunk(id, start, "xx"))
		var re *OCIRangeError
		if !errors.As(err, &re) || re.Size != 9 || u.Size != 9 {
			t.Fatalf("a chunk at %d: %+v %v", start, u, err)
		}
	}
	if n := g.refusals("chunk out of order"); n != 3 {
		t.Fatalf("%d refusals audited", n)
	}
	if u, err := g.svc.OCIUploadStatus(ci, g.repo, "app", id); err != nil || u.Size != 9 {
		t.Fatalf("status %+v %v", u, err)
	}
	digest := "sha256:" + sum("hello world")
	if _, err := g.svc.FinishOCIUpload(ctx, g.chunk(id, 9, "ld"), "sha256:nothex"); !errors.Is(err, ErrOCIDigest) {
		t.Fatalf("a digest that is none: %v", err)
	}
	m, err := g.svc.FinishOCIUpload(ctx, g.chunk(id, 9, "ld"), digest)
	if err != nil || m.Size != 11 || !g.blobThere(digest) {
		t.Fatalf("finish: %+v %v", m, err)
	}
	if _, err := g.svc.OCIUploadStatus(ci, g.repo, "app", id); !errors.Is(err, ErrUploadUnknown) {
		t.Fatalf("a finished session: %v", err)
	}
	if !g.tmpIsEmpty() || g.svc.OCIUploads() != 0 {
		t.Fatal("the session's file stayed")
	}
}

// The final PUT publishes what the session holds as the digest it names:
// other bytes are DIGEST_INVALID, audited, and the session ends with its
// file. An empty session publishes the empty blob.
func TestOCIUploadFinishChecksTheDigest(t *testing.T) {
	g := ociRig(t)
	id := g.open(ci)
	if _, err := g.svc.AppendOCIUpload(ctx, g.chunk(id, -1, "some bytes")); err != nil {
		t.Fatal(err)
	}
	if _, err := g.svc.FinishOCIUpload(ctx, g.chunk(id, -1, ""), "sha256:"+sum("other bytes")); !errors.Is(err, ErrOCIDigest) {
		t.Fatalf("other bytes: %v", err)
	}
	if !g.tmpIsEmpty() || g.svc.OCIUploads() != 0 || g.blobThere("sha256:"+sum("other bytes")) {
		t.Fatal("a refused finish left something")
	}
	id = g.open(ci)
	if _, err := g.svc.FinishOCIUpload(ctx, g.chunk(id, -1, ""), "sha256:"+sum("")); err != nil || !g.blobThere("sha256:"+sum("")) {
		t.Fatalf("the empty blob: %v", err)
	}
}

// A session is its owner's, repo's and image's: anyone else is told it does
// not exist (BLOB_UPLOAD_UNKNOWN), and cannot use, see or cancel it.
func TestOCIUploadSessionsAreOwned(t *testing.T) {
	g := ociRig(t)
	id := g.open(ci)
	other := authz.Caller{Principal: auth.Principal{Name: "mallory", Kind: auth.KindUser}}
	sameName := authz.Caller{Principal: auth.Principal{Name: "ci-bot", Kind: auth.KindUser}}
	for _, c := range []authz.Caller{other, sameName} {
		if _, err := g.svc.OCIUploadStatus(c, g.repo, "app", id); !errors.Is(err, ErrUploadUnknown) {
			t.Fatalf("%v: %v", c.Principal, err)
		}
		ch := g.chunk(id, -1, "x")
		ch.Caller = c
		if _, err := g.svc.AppendOCIUpload(ctx, ch); !errors.Is(err, ErrUploadUnknown) {
			t.Fatalf("%v appended: %v", c.Principal, err)
		}
		if err := g.svc.CancelOCIUpload(c, g.repo, "app", id); !errors.Is(err, ErrUploadUnknown) {
			t.Fatalf("%v cancelled: %v", c.Principal, err)
		}
	}
	if _, err := g.svc.OCIUploadStatus(ci, g.repo, "other", id); !errors.Is(err, ErrUploadUnknown) {
		t.Fatalf("another image: %v", err)
	}
	// Another token of the same principal is the same owner.
	tok2 := ci
	tok2.Principal.TokenID = "tok456"
	if _, err := g.svc.OCIUploadStatus(tok2, g.repo, "app", id); err != nil {
		t.Fatal(err)
	}
	if err := g.svc.CancelOCIUpload(ci, g.repo, "app", id); err != nil || !g.tmpIsEmpty() {
		t.Fatalf("cancel: %v", err)
	}
	if err := g.svc.CancelOCIUpload(ci, g.repo, "app", id); !errors.Is(err, ErrUploadUnknown) {
		t.Fatalf("cancelled twice: %v", err)
	}
}

// At most 64 sessions for one principal and 256 in a repo (Plan S ruling
// S4): the next is refused, audited and counted, and a finished or
// cancelled one frees its slot.
func TestOCIUploadSessionBounds(t *testing.T) {
	g := ociRig(t)
	var mine []string
	for range maxOCIUploadsPrincipal {
		mine = append(mine, g.open(ci))
	}
	if _, err := g.svc.OpenOCIUpload(ctx, ci, g.repo, "app"); !errors.Is(err, ErrTooManyUploads) {
		t.Fatalf("the 65th: %v", err)
	}
	if g.refusals("too many uploads") != 1 || g.uploads(resultRefused) != 1 {
		t.Fatal("the refusal was not audited and counted")
	}
	if err := g.svc.CancelOCIUpload(ci, g.repo, "app", mine[0]); err != nil {
		t.Fatal(err)
	}
	g.open(ci)
	n := maxOCIUploadsPrincipal
	for i := 0; n < maxOCIUploadsRepo; i++ {
		c := authz.Caller{Principal: auth.Principal{Name: fmt.Sprintf("user%d", i/maxOCIUploadsPrincipal), Kind: auth.KindUser}}
		g.open(c)
		n++
	}
	c := authz.Caller{Principal: auth.Principal{Name: "newcomer", Kind: auth.KindUser}}
	if _, err := g.svc.OpenOCIUpload(ctx, c, g.repo, "app"); !errors.Is(err, ErrTooManyUploads) {
		t.Fatalf("the 257th in the repo: %v", err)
	}
}

// A session holds at most max_upload in all (Plan S ruling S4): a chunk
// that would pass it is refused before it is read when it says its length,
// cut while it streams when it does not, and the session ends, audited and
// counted too large.
func TestOCIUploadSessionIsHeldToMaxUpload(t *testing.T) {
	g := ociRig(t)
	g.repo.MaxUpload = 10
	id := g.open(ci)
	if _, err := g.svc.AppendOCIUpload(ctx, g.chunk(id, -1, "123456")); err != nil {
		t.Fatal(err)
	}
	ch := g.chunk(id, -1, "")
	ch.Body, ch.Length = failingReader{t}, 5
	if _, err := g.svc.AppendOCIUpload(ctx, ch); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("declared: %v", err)
	}
	if _, err := g.svc.OCIUploadStatus(ci, g.repo, "app", id); !errors.Is(err, ErrUploadUnknown) || !g.tmpIsEmpty() {
		t.Fatalf("the session stayed: %v", err)
	}
	id = g.open(ci)
	if _, err := g.svc.AppendOCIUpload(ctx, g.chunk(id, -1, "123456")); err != nil {
		t.Fatal(err)
	}
	ch = g.chunk(id, -1, "")
	ch.Body, ch.Length = strings.NewReader(strings.Repeat("x", 1<<20)), -1
	if _, err := g.svc.AppendOCIUpload(ctx, ch); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("streamed: %v", err)
	}
	if !g.tmpIsEmpty() || g.uploads(resultTooLarge) != 2 || g.refusals("too large") != 2 {
		t.Fatal("not ended, counted and audited")
	}
}

// A chunk the disk has no room for is refused 507 (CanStore), audited, and
// the session stays for when there is room; a write that fails for want of
// space ends it.
func TestOCIUploadSessionOnAFullDisk(t *testing.T) {
	g := ociRig(t)
	id := g.open(ci)
	g.st.setUsage(0, 200<<30)
	if _, err := g.svc.AppendOCIUpload(ctx, g.chunk(id, -1, "abc")); !errors.Is(err, ErrNoSpace) {
		t.Fatalf("full: %v", err)
	}
	if _, err := g.svc.OpenOCIUpload(ctx, ci, g.repo, "app"); !errors.Is(err, ErrNoSpace) {
		t.Fatalf("a session on a full disk: %v", err)
	}
	g.st.setUsage(100<<30, 200<<30)
	if u, err := g.svc.AppendOCIUpload(ctx, g.chunk(id, -1, "abc")); err != nil || u.Size != 3 {
		t.Fatalf("room again: %+v %v", u, err)
	}
	defer func(w func(f *os.File) io.Writer) { stageWriter = w }(stageWriter)
	stageWriter = func(*os.File) io.Writer { return enospcWriter{} }
	if _, err := g.svc.AppendOCIUpload(ctx, g.chunk(id, -1, "def")); !errors.Is(err, ErrNoSpace) {
		t.Fatalf("ENOSPC: %v", err)
	}
	if _, err := g.svc.OCIUploadStatus(ci, g.repo, "app", id); !errors.Is(err, ErrUploadUnknown) {
		t.Fatalf("a session whose write failed: %v", err)
	}
	if g.refusals("no space") != 3 {
		t.Fatalf("%d no-space refusals", g.refusals("no space"))
	}
}

// A body that fails is not a refusal: counted failed, not audited, and the
// bytes that arrived stay in the session, which a GET tells the client.
func TestOCIUploadSessionKeepsWhatArrived(t *testing.T) {
	g := ociRig(t)
	id := g.open(ci)
	g.audit.reset()
	ch := g.chunk(id, -1, "")
	ch.Body, ch.Length = io.MultiReader(strings.NewReader("abcd"), errReader{}), 10
	if u, err := g.svc.AppendOCIUpload(ctx, ch); !errors.Is(err, ErrBody) || u.Size != 4 {
		t.Fatalf("%+v %v", u, err)
	}
	if len(g.audit.recorded()) != 0 || g.uploads(resultFailed) != 1 {
		t.Fatalf("audited %+v", g.audit.recorded())
	}
	if _, err := g.svc.FinishOCIUpload(ctx, g.chunk(id, 4, "ef"), "sha256:"+sum("abcdef")); err != nil {
		t.Fatal(err)
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("connection reset by peer") }

// Sessions expire after an hour without a request (hosted spec §8.4), their
// files with them; one in use is not idle. (A session that received no byte
// goes after five minutes: TestAnEmptyOCIUploadSessionExpiresSooner.)
func TestOCIUploadSessionsExpire(t *testing.T) {
	g := ociRig(t)
	started := func() string {
		id := g.open(ci)
		if _, err := g.svc.AppendOCIUpload(ctx, g.chunk(id, -1, "x")); err != nil {
			t.Fatal(err)
		}
		return id
	}
	idle := started()
	busy := started()
	g.clock.advance(30 * time.Minute)
	fresh := started()
	if _, err := g.svc.AppendOCIUpload(ctx, g.chunk(busy, -1, "x")); err != nil {
		t.Fatal(err)
	}
	g.clock.advance(30 * time.Minute)
	if n := g.svc.ExpireOCIUploads(); n != 1 {
		t.Fatalf("%d expired", n)
	}
	if _, err := g.svc.OCIUploadStatus(ci, g.repo, "app", idle); !errors.Is(err, ErrUploadUnknown) {
		t.Fatalf("the idle session: %v", err)
	}
	// A session a request holds is passed over, however long it has been.
	se := g.svc.ociUp.sessions[fresh]
	se.mu.Lock()
	g.clock.advance(2 * time.Hour)
	if n := g.svc.ExpireOCIUploads(); n != 1 {
		t.Fatalf("%d expired, want busy's only", n)
	}
	se.mu.Unlock()
	// Opening a session sweeps the expired ones too.
	g.open(ci)
	if g.svc.OCIUploads() != 1 {
		t.Fatalf("%d open", g.svc.OCIUploads())
	}
}

// The blob collection keeps a layer a client was told is there within the
// grace (Plan S ruling S33): a HEAD or a GET, whose engine stamp may not be
// in the index yet, or is; an identical upload or mount (TouchOCIBlob).
// Unused for a day, it goes.
func TestOCIBlobCollectionKeepsUsedLayers(t *testing.T) {
	g := ociRig(t)
	orphan := g.blob("orphan layer")
	g.clock.advance(OCIBlobGrace + time.Hour)
	g.svc.TouchOCIBlob("tools", hexOf(orphan))
	if rep, err := g.svc.Run(ctx, admin, g.repo, false); err != nil || rep.GCBlobs != 0 || !g.blobThere(orphan) {
		t.Fatalf("a stamp not written yet: %+v %v", rep, err)
	}
	if err := g.ix.ApplyAccess(g.eng.Stamps().Drain()); err != nil {
		t.Fatal(err)
	}
	if rep, err := g.svc.Run(ctx, admin, g.repo, false); err != nil || rep.GCBlobs != 0 || !g.blobThere(orphan) {
		t.Fatalf("a stamp in the index: %+v %v", rep, err)
	}
	// The mark found it unused, and a HEAD came before the sweep.
	g.clock.advance(OCIBlobGrace + time.Hour)
	sw, err := g.svc.ociMark(ctx, g.repo)
	if err != nil || len(sw.candidates) != 1 {
		t.Fatalf("mark %+v %v", sw, err)
	}
	g.svc.TouchOCIBlob("tools", hexOf(orphan))
	if n, _ := g.svc.ociSweepLocked(ctx, g.repo, sw); n != 0 || !g.blobThere(orphan) {
		t.Fatal("swept a layer used since the mark")
	}
	g.clock.advance(OCIBlobGrace + time.Hour)
	if rep, err := g.svc.Run(ctx, admin, g.repo, false); err != nil || rep.GCBlobs != 1 || g.blobThere(orphan) {
		t.Fatalf("unused for a day: %+v %v", rep, err)
	}
	if _, err := g.st.Stat(ctx, store.ID{Repo: "tools", Upstream: store.HostedUpstream, Key: OCIBlobKey(hexOf(orphan))}); !errors.Is(err, store.ErrNotFound) {
		t.Fatal(err)
	}
}

// A session that received no byte expires after five minutes without a
// request (Plan S ruling S97, review 1 m11): writers that open sessions and
// send nothing cannot fill the repo's 256 for an hour.
func TestAnEmptyOCIUploadSessionExpiresSooner(t *testing.T) {
	g := ociRig(t)
	empty := g.open(ci)
	started := g.open(ci)
	if _, err := g.svc.AppendOCIUpload(ctx, g.chunk(started, -1, "x")); err != nil {
		t.Fatal(err)
	}
	g.clock.advance(OCIUploadEmptyIdle - time.Second)
	if n := g.svc.ExpireOCIUploads(); n != 0 {
		t.Fatalf("%d expired within five minutes", n)
	}
	g.clock.advance(time.Second)
	if n := g.svc.ExpireOCIUploads(); n != 1 {
		t.Fatalf("%d expired, want the empty one", n)
	}
	if _, err := g.svc.OCIUploadStatus(ci, g.repo, "app", empty); !errors.Is(err, ErrUploadUnknown) {
		t.Fatalf("the empty session: %v", err)
	}
	if u, err := g.svc.OCIUploadStatus(ci, g.repo, "app", started); err != nil || u.Size != 1 {
		t.Fatalf("the started session: %+v %v", u, err)
	}
}
