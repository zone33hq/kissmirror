package hosted

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/authz"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/index"
	"github.com/zone33hq/kissmirror/internal/store"
)

// The hosted side of OCI (hosted spec §8.4, Plan S). A layer or a config of
// a hosted oci repo is a blob reference, blobs/sha256/<hex>, in the repo's
// _hosted slot, whose bytes are the shared tree's (Plan S ruling S1): one
// reference per repo, whatever image pushed it, since the repo is the
// permission boundary. A manifest is stored under
// manifests/<image>/-/sha256/<hex>, the proxy's key shape ("-" is no segment
// of an image name, so no other image's keys start there), with its image as
// its record's package and its digest, sha256:<hex>, as its version. A tag
// is a pointer of the kind store.RecordTags, whose scope is the image and
// whose target is the digest (R's pointer API, Plan R ruling R9).
//
// Only sha256 is stored (the store's blob tree is sha256 only): a digest of
// another algorithm is refused as invalid (Plan S ruling S1). Nothing that
// names a digest, an image or a tag is canonicalised: what is not written as
// the grammar writes it (upper-case hex, an upper-case image, "SHA256:") is
// refused, so that no name can be spelt two ways (the Plan Q lesson).
//
// This package parses no manifest: the oci format does (Plan S lane B), and
// hands what it read as an OCIManifest. What a manifest references is kept
// in its record's summary, which its index row carries: the blob collection
// marks from it, retention and deletes read the children and the subject
// from it, and the referrers API answers from it (Plan S rulings S6, S11).
//
// The locks (Plan S ruling S5), in the order every path takes them: the
// image's package lock (a manifest, its tags), then the repo's blob
// collection lock (PackageLock(repo, "_gc"), which no image name can be:
// names start with a letter or a digit), then a layer's package lock
// ("_blobs/sha256/<hex>", which no image name can be either), then the
// object's lock, then the store's blob stripe. A manifest PUT holds the
// image's lock and the collection's from its check that every layer is
// there to its commit, so that the nightly collection, which holds the
// collection lock from its mark to its sweep, never removes a layer between
// the two; a layer's publish takes its own package lock only, so that the
// layers of one image arrive in parallel.

const (
	ociManifests = "manifests/"
	// ociSep separates an image from its digests in a manifest key.
	ociSep       = "/-/"
	ociSHA256    = "sha256:"
	ociBlobs     = "blobs/sha256/"
	ociGCPackage = "_gc"
	// ociBlobPackage prefixes a layer's key to make its package lock's name
	// (Plan S ruling S5): "blobs/sha256/<hex>" is a valid image name, whose
	// lock a manifest PUT takes before the collection lock, which the
	// collection takes before a layer's: the two must never be one lock.
	ociBlobPackage = "_"
	// MaxOCIManifest is the largest manifest a hosted repo takes (Plan S
	// ruling S8): 4 MiB, what the distribution spec says a registry should
	// accept.
	MaxOCIManifest = 4 << 20
	// maxOCIImage is the longest image name (the distribution spec's 255
	// bytes, which Docker Hub also enforces).
	maxOCIImage = 255
	// maxOCITag is the longest tag, the distribution grammar's.
	maxOCITag = 128
	// maxOCIAnnotations bounds a manifest's annotations as its record keeps
	// them (Plan S ruling S11): the referrers API returns a referrer's.
	maxOCIAnnotations = 16 << 10
	// maxOCIMediaType bounds a media type or an artifact type (RFC 6838's
	// 127 bytes per part, and a suffix).
	maxOCIMediaType = 255
	// OCIBlobGrace is how long a layer no manifest references is kept (Plan
	// S ruling S6): a push sends its layers before its manifest, and an
	// interrupted one is resumed within the day.
	OCIBlobGrace = 24 * time.Hour
	// ociPage is how many manifest rows are read at a time: their summaries
	// may be 64 KiB each.
	ociPage = 100
	// ociUntaggedRoom is what a summary keeps free for the untagged_at a tag
	// move writes into it later (Plan S ruling S13).
	ociUntaggedRoom = 64
)

// maxOCIImageTags is the most tags an image holds (Plan S ruling S84): CI
// images keep a tag per commit, more than npm's 1,000 dist-tags, and every
// read of an image's tags (tags/list, a delete's graph, retention) is
// bounded by it. A variable, so that a test can lower it.
var maxOCIImageTags = 10000

// Errors of the OCI operations. The oci format maps them to the
// distribution spec's codes: ErrOCIName NAME_INVALID, ErrOCITag TAG_INVALID,
// ErrOCIDigest DIGEST_INVALID, ErrOCIManifest MANIFEST_INVALID (each 400, and
// each an ErrInvalid), ErrOCIBlobUnknown MANIFEST_BLOB_UNKNOWN (400 on a
// manifest PUT), ErrOCIManifestUnknown MANIFEST_UNKNOWN, ErrImmutableTag and
// ErrReferenced DENIED (409), ErrOCIUnsupported UNSUPPORTED (405), ErrHeld
// DENIED (409).
var (
	ErrOCIName     = fmt.Errorf("%w: invalid image name", ErrInvalid)
	ErrOCITag      = fmt.Errorf("%w: invalid tag", ErrInvalid)
	ErrOCIDigest   = fmt.Errorf("%w: invalid digest", ErrInvalid)
	ErrOCIManifest = fmt.Errorf("%w: invalid manifest", ErrInvalid)
	// ErrOCITooManyTags is a new tag of an image that holds maxOCIImageTags
	// (Plan S ruling S84): 400 DENIED.
	ErrOCITooManyTags = fmt.Errorf("%w: too many tags", ErrInvalid)
	// ErrOCIBlobUnknown is a manifest one of whose config or layers the
	// repo does not hold (a reference of its own, never another repo's
	// bytes: Plan S ruling S8), as an *OCIMissingError.
	ErrOCIBlobUnknown = errors.New("hosted: a blob the manifest references is not in the repo")
	// ErrOCIManifestUnknown is an index one of whose manifests the image
	// does not hold, or a tag set to a manifest it does not hold, as an
	// *OCIMissingError.
	ErrOCIManifestUnknown = errors.New("hosted: a manifest it references is not in the image")
	// ErrImmutableTag is a tag that immutable_tags covers, moved to another
	// digest or removed by a client (Plan S ruling S10), as an
	// *ImmutableTagError.
	ErrImmutableTag = errors.New("hosted: the tag is immutable")
	// ErrReferenced is a manifest delete refused because an index of the
	// image references it (Plan S ruling S14), as a *ReferencedError: a
	// delete must not break a multi-arch image.
	ErrReferenced = errors.New("hosted: an index of the image references the manifest")
	// ErrOCIUnsupported is a delete of a layer: layers go by the blob
	// collection only, once no manifest of the repo references them (Plan
	// S ruling S14).
	ErrOCIUnsupported = errors.New("hosted: a layer is never deleted by itself: it goes once no manifest references it")
)

// OCIMissingError is a manifest refused because what it references is not
// there: a layer or config of the repo (ErrOCIBlobUnknown), or a manifest of
// the image (ErrOCIManifestUnknown).
type OCIMissingError struct {
	Digest   string
	Manifest bool
}

func (e *OCIMissingError) Error() string {
	if e.Manifest {
		return "hosted: the manifest " + e.Digest + " is not in the image"
	}
	return "hosted: the blob " + e.Digest + " is not in the repo"
}

func (e *OCIMissingError) Unwrap() error {
	if e.Manifest {
		return ErrOCIManifestUnknown
	}
	return ErrOCIBlobUnknown
}

// ImmutableTagError is ErrImmutableTag for one tag, in the words the client
// prints ("denied: tag v1 is immutable (immutable_tags)").
type ImmutableTagError struct{ Tag string }

func (e *ImmutableTagError) Error() string {
	return "tag " + e.Tag + " is immutable (immutable_tags)"
}

func (e *ImmutableTagError) Unwrap() error { return ErrImmutableTag }

// ReferencedError is ErrReferenced: Digest is referenced by the index Index.
type ReferencedError struct{ Digest, Index string }

func (e *ReferencedError) Error() string {
	return e.Digest + " is referenced by index " + e.Index + ": delete the index first"
}

func (e *ReferencedError) Unwrap() error { return ErrReferenced }

// OCIManifest is what the oci format read from a manifest's body (Plan S
// ruling S8), the parts this package keeps and checks: its media type (the
// Content-Type it was pushed with, which the body's own, if any, equals),
// its artifactType, its config, layers and child manifests, its subject and
// its annotations. Every digest is sha256:<64 lower-case hex>.
type OCIManifest struct {
	MediaType    string
	ArtifactType string
	// Config is an image manifest's config; its Digest is "" for an index.
	Config    OCIDescriptor
	Layers    []OCIDescriptor
	Manifests []OCIDescriptor
	// Subject is the digest of the manifest this one refers to (OCI 1.1
	// referrers), "" for none; it need not be in the image.
	Subject     string
	Annotations map[string]string
}

// OCIDescriptor is one descriptor of a manifest: its digest, media type and
// size, and for a child of an index its platform, "<os>/<arch>[/<variant>]".
type OCIDescriptor struct {
	Digest    string
	MediaType string
	Size      int64
	Platform  string
}

// ociFormat is the record's format document of a manifest (Plan S ruling
// S11): what it is, what it says of itself, and its children's platforms.
type ociFormat struct {
	MediaType       string            `json:"media_type"`
	ArtifactType    string            `json:"artifact_type,omitempty"`
	Config          string            `json:"config,omitempty"`
	ConfigMediaType string            `json:"config_media_type,omitempty"`
	Subject         string            `json:"subject,omitempty"`
	Annotations     map[string]string `json:"annotations,omitempty"`
	Platforms       map[string]string `json:"platforms,omitempty"`
}

// ociSummary is a manifest's record summary, which its index row carries
// (Plan S ruling S11): its media type, the artifact type the referrers API
// answers (the manifest's artifactType, else its config's media type), its
// subject, the hex digests of its config and layers (Blobs) and of its
// child manifests (Children), its annotations when it has a subject, and
// when it lost its last tag (Plan S ruling S13).
type ociSummary struct {
	MediaType    string            `json:"media_type"`
	ArtifactType string            `json:"artifact_type,omitempty"`
	Subject      string            `json:"subject,omitempty"`
	Blobs        []string          `json:"blobs,omitempty"`
	Children     []string          `json:"children,omitempty"`
	Annotations  map[string]string `json:"annotations,omitempty"`
	UntaggedAt   time.Time         `json:"untagged_at,omitzero"`
}

// parseOCISummary reads a manifest row's summary. An empty one, or one that
// does not decode, is an error: what the manifest references cannot be told.
func parseOCISummary(doc string) (ociSummary, error) {
	var sum ociSummary
	if doc == "" {
		return sum, errors.New("hosted: a manifest without its summary")
	}
	if err := json.Unmarshal([]byte(doc), &sum); err != nil {
		return sum, fmt.Errorf("hosted: a manifest's summary: %w", err)
	}
	return sum, nil
}

// validOCIImage reports whether name is an image name of the distribution
// grammar (Plan S ruling S9): segments of lower-case letters and digits
// joined by ".", "_", "__" or runs of "-", separated by "/", at most 255
// bytes, each segment at most store.MaxSegment (250) bytes, since it is a
// segment of the image's keys, which the store would refuse (Plan S ruling
// S83; oci.CheckPushName says the same). A segment that ends in ".json" is
// refused too: its tags' records (records/<repo>/tags/<image>/<tag>.json)
// would collide with the tag of its parent image that has that name.
func validOCIImage(name string) bool {
	if name == "" || len(name) > maxOCIImage {
		return false
	}
	for _, seg := range strings.Split(name, "/") {
		if len(seg) > store.MaxSegment || !validOCISegment(seg) || strings.HasSuffix(seg, ".json") {
			return false
		}
	}
	return true
}

// validOCISegment is one path component of the grammar:
// [a-z0-9]+(?:(?:[._]|__|[-]+)[a-z0-9]+)*.
func validOCISegment(seg string) bool {
	alnum := func(c byte) bool { return 'a' <= c && c <= 'z' || isDigit(c) }
	for i := 0; ; {
		start := i
		for i < len(seg) && alnum(seg[i]) {
			i++
		}
		if i == start {
			return false
		}
		if i == len(seg) {
			return true
		}
		start = i
		for i < len(seg) && !alnum(seg[i]) {
			i++
		}
		switch sep := seg[start:i]; {
		case sep == ".", sep == "_", sep == "__", strings.Trim(sep, "-") == "":
		default:
			return false
		}
	}
}

// validOCITag reports whether tag is a tag of the distribution grammar:
// [A-Za-z0-9_][A-Za-z0-9._-]{0,127}. Tags are case-sensitive, and no case
// folding is checked (Plan S ruling S26): the store refuses a filesystem
// that folds case, and a record of another spelling is refused where it is
// read (pointerTarget).
func validOCITag(tag string) bool {
	if tag == "" || len(tag) > maxOCITag {
		return false
	}
	for i := 0; i < len(tag); i++ {
		c := tag[i]
		switch {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', isDigit(c), c == '_':
		case (c == '.' || c == '-') && i > 0:
		default:
			return false
		}
	}
	return true
}

// ParseOCIDigest returns the hex of a digest sha256:<64 lower-case hex>, or
// ErrOCIDigest: another algorithm (sha512 is not stored, Plan S ruling S1),
// upper-case hex or anything else.
func ParseOCIDigest(digest string) (string, error) {
	h, ok := strings.CutPrefix(digest, ociSHA256)
	if !ok {
		if alg, _, found := strings.Cut(digest, ":"); found && alg != "" && len(alg) <= 32 {
			return "", fmt.Errorf("%w: %.40q: only sha256 digests are supported", ErrOCIDigest, alg)
		}
		return "", fmt.Errorf("%w: %.80q", ErrOCIDigest, digest)
	}
	if _, ok := store.IsBlobKey(ociBlobs + h); !ok {
		return "", fmt.Errorf("%w: %.80q (sha256: and 64 lower-case hexadecimal digits)", ErrOCIDigest, digest)
	}
	return h, nil
}

// OCIBlobKey is the key of a layer or config of a hosted oci repo.
func OCIBlobKey(hex string) string { return ociBlobs + hex }

// OCIManifestKey is the key of a manifest of an image of a hosted oci repo:
// manifests/<image>/-/sha256/<hex>.
func OCIManifestKey(image, hex string) string {
	return ociManifests + image + ociSep + "sha256/" + hex
}

// ociManifestOfKey splits a manifest key into its image and hex, false for
// any other key.
func ociManifestOfKey(key string) (image, hex string, ok bool) {
	rest, found := strings.CutPrefix(key, ociManifests)
	if !found {
		return "", "", false
	}
	i := strings.Index(rest, ociSep)
	if i < 0 {
		return "", "", false
	}
	image, digest := rest[:i], rest[i+len(ociSep):]
	h, found := strings.CutPrefix(digest, "sha256/")
	if !found || !validOCIImage(image) {
		return "", "", false
	}
	if _, ok := store.IsBlobKey(ociBlobs + h); !ok {
		return "", "", false
	}
	return image, h, true
}

// ociPackage is the package of a key of a hosted oci repo (Plan S ruling
// S5): a manifest's image, a layer's own "_blobs/sha256/<hex>", the key
// itself for anything else.
func ociPackage(key string) string {
	if image, _, ok := ociManifestOfKey(key); ok {
		return image
	}
	if _, ok := store.IsBlobKey(key); ok {
		return ociBlobPackage + key
	}
	return key
}

// OCITagUnit is the retention unit of a tag (Plan S ruling S12),
// "<image>:<tag>", and OCIDigestUnit that of a manifest by its digest,
// "<image>@sha256:<hex>": what holds, deletes and the plan name.
func OCITagUnit(image, tag string) string { return image + ":" + tag }

func OCIDigestUnit(image, hex string) string { return image + "@" + ociSHA256 + hex }

// SplitOCIUnit splits a unit name: an image and either a tag or a hex
// digest. No image name holds ":" or "@", so the first of them ends it.
func SplitOCIUnit(unit string) (image, tag, hex string, ok bool) {
	if i := strings.Index(unit, "@"); i >= 0 {
		image = unit[:i]
		h, err := ParseOCIDigest(unit[i+1:])
		if err != nil || !validOCIImage(image) {
			return "", "", "", false
		}
		return image, "", h, true
	}
	i := strings.IndexByte(unit, ':')
	if i < 0 {
		return "", "", "", false
	}
	image, tag = unit[:i], unit[i+1:]
	if !validOCIImage(image) || !validOCITag(tag) {
		return "", "", "", false
	}
	return image, tag, "", true
}

// ociRepo checks that repo is a configured hosted oci repo.
func (s *Service) ociRepo(repo *config.Repo) error {
	if err := s.hostedRepo(repo); err != nil {
		return err
	}
	if repo.Format != config.FormatOCI {
		return fmt.Errorf("%w: %s is a %s repo, not an oci one", ErrInvalid, repo.Name, repo.Format)
	}
	return nil
}

// immutable reports whether a repo's immutable_tags covers a tag.
func immutable(repo *config.Repo, tag string) bool {
	return repo.ImmutableTags != nil && repo.ImmutableTags.MatchString(tag)
}

// OCIBlobUpload is one layer or config arriving for a hosted oci repo: its
// digest, as the client named it, and its bytes, a body to stream or a
// session's file already received whole (Plan S ruling S4).
type OCIBlobUpload struct {
	Repo   *config.Repo
	Digest string
	Body   io.Reader
	// Length is the Content-Length, -1 when unknown.
	Length int64
	// Staged, when set, is the upload session's file, with the sha256 and
	// size computed as it was written; Body and Length are then unused, and
	// PublishBlob owns the file.
	Staged *StagedFile
	Caller authz.Caller
}

// PublishBlob stores a layer or config of a hosted oci repo (hosted spec
// §8.4): Publish with the key blobs/sha256/<hex>, the bytes' sha256 checked
// against the digest once they are staged (ErrOCIDigest, audited), under the
// layer's own package lock. A digest the repo holds already answers
// ErrIdentical with its sidecar, which the format answers 201 as for a new
// one, and is a use of it, noted under the layer's lock (Plan S ruling
// S87). No tombstone is read or written (Plan S ruling S2).
func (s *Service) PublishBlob(ctx context.Context, u OCIBlobUpload) (*store.Meta, error) {
	if err := s.ociRepo(u.Repo); err != nil {
		if u.Staged != nil {
			store.Discard(u.Staged.File)
		}
		return nil, err
	}
	h, err := ParseOCIDigest(u.Digest)
	if err != nil {
		if u.Staged != nil {
			store.Discard(u.Staged.File)
		}
		s.RefuseUpload(ctx, u.Caller, u.Repo.Name, u.Digest, err.Error())
		return nil, err
	}
	key := OCIBlobKey(h)
	pkg := PackageOf(u.Repo, key)
	up := Upload{
		Repo: u.Repo, Key: key, Package: pkg, Body: u.Body, Length: u.Length, Caller: u.Caller,
		Kind: store.KindBlob, ContentType: "application/octet-stream", Staged: u.Staged,
		// The digest is checked on the staged bytes, before anything
		// stored under the key is looked at: other bytes under a digest are
		// DIGEST_INVALID, never "exists".
		Resolve: func(st Staged) (Resolved, error) {
			if st.SHA256 != h {
				return Resolved{}, fmt.Errorf("%w: the bytes' digest is sha256:%s, not %s", ErrOCIDigest, st.SHA256, u.Digest)
			}
			return Resolved{Key: key, Package: pkg}, nil
		},
		// The same layer again is a use (Plan S rulings S33, S87), noted
		// under the layer's lock, which the sweep takes to look again.
		Touch: func() { s.TouchOCIBlob(u.Repo.Name, h) },
	}
	return s.Publish(ctx, up)
}

// MountBlob references, in a hosted oci repo, a layer that another oci repo
// of the store holds, without copying it (hosted spec §8.4, a cross-repo
// mount): a hosted repo's reference, or a proxy repo's through any of its
// upstreams. The caller has checked that the client may read from. It
// answers ErrNotFound when from does not hold the digest, or the layer is
// not whole, so that the format opens an upload session instead (202), and
// ErrIdentical with the sidecar when repo holds it already. Under the
// layer's package lock, the mount is audited as a publish with mount_from,
// fail closed, then linked and indexed; a read-only repo is ErrReadOnly,
// audited. Its record's time is the mount's, which the blob collection's
// grace counts from.
func (s *Service) MountBlob(ctx context.Context, c authz.Caller, repo, from *config.Repo, digest string) (*store.Meta, error) {
	if err := s.ociRepo(repo); err != nil {
		return nil, err
	}
	if from == nil || from.Format != config.FormatOCI {
		return nil, fmt.Errorf("%w: no oci repo to mount from", ErrNotFound)
	}
	h, err := ParseOCIDigest(digest)
	if err != nil {
		s.RefuseUpload(ctx, c, repo.Name, digest, err.Error())
		return nil, err
	}
	key := OCIBlobKey(h)
	refuse := func(reason string, err error) (*store.Meta, error) {
		s.uploads.Inc(repo.Name, resultRefused)
		s.auditRefused(ctx, c, audit.ActionPublish, repo.Name, key, map[string]any{"reason": reason, "mount_from": from.Name})
		return nil, err
	}
	if repo.ReadOnly {
		return refuse("read_only", ErrReadOnly)
	}
	pkg := PackageOf(repo, key)
	defer s.d.Engine.PackageLock(repo.Name, pkg)()
	id := store.ID{Repo: repo.Name, Upstream: store.HostedUpstream, Key: key}
	existing, err := s.d.Store.Stat(ctx, id)
	switch {
	case err == nil:
		s.uploads.Inc(repo.Name, resultIdentical)
		// A use (Plan S ruling S87), under the layer's lock.
		s.TouchOCIBlob(repo.Name, h)
		return existing, ErrIdentical
	case errors.Is(err, store.ErrUnreadable):
		return refuse("unreadable", &UnreadableError{Key: key})
	case !errors.Is(err, store.ErrNotFound):
		return nil, fmt.Errorf("hosted: %w", err)
	}
	// A lost reference (its sidecar stands, its bytes are gone) is restored
	// by an upload, which keeps its record, never by a mount.
	switch _, err := s.d.Store.Sidecar(ctx, id); {
	case err == nil, errors.Is(err, store.ErrUnreadable):
		return nil, fmt.Errorf("%w: %s is recorded in %s and lost: upload it again", ErrNotFound, digest, repo.Name)
	case !errors.Is(err, store.ErrNotFound):
		return nil, fmt.Errorf("hosted: %w", err)
	}
	var sources []store.ID
	if from.Hosted() {
		sources = append(sources, store.ID{Repo: from.Name, Upstream: store.HostedUpstream, Key: key})
	} else {
		for _, up := range from.Upstreams {
			sources = append(sources, store.ID{Repo: from.Name, Upstream: up.Name, Key: key})
		}
	}
	var size int64 = -1
	for _, src := range sources {
		if m, err := s.d.Store.Stat(ctx, src); err == nil && m.Kind == store.KindBlob && m.SHA256 == h {
			size = m.Size
			break
		}
	}
	if size < 0 {
		return nil, fmt.Errorf("%w: %s holds no %s", ErrNotFound, from.Name, digest)
	}
	detail := map[string]any{"sha256": h, "size": size, "mount_from": from.Name}
	if err := s.d.Audit.Audit(ctx, c, audit.ActionPublish, repo.Name, key, audit.ResultOK, detail); err != nil {
		s.uploads.Inc(repo.Name, resultFailed)
		return nil, fmt.Errorf("%w: %w", ErrUnaudited, err)
	}
	cctx := context.WithoutCancel(ctx)
	now := s.now().UTC()
	m := &store.Meta{
		V: store.MetaVersion, Kind: store.KindBlob, Size: size, SHA256: h, ContentType: "application/octet-stream",
		FetchedAt: now, LastModified: now.Format(http.TimeFormat),
		Record: &store.Record{Package: pkg, PublishedAt: now, PublishedBy: publisher(c)},
	}
	err = s.d.Engine.LinkHosted(cctx, id, m)
	s.gens.bump(repo.Name, pkg)
	if err != nil {
		s.uploads.Inc(repo.Name, resultFailed)
		fd := map[string]any{"sha256": h, "mount_from": from.Name, "error": err.Error()}
		if aerr := s.d.Audit.Audit(cctx, c, audit.ActionPublishFailed, repo.Name, key, audit.ResultFailed, fd); aerr != nil {
			s.log.Warn("publish.failed could not be audited", "repo", repo.Name, "key", key, "err", aerr)
		}
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: %s went while it was mounted", ErrNotFound, digest)
		}
		return nil, fmt.Errorf("hosted: mount %s: %w", id, err)
	}
	s.uploads.Inc(repo.Name, resultPublished)
	return m, nil
}

// OCIManifestUpload is one manifest arriving for an image of a hosted oci
// repo (Plan S ruling S8): its bytes as pushed, whole (at most
// MaxOCIManifest), what the oci format read from them, and the tag or the
// digest the PUT named.
type OCIManifestUpload struct {
	Repo  *config.Repo
	Image string
	// Tag is the tag the PUT named, "" for a PUT by digest; Digest the
	// digest it named, "" for a PUT by tag, which the bytes must have.
	Tag, Digest string
	Body        []byte
	Manifest    OCIManifest
	Caller      authz.Caller
}

// OCIPublished is what PublishManifest stored: the manifest's digest and
// sidecar, and whether it was stored already (a re-push, 201 all the same).
type OCIPublished struct {
	Digest    string
	Meta      *store.Meta
	Identical bool
}

// PublishManifest stores a manifest of an image of a hosted oci repo and,
// pushed by tag, points the tag at it (hosted spec §8.4, Plan S rulings S8,
// S10, S11). Its digest is its bytes' sha256, which a PUT by digest must
// name (ErrOCIDigest). Under the image's lock, then the repo's blob
// collection lock, every config and layer must be the repo's and every
// child manifest the image's (an *OCIMissingError), its subject need not
// be; then Publish, audited, with the record the summary of what it
// references. The same bytes again are identical, and the tag is still set.
// A tag that immutable_tags covers and that points to another digest is
// refused (*ImmutableTagError, audited tag.set refused): the manifest by
// digest stays stored, as helm and buildx push by digest first. Refusals
// are audited; nothing reads the index (Plan S ruling S7), so that pushes
// work while the hosted index is stale.
func (s *Service) PublishManifest(ctx context.Context, u OCIManifestUpload) (OCIPublished, error) {
	var out OCIPublished
	if err := s.ociRepo(u.Repo); err != nil {
		return out, err
	}
	repo := u.Repo.Name
	name := u.Image
	if u.Tag != "" {
		name = OCITagUnit(u.Image, u.Tag)
	} else if u.Digest != "" {
		name = u.Image + "@" + u.Digest
	}
	refuse := func(err error) (OCIPublished, error) {
		s.RefuseUpload(ctx, u.Caller, repo, name, err.Error())
		return out, err
	}
	if !validOCIImage(u.Image) {
		return refuse(fmt.Errorf("%w: %.300q", ErrOCIName, u.Image))
	}
	if u.Tag != "" && !validOCITag(u.Tag) {
		return refuse(fmt.Errorf("%w: %.200q", ErrOCITag, u.Tag))
	}
	if len(u.Body) > MaxOCIManifest {
		s.uploads.Inc(repo, resultTooLarge)
		s.auditRefused(ctx, u.Caller, audit.ActionPublish, repo, clip(name, maxRefusedName), map[string]any{"reason": "too large", "size": len(u.Body)})
		return out, fmt.Errorf("%w: a manifest of %d bytes (at most %d)", ErrTooLarge, len(u.Body), MaxOCIManifest)
	}
	sum := sha256.Sum256(u.Body)
	h := hex.EncodeToString(sum[:])
	out.Digest = ociSHA256 + h
	if u.Digest != "" && u.Digest != out.Digest {
		return refuse(fmt.Errorf("%w: the manifest's digest is %s, not %.80q", ErrOCIDigest, out.Digest, u.Digest))
	}
	formatDoc, summary, err := ociRecord(u.Manifest)
	if err != nil {
		return refuse(err)
	}
	key := OCIManifestKey(u.Image, h)

	// The image's lock, then the collection's (Plan S ruling S5): the
	// check that every layer is there and the commit happen under both, so
	// that the nightly collection cannot remove a layer between them. A
	// collection holds its lock from its mark to its sweep and never takes
	// an image's.
	defer s.d.Engine.PackageLock(repo, u.Image)()
	defer s.d.Engine.PackageLock(repo, ociGCPackage)()
	m, err := s.Publish(ctx, Upload{
		Repo: u.Repo, Key: key, Package: u.Image, Name: u.Image, Version: out.Digest,
		Body: bytes.NewReader(u.Body), Length: int64(len(u.Body)), Caller: u.Caller,
		Kind: store.KindManifest, ContentType: u.Manifest.MediaType, Locked: true,
		Check: func(st Staged) (Derived, error) {
			if st.SHA256 != h {
				return Derived{}, fmt.Errorf("%w: the staged manifest is not the bytes that were read", ErrInternal)
			}
			if err := s.ociPresent(ctx, u.Repo, u.Image, u.Manifest); err != nil {
				return Derived{}, err
			}
			return Derived{Format: formatDoc, Summary: summary}, nil
		},
	})
	switch {
	case errors.Is(err, ErrIdentical):
		out.Identical = true
	case err != nil:
		return out, err
	}
	out.Meta = m
	if u.Tag == "" {
		return out, nil
	}
	return out, s.setTagLocked(ctx, u.Caller, u.Repo, u.Image, u.Tag, out.Digest)
}

// ociRecord builds a manifest's format document and summary (Plan S ruling
// S11), and refuses what they cannot carry (ErrOCIManifest): a digest that
// is not sha256 lower-case hex, a media type too long, annotations past 16
// KiB, and more references than the summary holds with room for its
// untagged_at, since a manifest stored without them would let the blob
// collection remove its layers.
func ociRecord(man OCIManifest) (formatDoc, summary json.RawMessage, err error) {
	bad := func(what string, args ...any) (json.RawMessage, json.RawMessage, error) {
		return nil, nil, fmt.Errorf("%w: %s", ErrOCIManifest, fmt.Sprintf(what, args...))
	}
	for _, t := range []string{man.MediaType, man.ArtifactType, man.Config.MediaType} {
		if len(t) > maxOCIMediaType || strings.IndexFunc(t, unprintable) >= 0 {
			return bad("a media type longer than %d bytes", maxOCIMediaType)
		}
	}
	if man.MediaType == "" {
		return bad("no media type")
	}
	f := ociFormat{MediaType: man.MediaType, ArtifactType: man.ArtifactType, ConfigMediaType: man.Config.MediaType,
		Annotations: man.Annotations}
	sm := ociSummary{MediaType: man.MediaType, ArtifactType: man.ArtifactType}
	if sm.ArtifactType == "" {
		sm.ArtifactType = man.Config.MediaType
	}
	seen := map[string]bool{}
	add := func(list *[]string, digest string) error {
		h, err := ParseOCIDigest(digest)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrOCIManifest, err)
		}
		if !seen[h] {
			seen[h] = true
			*list = append(*list, h)
		}
		return nil
	}
	if man.Config.Digest != "" {
		if err := add(&sm.Blobs, man.Config.Digest); err != nil {
			return nil, nil, err
		}
		f.Config = man.Config.Digest
	}
	for _, l := range man.Layers {
		if err := add(&sm.Blobs, l.Digest); err != nil {
			return nil, nil, err
		}
	}
	clear(seen)
	for _, c := range man.Manifests {
		if err := add(&sm.Children, c.Digest); err != nil {
			return nil, nil, err
		}
		if c.Platform != "" {
			if len(c.Platform) > maxOCIMediaType || strings.IndexFunc(c.Platform, unprintable) >= 0 {
				return bad("a platform longer than %d bytes", maxOCIMediaType)
			}
			if f.Platforms == nil {
				f.Platforms = map[string]string{}
			}
			f.Platforms[c.Digest] = c.Platform
		}
	}
	if man.Subject != "" {
		h, err := ParseOCIDigest(man.Subject)
		if err != nil {
			return nil, nil, fmt.Errorf("%w: its subject: %w", ErrOCIManifest, err)
		}
		sm.Subject, f.Subject = h, man.Subject
		// A referrer's annotations are what the referrers API lists.
		sm.Annotations = man.Annotations
	}
	if len(man.Annotations) > 0 {
		doc, err := json.Marshal(man.Annotations)
		if err != nil || store.SummaryOver(doc, maxOCIAnnotations) {
			return bad("its annotations are larger than %d bytes", maxOCIAnnotations)
		}
	}
	if formatDoc, err = json.Marshal(f); err != nil {
		return nil, nil, fmt.Errorf("hosted: %w", err)
	}
	// Measured with the longest untagged_at a later tag move writes.
	probe := sm
	probe.UntaggedAt = time.Date(9999, 12, 31, 23, 59, 59, 999999999, time.UTC)
	doc, err := json.Marshal(probe)
	if err != nil {
		return nil, nil, fmt.Errorf("hosted: %w", err)
	}
	if store.SummaryOver(doc, store.MaxRecordSummaryOCI-ociUntaggedRoom) {
		return bad("it references %d blobs and %d manifests, more than a hosted manifest may (about 900 in all)", len(sm.Blobs), len(sm.Children))
	}
	if summary, err = json.Marshal(sm); err != nil {
		return nil, nil, fmt.Errorf("hosted: %w", err)
	}
	return formatDoc, summary, nil
}

// ociPresent checks, under the image's lock and the collection's, that
// everything a manifest references is there (Plan S ruling S8): its config
// and layers are the repo's own (a reference in its _hosted slot, never
// another repo's bytes, which would leak them to whoever reads this repo),
// and its child manifests are the image's. The store is read, not the
// index (Plan S ruling S7).
func (s *Service) ociPresent(ctx context.Context, repo *config.Repo, image string, man OCIManifest) error {
	check := func(key, digest string, manifest bool) error {
		_, err := s.d.Store.Stat(ctx, store.ID{Repo: repo.Name, Upstream: store.HostedUpstream, Key: key})
		switch {
		case err == nil:
			return nil
		case errors.Is(err, store.ErrNotFound):
			// Absent, lost, undescribed or unreadable: nothing a pull of
			// the manifest could be served.
			return &OCIMissingError{Digest: digest, Manifest: manifest}
		}
		return fmt.Errorf("hosted: %w", err)
	}
	// Each digest is looked at once (Plan S ruling S91): a manifest may name
	// one layer thousands of times, and every manifest PUT of the repo
	// waits for the collection lock this one holds.
	seen := map[string]bool{}
	blobs := append([]OCIDescriptor(nil), man.Layers...)
	if man.Config.Digest != "" {
		blobs = append(blobs, man.Config)
	}
	for _, b := range blobs {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("%w: %w", ErrBody, err)
		}
		h, _ := ParseOCIDigest(b.Digest)
		if seen[h] {
			continue
		}
		seen[h] = true
		if err := check(OCIBlobKey(h), b.Digest, false); err != nil {
			return err
		}
	}
	clear(seen)
	for _, c := range man.Manifests {
		h, _ := ParseOCIDigest(c.Digest)
		if seen[h] {
			continue
		}
		seen[h] = true
		if err := check(OCIManifestKey(image, h), c.Digest, true); err != nil {
			return err
		}
	}
	return nil
}

// ResolveTag returns the digest a tag of an image points to, read from its
// record, the truth, and never from the index (Plan S ruling S7): a pull by
// tag works while the hosted index is stale. A tag that is not set is
// ErrNotFound.
func (s *Service) ResolveTag(ctx context.Context, repo *config.Repo, image, tag string) (string, error) {
	if err := s.ociRepo(repo); err != nil {
		return "", err
	}
	if !validOCIImage(image) {
		return "", fmt.Errorf("%w: %.300q", ErrOCIName, image)
	}
	if !validOCITag(tag) {
		return "", fmt.Errorf("%w: %.200q", ErrOCITag, tag)
	}
	target, err := s.pointerTarget(ctx, repo.Name, store.RecordTags, image, tag)
	switch {
	case err != nil:
		return "", err
	case target == "":
		return "", fmt.Errorf("%w: the tag %s of %s", ErrNotFound, tag, image)
	}
	return target, nil
}

// SetTag points a tag of an image of a hosted oci repo at one of its
// manifests (Plan S rulings S7, S10), at the write level: SetPointer for
// oci. Under the image's lock, from the records: the manifest must be the
// image's (an *OCIMissingError); a tag that already points there changes
// nothing, audits nothing; one that immutable_tags covers and points
// elsewhere is refused (*ImmutableTagError). The tag.set record is written
// first, fail closed, then untagged_at into the manifest it leaves, then the
// pointer. It does not read the index.
func (s *Service) SetTag(ctx context.Context, c authz.Caller, repo *config.Repo, image, tag, digest string) error {
	if err := s.ociRepo(repo); err != nil {
		return err
	}
	if !validOCIImage(image) {
		s.auditRefused(ctx, c, audit.ActionTagSet, repo.Name, clip(image, maxRefusedName), map[string]any{"reason": "invalid", "tag": clip(tag, maxRefusedName)})
		return fmt.Errorf("%w: %.300q", ErrOCIName, image)
	}
	defer s.d.Engine.PackageLock(repo.Name, image)()
	return s.setTagLocked(ctx, c, repo, image, tag, digest)
}

// setTagLocked is SetTag, the image's lock held.
func (s *Service) setTagLocked(ctx context.Context, c authz.Caller, repo *config.Repo, image, tag, digest string) error {
	refuse := func(reason string, err error) error {
		s.auditRefused(ctx, c, audit.ActionTagSet, repo.Name, image, map[string]any{
			"reason": reason, "tag": clip(tag, maxRefusedName), "new": clip(digest, maxRefusedName)})
		return err
	}
	if !validOCITag(tag) {
		return refuse("invalid", fmt.Errorf("%w: %.200q", ErrOCITag, tag))
	}
	if _, err := ParseOCIDigest(digest); err != nil {
		return refuse("invalid", err)
	}
	if repo.ReadOnly {
		return refuse("read_only", ErrReadOnly)
	}
	there, err := s.ociTarget(ctx, repo, index.Pointer{Repo: repo.Name, Kind: store.RecordTags, Scope: image, Name: tag, Target: digest})
	switch {
	case errors.Is(err, ErrUnreadable):
		return refuse("unreadable", err)
	case err != nil:
		return err
	case !there:
		return refuse("no such manifest", &OCIMissingError{Digest: digest, Manifest: true})
	}
	old, err := s.pointerTarget(ctx, repo.Name, store.RecordTags, image, tag)
	switch {
	case errors.Is(err, ErrInvalid):
		return refuse("tag case", err)
	case err != nil:
		return err
	}
	if old == digest {
		return nil
	}
	if old != "" && immutable(repo, tag) {
		return refuse("immutable", &ImmutableTagError{Tag: tag})
	}
	if old == "" && immutable(repo, tag) {
		// pointerTarget takes a record that does not decode for no tag; an
		// immutable one may point anywhere, so it is not moved (Plan S
		// ruling S94). A mutable one is repaired by the set.
		switch _, err := s.d.Store.GetRecord(ctx, store.PointerKey(repo.Name, store.RecordTags, image, tag)); {
		case err == nil:
			return refuse("unreadable", fmt.Errorf("%w: the record of the immutable tag %s of %s does not decode: ask an admin (kissmirror admin reconcile)", ErrUnreadable, tag, image))
		case !errors.Is(err, store.ErrNotFound):
			return fmt.Errorf("hosted: %w", err)
		}
	}
	if old == "" {
		// A new tag takes room (Plan S ruling S84), counted in records/, the
		// truth, so that the bound holds while the index is stale.
		names, err := s.d.Store.PointerNames(ctx, repo.Name, store.RecordTags, image, maxOCIImageTags)
		switch {
		case err != nil:
			return fmt.Errorf("hosted: %w", err)
		case len(names) >= maxOCIImageTags:
			return refuse("too many tags", fmt.Errorf("%w: %s holds %d tags, the most an image may: delete some first", ErrOCITooManyTags, image, maxOCIImageTags))
		}
	}
	changes := []tagChange{{name: tag, old: old, new: digest}}
	return s.applyOCITagsLocked(ctx, c, repo, image, changes, func() error {
		_, err := s.auditTags(ctx, c, repo.Name, image, changes)
		return err
	})
}

// Untag removes a tag of an image of a hosted oci repo (Plan S ruling S14):
// a client's DELETE of a manifest by tag, DeletePointer for oci, at the
// delete level; the manifest stays. A tag that is not set is ErrNotFound,
// not audited; one that immutable_tags covers is refused
// (*ImmutableTagError, Plan S ruling S27), as a read-only repo is, audited.
// Under the image's lock: untagged_at into the manifest, then tag.delete,
// each fail closed, then the pointer (applyOCITagsLocked).
func (s *Service) Untag(ctx context.Context, c authz.Caller, repo *config.Repo, image, tag string) error {
	if err := s.ociRepo(repo); err != nil {
		return err
	}
	refuse := func(reason string, err error) error {
		s.auditRefused(ctx, c, audit.ActionTagDelete, repo.Name, clip(image, maxRefusedName), map[string]any{
			"reason": reason, "tag": clip(tag, maxRefusedName)})
		return err
	}
	switch {
	case !validOCIImage(image):
		return refuse("invalid", fmt.Errorf("%w: %.300q", ErrOCIName, image))
	case !validOCITag(tag):
		return refuse("invalid", fmt.Errorf("%w: %.200q", ErrOCITag, tag))
	case repo.ReadOnly:
		return refuse("read_only", ErrReadOnly)
	}
	defer s.d.Engine.PackageLock(repo.Name, image)()
	old, err := s.pointerTarget(ctx, repo.Name, store.RecordTags, image, tag)
	switch {
	case errors.Is(err, ErrInvalid):
		return refuse("tag case", err)
	case err != nil:
		return err
	case old == "":
		return fmt.Errorf("%w: the tag %s of %s", ErrNotFound, tag, image)
	case immutable(repo, tag):
		return refuse("immutable", &ImmutableTagError{Tag: tag})
	}
	changes := []tagChange{{name: tag, old: old}}
	return s.applyOCITagsLocked(ctx, c, repo, image, changes, func() error {
		_, err := s.auditTags(ctx, c, repo.Name, image, changes)
		return err
	})
}

// applyOCITagsLocked makes tag changes of an image, its lock held: first
// the time each manifest a tag leaves lost it (Plan S ruling S13), then the
// audit record (record, fail closed), then the pointers (applyTagsLocked).
// untagged_at goes first, and fails closed (Plan S ruling S89): a crash
// or a refused record after it leaves a tagged manifest with an
// untagged_at, which nothing reads while it is tagged, where a tag moved
// without it would leave an untagged manifest counted from its publish,
// which untagged_days could delete at the next pass. It is written whether
// or not another tag still points there (Plan S ruling S25): only the last
// tag's leaving is read, and telling the last needs the index, which a tag
// write does not read (Plan S ruling S7). So a record that cannot take it
// refuses every move off its manifest, not only the last (Plan S ruling
// S101).
//
// Each manifest left is marked once, however many of its tags leave it
// (Plan S ruling S103): a retention or admin delete of a digest unit with
// N tags rewrote its sidecar N times under the image's lock.
func (s *Service) applyOCITagsLocked(ctx context.Context, c authz.Caller, repo *config.Repo, image string, changes []tagChange, record func() error) error {
	marked := map[string]bool{}
	for _, ch := range changes {
		if ch.old != "" && ch.old != ch.new && !marked[ch.old] {
			marked[ch.old] = true
			if err := s.markUntaggedLocked(ctx, repo, image, ch.old); err != nil {
				return err
			}
		}
	}
	if err := record(); err != nil {
		return err
	}
	return s.applyTagsLocked(context.WithoutCancel(ctx), c, repo, store.RecordTags, image, changes)
}

// markUntaggedLocked writes the time a tag left a manifest into its record's
// summary (Plan S rulings S13, S89). A manifest that is gone has nothing to
// write; a record that cannot be rewritten, or whose summary does not
// decode, is an error: the tag stays.
func (s *Service) markUntaggedLocked(ctx context.Context, repo *config.Repo, image, digest string) error {
	h, err := ParseOCIDigest(digest)
	if err != nil {
		return nil // no manifest of the image has that name
	}
	id := store.ID{Repo: repo.Name, Upstream: store.HostedUpstream, Key: OCIManifestKey(image, h)}
	now := s.now().UTC()
	err = s.d.Engine.UpdateHosted(ctx, id, func(m *store.Meta) error {
		if m.Record == nil {
			return fmt.Errorf("hosted: %s has no record", id.Key)
		}
		var sum ociSummary
		if err := json.Unmarshal(m.Record.Summary, &sum); err != nil {
			return fmt.Errorf("hosted: the summary of %s: %w", id.Key, err)
		}
		sum.UntaggedAt = now
		doc, err := json.Marshal(sum)
		if err != nil {
			return fmt.Errorf("hosted: %w", err)
		}
		m.Record.Summary = doc
		return nil
	})
	switch {
	case err == nil, errors.Is(err, store.ErrNotFound):
		return nil
	case errors.Is(err, store.ErrUnreadable):
		err = &UnreadableError{Key: id.Key}
	}
	s.log.Warn("the time a manifest lost its tag could not be recorded: the tag stays",
		"repo", repo.Name, "image", image, "digest", digest, "err", err)
	return fmt.Errorf("hosted: the time %s of %s lost its tag cannot be recorded, so the tag stays: %w", digest, image, err)
}

// ociTarget is OCI's PointerTarget (hosted spec §11): a tag's manifest is
// there when its image's key of the digest holds a readable manifest whose
// record names that digest.
func (s *Service) ociTarget(ctx context.Context, repo *config.Repo, p index.Pointer) (bool, error) {
	h, err := ParseOCIDigest(p.Target)
	if err != nil || !validOCIImage(p.Scope) {
		return false, nil
	}
	id, err := hostedID(repo.Name, OCIManifestKey(p.Scope, h))
	if err != nil {
		return false, nil
	}
	m, err := s.d.Store.Stat(ctx, id)
	switch {
	case err == nil:
		return m.Record != nil && m.Record.Version == p.Target, nil
	case errors.Is(err, store.ErrUnreadable):
		return false, &UnreadableError{Key: id.Key}
	case errors.Is(err, store.ErrNotFound), errors.Is(err, store.ErrNotDescribed):
		return false, nil
	}
	return false, fmt.Errorf("hosted: %w", err)
}

// ociNode is a manifest of an image as the index has it: its row without
// its summary, what the graph reads of the summary (its media types, its
// subject, its children, its untagged_at), the tags that point to it, the manifests of the image that list
// it as a child (parents) and those whose subject it is (referrers).
type ociNode struct {
	row       ociRow
	hex       string
	sum       ociSummary
	tags      []index.Pointer
	parents   []string
	referrers []string
}

// ociRow is what a graph keeps of a manifest's index row (Plan S ruling
// S85): its key, size, digest, times and hold, not its summary or its
// names, which the key and the graph already say.
type ociRow struct {
	Key                                string
	Size                               int64
	SHA256                             string
	PublishedAt, FetchedAt, LastAccess time.Time
	Hold                               string
}

// ociGraph is an image's manifests, by hex digest.
type ociGraph struct {
	image string
	nodes map[string]*ociNode
}

// ociGraphs reads the manifests and tags of one image of a hosted oci repo
// ("" for every image) from the index, which the caller checked is ready.
// A row whose summary cannot be read fails it closed, the error naming its
// key (Plan S final review T6-graphs): read as a manifest that references
// nothing, it would leave its children without their parent and its
// referrers without their subject, which retention, a client's delete by
// digest and deleteOCIUnit would then remove from a kept index. The
// caller refuses, or its pass stops, until the row is written again from
// its sidecar (an index rebuild, or the hosted resync).
func ociGraphs(ctx context.Context, ix Index, repo, image string) (map[string]*ociGraph, error) {
	prefix := ociManifests
	if image != "" {
		prefix = ociManifests + image + ociSep
	}
	graphs := map[string]*ociGraph{}
	err := eachRowPaged(ctx, ix.HostedRows, repo, prefix, ociPage, func(row index.Row) error {
		img, h, ok := ociManifestOfKey(row.Key)
		if !ok {
			return nil
		}
		g := graphs[img]
		if g == nil {
			g = &ociGraph{image: img, nodes: map[string]*ociNode{}}
			graphs[img] = g
		}
		sum, err := parseOCISummary(row.Summary)
		if err != nil {
			return fmt.Errorf("%w (the index row of %s)", err, row.Key)
		}
		// What a graph never reads is dropped as each row is read (Plan S
		// ruling S85): its layers, its annotations and the summary itself,
		// so that a graph holds digests, times and flags, a few hundred
		// bytes a manifest, however large the summaries are: not the row
		// either, but what ociRow keeps of it.
		sum.Blobs, sum.Annotations = nil, nil
		sha := row.SHA256
		if sha == h {
			sha = h // one string for both
		}
		g.nodes[h] = &ociNode{hex: h, sum: sum, row: ociRow{Key: row.Key, Size: row.Size, SHA256: sha,
			PublishedAt: row.PublishedAt, FetchedAt: row.FetchedAt, LastAccess: row.LastAccess, Hold: row.Hold}}
		return nil
	})
	if err != nil {
		return nil, err
	}
	ps, err := ix.Pointers(repo, store.RecordTags, image)
	if err != nil {
		return nil, fmt.Errorf("hosted: %w", err)
	}
	for _, p := range ps {
		h, err := ParseOCIDigest(p.Target)
		if err != nil {
			continue
		}
		if g := graphs[p.Scope]; g != nil {
			if n := g.nodes[h]; n != nil {
				n.tags = append(n.tags, p)
			}
		}
	}
	for _, g := range graphs {
		for _, n := range g.nodes {
			for _, c := range n.sum.Children {
				if child := g.nodes[c]; child != nil && c != n.hex {
					child.parents = append(child.parents, n.hex)
				}
			}
			if subj := g.nodes[n.sum.Subject]; subj != nil && n.sum.Subject != n.hex {
				subj.referrers = append(subj.referrers, n.hex)
			}
		}
		for _, n := range g.nodes {
			sort.Strings(n.parents)
			sort.Strings(n.referrers)
		}
	}
	return graphs, nil
}

// eachRowPaged is eachRowOf with its own page size.
func eachRowPaged(ctx context.Context, page func(repo, afterKey string, limit int) ([]index.Row, error), repo, prefix string, size int, fn func(index.Row) error) error {
	after := prefix
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		rows, err := page(repo, after, size)
		if err != nil {
			return fmt.Errorf("hosted: %w", err)
		}
		for _, row := range rows {
			if !strings.HasPrefix(row.Key, prefix) {
				return nil
			}
			if err := fn(row); err != nil {
				return err
			}
		}
		if len(rows) < size {
			return nil
		}
		after = rows[len(rows)-1].Key
	}
}

// closure is a manifest with everything that goes with it (Plan S ruling
// S12): its child manifests and its referrers, and theirs, in the image.
func (g *ociGraph) closure(root *ociNode) []*ociNode {
	out := []*ociNode{root}
	seen := map[string]bool{root.hex: true}
	for i := 0; i < len(out); i++ {
		n := out[i]
		for _, h := range append(append([]string(nil), n.sum.Children...), n.referrers...) {
			if c := g.nodes[h]; c != nil && !seen[h] {
				seen[h] = true
				out = append(out, c)
			}
		}
	}
	return out
}

// untaggedSince is when a manifest lost its last tag, or its publish for one
// never tagged (Plan S ruling S13).
func (n *ociNode) untaggedSince() time.Time {
	at := n.row.PublishedAt
	if at.IsZero() {
		at = n.row.FetchedAt
	}
	if n.sum.UntaggedAt.After(at) {
		return n.sum.UntaggedAt
	}
	return at
}

// keptBy says why an untagged manifest is not a unit retention may delete
// (hosted spec §9.2): a hold, an index of the image that lists it, the
// manifest of the image that is its subject; "" for none.
func (g *ociGraph) keptBy(n *ociNode) string {
	switch {
	case n.row.Hold != "":
		return "hold: " + n.row.Hold
	case len(n.parents) > 0:
		return "parent index " + OCIDigestUnit(g.image, n.parents[0])
	case g.nodes[n.sum.Subject] != nil && n.sum.Subject != n.hex:
		return "referrer of " + OCIDigestUnit(g.image, n.sum.Subject)
	}
	return ""
}

// unit is the unit of a manifest, by its tag p or, p nil, by its digest
// (Plan S ruling S12): its keys are the manifest's closure, which a hold
// holds, and its size theirs.
func (g *ociGraph) unit(repo string, n *ociNode, p *index.Pointer) Unit {
	u := Unit{Group: g.image, LastUse: n.row.LastAccess}
	for _, o := range g.closure(n) {
		u.Size += o.row.Size
		u.Keys = append(u.Keys, UnitKey{ID: store.ID{Repo: repo, Upstream: store.HostedUpstream, Key: o.row.Key},
			SHA256: o.row.SHA256, PublishedAt: o.row.PublishedAt})
	}
	if p != nil {
		u.Name, u.Match, u.Time = OCITagUnit(g.image, p.Name), p.Name, p.SetAt
		if n.row.Hold != "" {
			u.Protected = "hold: " + n.row.Hold
		}
		return u
	}
	u.Name, u.Time = OCIDigestUnit(g.image, n.hex), n.untaggedSince()
	if len(n.tags) > 0 {
		// A manifest named by its digest while tags point to it: a hold
		// takes it so; retention sees its tags' units instead.
		names := make([]string, len(n.tags))
		for i, t := range n.tags {
			names[i] = t.Name
		}
		u.Protected = "tagged: " + strings.Join(names, ", ")
		if n.row.Hold != "" {
			u.Protected = "hold: " + n.row.Hold
		}
		return u
	}
	u.Untagged = true
	u.Protected = g.keptBy(n)
	return u
}

// units are an image's units: a tag unit for each tag of a manifest it
// holds (a tag whose manifest is gone is reconcile's to report), and an
// untagged unit for each manifest no tag points to.
func (g *ociGraph) units(repo string) []Unit {
	var out []Unit
	for _, n := range g.nodes {
		for i := range n.tags {
			out = append(out, g.unit(repo, n, &n.tags[i]))
		}
		if len(n.tags) == 0 {
			out = append(out, g.unit(repo, n, nil))
		}
	}
	return out
}

// ociUnits is OCI's unit source (hosted spec §9.1, Plan S ruling S12): a
// unit is a tag, "<image>:<tag>", matched by its tag, its time when it was
// set, kept_last per image; or an untagged manifest, "<image>@sha256:<hex>",
// which only an untagged_days rule matches, from when it lost its last tag.
// An untagged manifest an index of its image lists, or whose subject the
// image holds, is kept with them and goes with them.
type ociUnits struct{ ix Index }

func (o ociUnits) Units(ctx context.Context, repo *config.Repo) ([]Unit, error) {
	graphs, err := ociGraphs(ctx, o.ix, repo.Name, "")
	if err != nil {
		return nil, err
	}
	var out []Unit
	for _, g := range graphs {
		out = append(out, g.units(repo.Name)...)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Name < out[b].Name })
	return out, nil
}

// Unit finds one unit by its name, reading only its image's rows and tags.
// A manifest named by its digest is found whether it is tagged or not.
func (o ociUnits) Unit(ctx context.Context, repo *config.Repo, name string) (Unit, error) {
	g, n, p, err := ociFind(ctx, o.ix, repo.Name, name)
	if err != nil {
		return Unit{}, err
	}
	return g.unit(repo.Name, n, p), nil
}

// ociFind reads a unit's image and finds its manifest, and its tag for a tag
// unit: ErrNotFound when the name is none of an oci unit's, or names
// nothing the image holds.
func ociFind(ctx context.Context, ix Index, repo, name string) (*ociGraph, *ociNode, *index.Pointer, error) {
	image, tag, h, ok := SplitOCIUnit(name)
	if !ok {
		return nil, nil, nil, fmt.Errorf("%w: %.300s (an oci unit is <image>:<tag> or <image>@sha256:<hex>)", ErrNotFound, name)
	}
	graphs, err := ociGraphs(ctx, ix, repo, image)
	if err != nil {
		return nil, nil, nil, err
	}
	g := graphs[image]
	if g == nil {
		return nil, nil, nil, fmt.Errorf("%w: %s", ErrNotFound, name)
	}
	if tag == "" {
		n := g.nodes[h]
		if n == nil {
			return nil, nil, nil, fmt.Errorf("%w: %s", ErrNotFound, name)
		}
		return g, n, nil, nil
	}
	for _, n := range g.nodes {
		for i := range n.tags {
			if n.tags[i].Name == tag {
				return g, n, &n.tags[i], nil
			}
		}
	}
	return nil, nil, nil, fmt.Errorf("%w: %s", ErrNotFound, name)
}

// deleteOCIUnit is retention's delete of an OCI unit (hosted spec §9.2, Plan
// S ruling S12), under its image's lock, the unit read again from the index
// and compared with the plan's: a tag moved or set again, a manifest tagged,
// held or kept by an index or a subject since is skipped. A tag unit loses
// its tag (retention.delete of the unit, fail closed, then the pointer),
// then its manifest in the same pass when no tag, index or subject keeps it
// any more; an untagged unit loses its manifest. A manifest goes with the
// child manifests and referrers that nothing else keeps (deleteOCICascade).
func (s *Service) deleteOCIUnit(ctx context.Context, c authz.Caller, repo *config.Repo, u Unit) (int, error) {
	image, tag, _, ok := SplitOCIUnit(u.Name)
	if !ok {
		return 0, fmt.Errorf("%w: %s", ErrNotFound, u.Name)
	}
	defer s.d.Engine.PackageLock(repo.Name, image)()
	// Asked under the lock (Plan S ruling S81): a write that held it while
	// this waited, and whose index write failed, leaves a graph without it.
	if !s.IndexReady() {
		return 0, ErrIndexNotReady
	}
	g, n, p, err := ociFind(ctx, s.d.Index, repo.Name, u.Name)
	if err != nil {
		return 0, err
	}
	fresh := g.unit(repo.Name, n, p)
	switch {
	case n.row.Hold != "":
		return 0, &HeldError{Key: u.Name, Reason: n.row.Hold}
	case fresh.Protected != "" || fresh.Untagged != u.Untagged || !fresh.Time.Equal(u.Time) || len(u.Keys) == 0 ||
		fresh.Keys[0].ID != u.Keys[0].ID || fresh.Keys[0].SHA256 != u.Keys[0].SHA256 ||
		!fresh.Keys[0].PublishedAt.Equal(u.Keys[0].PublishedAt):
		return 0, fmt.Errorf("%w: %s", ErrChanged, u.Name)
	}
	cctx := context.WithoutCancel(ctx)
	if tag != "" {
		digest := ociSHA256 + n.hex
		detail := map[string]any{"tag": tag, "target": digest, "reason": store.TombstoneRetention}
		err := s.applyOCITagsLocked(ctx, c, repo, image, []tagChange{{name: tag, old: digest}}, func() error {
			if err := s.d.Audit.Audit(ctx, c, audit.ActionRetentionDelete, repo.Name, u.Name, audit.ResultOK, detail); err != nil {
				return fmt.Errorf("%w: %w", ErrUnaudited, err)
			}
			return nil
		})
		if err != nil {
			return 0, err
		}
		n.tags = nil
		if others, err := s.d.Index.Pointers(repo.Name, store.RecordTags, image); err == nil {
			for _, o := range others {
				if o.Target == digest {
					n.tags = append(n.tags, o)
				}
			}
		} else {
			return 0, fmt.Errorf("hosted: %w", err)
		}
		if len(n.tags) > 0 || g.keptBy(n) != "" {
			return 0, nil
		}
	}
	return s.deleteOCICascade(cctx, c, repo, g, n, audit.ActionRetentionDelete, store.TombstoneRetention)
}

// deleteOCICascade deletes an untagged manifest that nothing keeps, the
// image's lock held, then the child manifests and the referrers that nothing
// else keeps (hosted spec §9.2: "it goes with its subject"): untagged,
// unheld, and listed by no other manifest of the image that stays. Parents
// go before their children, so that a crash in between leaves children
// nothing references, which lose nothing, never an index whose platforms
// are gone. Each is audited (action), fail closed, and leaves no tombstone.
// The root must be there, readable and described; a child that is not is
// passed over. It returns how many manifests went.
func (s *Service) deleteOCICascade(ctx context.Context, c authz.Caller, repo *config.Repo, g *ociGraph, root *ociNode, action, reason string) (int, error) {
	order := []*ociNode{root}
	gone := map[string]bool{root.hex: true}
	for i := 0; i < len(order); i++ {
		d := order[i]
		for _, h := range append(append([]string(nil), d.sum.Children...), d.referrers...) {
			cn := g.nodes[h]
			if cn == nil || gone[h] || len(cn.tags) > 0 || cn.row.Hold != "" {
				continue
			}
			kept := false
			for _, p := range cn.parents {
				kept = kept || !gone[p]
			}
			if subj := cn.sum.Subject; subj != "" && g.nodes[subj] != nil && !gone[subj] {
				kept = true
			}
			if !kept {
				gone[h] = true
				order = append(order, cn)
			}
		}
	}
	n := 0
	for i, o := range order {
		id := store.ID{Repo: repo.Name, Upstream: store.HostedUpstream, Key: o.row.Key}
		m, undescribed, err := s.statDescribed(ctx, id)
		switch {
		case err != nil && i == 0:
			return 0, err
		case err != nil:
			continue
		case undescribed && i == 0:
			return 0, fmt.Errorf("%w: %s", ErrUndescribed, id.Key)
		case undescribed:
			continue
		case m.Record != nil && m.Record.Hold != nil:
			if i == 0 {
				return 0, &HeldError{Key: id.Key, Reason: m.Record.Hold.Reason}
			}
			continue
		}
		if err := s.deleteLocked(ctx, c, repo, unitObject{ID: id, Meta: m}, action, reason); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// deleteOCIUnitAdmin is DeleteUnit for oci (Plan S ruling S12): an admin's
// delete of a tag unit removes the tag, then its manifest as retention
// would; of a manifest by its digest, removes its tags, then it, a referrer
// too (Plan S ruling S93), refused when held or when an index of the image
// lists it; each with what nothing else keeps, audited delete and
// tag.delete. It reads the index.
func (s *Service) deleteOCIUnitAdmin(ctx context.Context, c authz.Caller, repo *config.Repo, unit string) (int, error) {
	image, tag, _, ok := SplitOCIUnit(unit)
	if !ok {
		return 0, fmt.Errorf("%w: %.300s (an oci unit is <image>:<tag> or <image>@sha256:<hex>)", ErrNotFound, unit)
	}
	defer s.d.Engine.PackageLock(repo.Name, image)()
	// Asked under the lock (Plan S ruling S81).
	if !s.IndexReady() {
		return 0, ErrIndexNotReady
	}
	g, n, _, err := ociFind(ctx, s.d.Index, repo.Name, unit)
	if err != nil {
		return 0, err
	}
	refused := func(reason string, err error, detail map[string]any) (int, error) {
		d := map[string]any{"reason": reason}
		for k, v := range detail {
			d[k] = v
		}
		s.auditRefused(ctx, c, audit.ActionDelete, repo.Name, unit, d)
		return 0, err
	}
	var changes []tagChange
	if tag != "" {
		changes = []tagChange{{name: tag, old: ociSHA256 + n.hex}}
	} else {
		if n.row.Hold != "" {
			return refused("held", &HeldError{Key: unit, Reason: n.row.Hold}, map[string]any{"hold_reason": n.row.Hold})
		}
		if len(n.parents) > 0 {
			return refused("referenced", &ReferencedError{Digest: ociSHA256 + n.hex, Index: ociSHA256 + n.parents[0]}, nil)
		}
		for _, t := range n.tags {
			changes = append(changes, tagChange{name: t.Name, old: t.Target})
		}
	}
	cctx := context.WithoutCancel(ctx)
	err = s.applyOCITagsLocked(cctx, c, repo, image, changes, func() error {
		_, err := s.auditTags(cctx, c, repo.Name, image, changes)
		return err
	})
	if err != nil {
		return 0, err
	}
	removed := map[string]bool{}
	for _, ch := range changes {
		removed[ch.name] = true
	}
	var left []index.Pointer
	for _, t := range n.tags {
		if !removed[t.Name] {
			left = append(left, t)
		}
	}
	n.tags = left
	// A tag unit's manifest goes as retention's would, once nothing keeps
	// it; a manifest named by its digest goes though it is a referrer whose
	// subject stays (Plan S ruling S93): its hold and the indexes that list
	// it were refused above.
	if tag != "" && (len(n.tags) > 0 || g.keptBy(n) != "") {
		return 0, nil
	}
	return s.deleteOCICascade(cctx, c, repo, g, n, audit.ActionDelete, store.TombstoneDelete)
}

// DeleteManifest deletes a manifest of an image of a hosted oci repo by its
// digest (Plan S ruling S14): a client's DELETE, at the delete level. Under
// the image's lock the manifest must be there (ErrNotFound: MANIFEST_UNKNOWN),
// unheld (a *HeldError), listed by no index of the image (a
// *ReferencedError) and pointed to by no tag immutable_tags covers (an
// *ImmutableTagError, Plan S ruling S27); then its tags go, each audited
// tag.delete, then it, audited delete, fail closed, with no tombstone. Its
// children and referrers stay, as distribution's do; retention takes them
// once nothing keeps them. It reads the index for the tags and the indexes
// (ErrIndexNotReady). Every refusal is audited.
func (s *Service) DeleteManifest(ctx context.Context, c authz.Caller, repo *config.Repo, image, digest string) error {
	if err := s.ociRepo(repo); err != nil {
		return err
	}
	name := clip(image+"@"+digest, maxRefusedName)
	refused := func(reason string, err error, detail map[string]any) error {
		d := map[string]any{"reason": reason}
		for k, v := range detail {
			d[k] = v
		}
		s.auditRefused(ctx, c, audit.ActionDelete, repo.Name, name, d)
		return err
	}
	if !validOCIImage(image) {
		return refused("invalid", fmt.Errorf("%w: %.300q", ErrOCIName, image), nil)
	}
	h, err := ParseOCIDigest(digest)
	if err != nil {
		return refused("invalid", err, nil)
	}
	if repo.ReadOnly {
		return refused("read_only", ErrReadOnly, nil)
	}
	defer s.d.Engine.PackageLock(repo.Name, image)()
	// Asked under the lock (Plan S ruling S81): a PUT that held it while this
	// waited, and whose index write failed, leaves a graph without its index
	// or its tag, from which a child of a stored index would go.
	if !s.IndexReady() {
		return ErrIndexNotReady
	}
	id := store.ID{Repo: repo.Name, Upstream: store.HostedUpstream, Key: OCIManifestKey(image, h)}
	m, undescribed, err := s.statDescribed(ctx, id)
	switch {
	case errors.Is(err, ErrUnreadable):
		return refused("unreadable", err, nil)
	case err != nil:
		return err
	}
	if m.Record != nil && m.Record.Hold != nil {
		return refused("held", &HeldError{Key: OCIDigestUnit(image, h), Reason: m.Record.Hold.Reason}, map[string]any{"hold_reason": m.Record.Hold.Reason})
	}
	graphs, err := ociGraphs(ctx, s.d.Index, repo.Name, image)
	if err != nil {
		return err
	}
	var tags []index.Pointer
	if g := graphs[image]; g != nil {
		if n := g.nodes[h]; n != nil {
			if len(n.parents) > 0 {
				return refused("referenced", &ReferencedError{Digest: digest, Index: ociSHA256 + n.parents[0]}, map[string]any{"index": ociSHA256 + n.parents[0]})
			}
			tags = n.tags
		}
	}
	changes := make([]tagChange, 0, len(tags))
	for _, t := range tags {
		if immutable(repo, t.Name) {
			return refused("immutable", &ImmutableTagError{Tag: t.Name}, map[string]any{"tag": t.Name})
		}
		changes = append(changes, tagChange{name: t.Name, old: t.Target})
	}
	// The immutable tags are read again from their records, the truth (Plan
	// S rulings S27, S81): one whose row the index lost still refuses.
	switch tag, err := s.immutableTagOf(ctx, repo, image, digest); {
	case err != nil:
		return refused("unreadable", err, nil)
	case tag != "":
		return refused("immutable", &ImmutableTagError{Tag: tag}, map[string]any{"tag": tag})
	}
	// Every check has passed: the tags and the manifest go whatever the
	// client does (Plan Q final review I1).
	cctx := context.WithoutCancel(ctx)
	if _, err := s.auditTags(cctx, c, repo.Name, image, changes); err != nil {
		return err
	}
	if err := s.applyTagsLocked(cctx, c, repo, store.RecordTags, image, changes); err != nil {
		return err
	}
	return s.deleteLocked(cctx, c, repo, unitObject{ID: id, Meta: m, Undescribed: undescribed}, audit.ActionDelete, store.TombstoneDelete)
}

// immutableTagOf returns a tag of an image that immutable_tags covers and
// whose record points to digest, read from records/, not the index (Plan S
// ruling S81), "" for none. A covered tag whose record cannot be read or
// decoded is ErrUnreadable: it may point there (fail closed).
func (s *Service) immutableTagOf(ctx context.Context, repo *config.Repo, image, digest string) (string, error) {
	if repo.ImmutableTags == nil {
		return "", nil
	}
	names, err := s.d.Store.PointerNames(ctx, repo.Name, store.RecordTags, image, maxOCIImageTags)
	if err != nil {
		return "", fmt.Errorf("hosted: %w", err)
	}
	sort.Strings(names)
	for _, name := range names {
		if !validOCITag(name) || !immutable(repo, name) {
			continue
		}
		key := store.PointerKey(repo.Name, store.RecordTags, image, name)
		doc, err := s.d.Store.GetRecord(ctx, key)
		switch {
		case errors.Is(err, store.ErrNotFound):
			continue
		case err != nil:
			return "", fmt.Errorf("%w: the record of the tag %s of %s: %w", ErrUnreadable, name, image, err)
		}
		p, err := store.DecodePointer(doc)
		if err != nil {
			return "", fmt.Errorf("%w: the record of the tag %s of %s does not decode: ask an admin (kissmirror admin reconcile)", ErrUnreadable, name, image)
		}
		if p.Target == digest {
			return name, nil
		}
	}
	return "", nil
}

// deleteOCIKey is Delete of a key of a hosted oci repo: a manifest's is
// DeleteManifest, a layer's is ErrOCIUnsupported, audited (Plan S ruling
// S14); retention deletes units, never keys.
func (s *Service) deleteOCIKey(ctx context.Context, c authz.Caller, repo *config.Repo, key, reason string) error {
	if reason != store.TombstoneDelete {
		return fmt.Errorf("%w: retention deletes oci units, not keys", ErrInvalid)
	}
	if image, h, ok := ociManifestOfKey(key); ok {
		return s.DeleteManifest(ctx, c, repo, image, ociSHA256+h)
	}
	if _, ok := store.IsBlobKey(key); ok {
		s.auditRefused(ctx, c, audit.ActionDelete, repo.Name, key, map[string]any{"reason": "layer"})
		return ErrOCIUnsupported
	}
	return fmt.Errorf("%w: %s", ErrNotFound, key)
}

// OCIReferrer is one referrer of a manifest (Plan S ruling S15): what the
// referrers API lists of it.
type OCIReferrer struct {
	Digest       string
	MediaType    string
	ArtifactType string
	Size         int64
	Annotations  map[string]string
}

// maxOCIReferrerRows bounds the manifests of an image the referrers API
// looks through (Plan S ruling S15): past it, ErrTooManyFiles, never an
// answer that silently misses a signature (Plan S ruling S100). A variable,
// so that a test can lower it.
var maxOCIReferrerRows = 10000

// maxOCIReferrersPage bounds one page of the referrers API (Plan S rulings
// S82, S100): the manifests' descriptors as the answer writes them, about
// 4 MiB, the largest manifest a client reads, so that a request holds at
// most that much; the rest is on the next page, which the answer's Link
// names.
const maxOCIReferrersPage = MaxOCIManifest

// Referrers returns a page of the manifests of an image whose subject is
// digest, ordered by digest, after the digest after ("" for the first page),
// those of artifactType only when it is not "" (Plan S rulings S15, S82),
// and next, the last digest of the page when more follow, "" otherwise. An
// image of more than maxOCIReferrerRows manifests is ErrTooManyFiles. Only
// the rows whose summary names the subject are read from the index, the
// others' summaries never leave it, and a page holds at most
// maxOCIReferrersPage bytes of descriptors. It answers ErrIndexNotReady
// while the index is being built or its hosted part is stale.
func (s *Service) Referrers(ctx context.Context, repo *config.Repo, image, digest, artifactType, after string) (refs []OCIReferrer, next string, err error) {
	if err := s.ociRepo(repo); err != nil {
		return nil, "", err
	}
	if !validOCIImage(image) {
		return nil, "", fmt.Errorf("%w: %.300q", ErrOCIName, image)
	}
	h, err := ParseOCIDigest(digest)
	if err != nil {
		return nil, "", err
	}
	afterKey := ""
	if after != "" {
		ah, err := ParseOCIDigest(after)
		if err != nil {
			return nil, "", err
		}
		afterKey = OCIManifestKey(image, ah)
	}
	if !s.IndexReady() {
		return nil, "", ErrIndexNotReady
	}
	prefix := ociManifests + image + ociSep
	rows, _, err := s.d.Index.HostedPackageSize(repo.Name, prefix)
	switch {
	case err != nil:
		return nil, "", fmt.Errorf("hosted: %w", err)
	case rows > maxOCIReferrerRows:
		return nil, "", fmt.Errorf("%w: %s holds more than %d manifests, too many to look through for referrers", ErrTooManyFiles, image, maxOCIReferrerRows)
	}
	// A summary is compact JSON: one that names the subject holds this.
	// So may an annotation's value, which decoding tells apart.
	needle := `"subject":"` + h + `"`
	size := 0
	for {
		if err := ctx.Err(); err != nil {
			return nil, "", err
		}
		page, err := s.d.Index.HostedRowsContaining(repo.Name, prefix, needle, afterKey, ociPage)
		if err != nil {
			return nil, "", fmt.Errorf("hosted: %w", err)
		}
		for _, row := range page {
			afterKey = row.Key
			sum, err := parseOCISummary(row.Summary)
			if err != nil || sum.Subject != h || artifactType != "" && sum.ArtifactType != artifactType {
				continue
			}
			_, rh, ok := ociManifestOfKey(row.Key)
			if !ok {
				continue
			}
			ref := OCIReferrer{Digest: ociSHA256 + rh, MediaType: sum.MediaType, ArtifactType: sum.ArtifactType,
				Size: row.Size, Annotations: sum.Annotations}
			n := ref.encodedSize()
			if size+n > maxOCIReferrersPage && len(refs) > 0 {
				return refs, refs[len(refs)-1].Digest, nil
			}
			size += n
			refs = append(refs, ref)
		}
		if len(page) < ociPage {
			return refs, "", nil
		}
	}
}

// encodedSize is about what a referrer's descriptor takes in the answer:
// its strings, its annotations and the JSON around them.
func (r OCIReferrer) encodedSize() int {
	n := 96 + len(r.Digest) + len(r.MediaType) + len(r.ArtifactType)
	for k, v := range r.Annotations {
		n += len(k) + len(v) + 6
	}
	return n
}

// OCIImages returns up to limit images of a hosted oci repo that hold a
// manifest, after the image after ("" for the first), in byte order: a
// page of what _catalog lists (Plan S rulings S16, S95), read in one query
// of the index's names, however many images the repo holds. It answers
// ErrIndexNotReady while the index is being built or its hosted part is
// stale.
func (s *Service) OCIImages(ctx context.Context, repo *config.Repo, after string, limit int) ([]string, error) {
	if err := s.ociRepo(repo); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !s.IndexReady() {
		return nil, ErrIndexNotReady
	}
	names, err := s.d.Index.HostedNames(repo.Name, ociManifests, after, limit)
	if err != nil {
		return nil, fmt.Errorf("hosted: %w", err)
	}
	out := names[:0]
	for _, name := range names {
		// A manifest row's name is its image (PublishManifest's record).
		if validOCIImage(name) {
			out = append(out, name)
		}
	}
	return out, nil
}

// OCIImageExists reports whether an image of a hosted oci repo holds a
// manifest: tags/list answers NAME_UNKNOWN for one that does not. It reads
// the index (ErrIndexNotReady).
func (s *Service) OCIImageExists(ctx context.Context, repo *config.Repo, image string) (bool, error) {
	if err := s.ociRepo(repo); err != nil {
		return false, err
	}
	if !validOCIImage(image) {
		return false, fmt.Errorf("%w: %.300q", ErrOCIName, image)
	}
	if !s.IndexReady() {
		return false, ErrIndexNotReady
	}
	prefix := ociManifests + image + ociSep
	rows, err := s.d.Index.HostedRowsBare(repo.Name, prefix, 1)
	if err != nil {
		return false, fmt.Errorf("hosted: %w", err)
	}
	return len(rows) == 1 && strings.HasPrefix(rows[0].Key, prefix), nil
}

// OCITags returns the tags of an image of a hosted oci repo in lexical
// (byte) order, what tags/list pages through (Plan S ruling S16), read from
// the index (ErrIndexNotReady while it cannot answer). It reads the index's
// pointers itself, not through Pointers, whose npm bound of 1,000 dist-tags
// is not an image's (Plan S ruling S84): an image holds at most
// maxOCIImageTags, and every one is listed.
func (s *Service) OCITags(ctx context.Context, repo *config.Repo, image string) ([]string, error) {
	if err := s.ociRepo(repo); err != nil {
		return nil, err
	}
	if !validOCIImage(image) {
		return nil, fmt.Errorf("%w: %.300q", ErrOCIName, image)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !s.IndexReady() {
		return nil, ErrIndexNotReady
	}
	ps, err := s.d.Index.Pointers(repo.Name, store.RecordTags, image)
	if err != nil {
		return nil, fmt.Errorf("hosted: %w", err)
	}
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = p.Name
	}
	return out, nil
}
