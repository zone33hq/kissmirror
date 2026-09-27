package store

import (
	"encoding/json"
	"fmt"
	"regexp"
	"time"
)

// MetaVersion is the version of the sidecar format.
const MetaVersion = 1

// Kind says what an object is.
type Kind string

const (
	KindPage     Kind = "page"     // a pypi project page, as received from the upstream
	KindFile     Kind = "file"     // a pypi distribution file
	KindMetadata Kind = "metadata" // PEP 658 metadata of a distribution file
	KindRaw      Kind = "raw"      // a file of a raw repo
	// Step 2 (OCI spec §6): a layer or config blob in the shared blobs/ tree,
	// referenced by this sidecar; an image manifest or index by digest; a
	// tag, the small pointer to a manifest digest.
	KindBlob     Kind = "blob"
	KindManifest Kind = "manifest"
	KindTag      Kind = "tag"
)

// kindRE is what a well-formed kind looks like. Decoding accepts any of
// them, not only the four constants above: a later version may add kinds,
// and an older binary must leave what it wrote alone rather than treat it
// as an unreadable sidecar and delete it.
var kindRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// sha256RE is 64 lower-case hexadecimal digits. The case is part of the
// format: the digest is served as the ETag of the object.
var sha256RE = regexp.MustCompile(`^[0-9a-f]{64}$`)

// platformRE is "<os>/<arch>[/<variant>]" (OCI spec §8), in the lower case
// every registry writes them in: linux/amd64, linux/arm64/v8, windows/amd64.
// The parts are bounded so that a hostile index cannot make the dashboard
// print a paragraph as a platform.
var platformRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,31}/[a-z0-9][a-z0-9._-]{0,31}(/[a-z0-9][a-z0-9._-]{0,31})?$`)

// Meta is the JSON sidecar of one object (spec §4.4). The path of an object
// is a hint; the sidecar is the truth.
//
// Fields: a sidecar rewritten by an older version (PutMeta, which encodes
// the Meta it decoded) loses the fields that version does not know, because
// they never reach the struct. A field that must survive such a rewrite
// needs a bump of MetaVersion, which makes the older version leave the
// sidecar alone instead.
type Meta struct {
	V        int    `json:"v"`
	Repo     string `json:"repo"`
	Upstream string `json:"upstream"`
	Key      string `json:"key"`
	Kind     Kind   `json:"kind"`
	Name     string `json:"name"` // the package name; empty for raw
	URL      string `json:"url"`
	Size     int64  `json:"size"`
	SHA256   string `json:"sha256"`
	// Verified is the algorithm the download was checked against, as the
	// format named it: sha256, sha512 or sha1 (npm spec §4.4), or the name
	// of a format's verifier, apk (apk spec §6). It is empty when the
	// format named no hash, and for an object that no file download
	// brought: a page, a tag and the manifest its lookup commits, a blob
	// reference linked to bytes another download verified. SHA256 is the
	// store's own digest whatever this says. An older version that rewrites
	// the sidecar drops the field, which only loses what it records.
	Verified    string `json:"verified,omitempty"`
	ContentType string `json:"content_type"`
	// Platform is "<os>/<arch>[/<variant>]" for an image manifest whose
	// platform is known from the index that named it (OCI spec §8); empty
	// otherwise, and for every other kind.
	Platform     string `json:"platform,omitempty"`
	ETag         string `json:"etag,omitempty"`          // the upstream's validator
	LastModified string `json:"last_modified,omitempty"` // the upstream's validator
	// FetchedAt is when the bytes were fetched. It keeps its nanoseconds,
	// because it is also the modification time of the object (the stamp
	// check of spec §4.5).
	FetchedAt time.Time `json:"fetched_at"`
	// CheckedAt is the last time the upstream confirmed the object.
	CheckedAt time.Time `json:"checked_at"`
	// Record is the publication record of a hosted object (hosted spec
	// §5.2), and nil for every other. It needs no bump of MetaVersion: the
	// data directory's format 4 is what keeps an older version, which would
	// drop it on a rewrite, from opening the directory at all.
	Record *Record `json:"record,omitempty"`
}

// ID returns the identifier the sidecar names.
func (m *Meta) ID() ID { return ID{Repo: m.Repo, Upstream: m.Upstream, Key: m.Key} }

func (m *Meta) validate() error {
	if m.V != MetaVersion {
		return fmt.Errorf("store: sidecar version %d is not supported (want %d)", m.V, MetaVersion)
	}
	if err := m.ID().Validate(); err != nil {
		return err
	}
	if !kindRE.MatchString(string(m.Kind)) {
		return fmt.Errorf("store: sidecar of %s: malformed kind %q", m.ID(), m.Kind)
	}
	if m.Size < 0 {
		return fmt.Errorf("store: sidecar of %s: negative size", m.ID())
	}
	if !sha256RE.MatchString(m.SHA256) {
		return fmt.Errorf("store: sidecar of %s: sha256 is not 64 lower-case hexadecimal digits", m.ID())
	}
	if m.FetchedAt.IsZero() {
		return fmt.Errorf("store: sidecar of %s: fetched_at is not set", m.ID())
	}
	// A blob reference is mapped to its bytes by its digest (FS.DataPath),
	// so a sidecar whose key names another digest would describe bytes it
	// does not name. It is not a sidecar this version can use, in either
	// direction.
	if m.Kind == KindBlob {
		if hex, ok := IsBlobKey(m.Key); !ok || hex != m.SHA256 {
			return fmt.Errorf("store: sidecar of %s: a blob's key must be blobs/sha256/<its sha256>", m.ID())
		}
	}
	if m.Platform != "" && !platformRE.MatchString(m.Platform) {
		return fmt.Errorf("store: sidecar of %s: malformed platform %.80q", m.ID(), m.Platform)
	}
	if m.Record != nil {
		if m.Upstream != HostedUpstream {
			return fmt.Errorf("store: sidecar of %s: only a hosted object has a record", m.ID())
		}
		if err := m.Record.validate(m.ID().String()); err != nil {
			return err
		}
	}
	return nil
}

// Encode validates the sidecar and returns its JSON form. Writing is strict
// where decoding is not: this version only ever writes a kind it knows.
func (m *Meta) Encode() ([]byte, error) {
	if err := m.validate(); err != nil {
		return nil, err
	}
	switch m.Kind {
	case KindPage, KindFile, KindMetadata, KindRaw, KindBlob, KindManifest, KindTag:
	default:
		return nil, fmt.Errorf("store: sidecar of %s: unknown kind %q", m.ID(), m.Kind)
	}
	if m.Platform != "" && m.Kind != KindManifest {
		return nil, fmt.Errorf("store: sidecar of %s: only a manifest has a platform", m.ID())
	}
	// Every hosted object says who published it (hosted spec §6.1): the
	// audit record is written before the commit, and the sidecar carries
	// the same facts beside the object.
	if m.Upstream == HostedUpstream {
		if m.Record == nil {
			return nil, fmt.Errorf("store: sidecar of %s: a hosted object needs a record", m.ID())
		}
		if err := m.Record.validateStrict(m.ID().String()); err != nil {
			return nil, err
		}
	}
	c := *m
	c.FetchedAt = m.FetchedAt.UTC()
	c.CheckedAt = m.CheckedAt.UTC().Truncate(time.Second)
	if m.Record != nil {
		c.Record = m.Record.normalise()
	}
	b, err := json.MarshalIndent(&c, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// DecodeMeta parses and validates a sidecar. Unknown fields and any
// well-formed kind are accepted, so that a later version can add some.
func DecodeMeta(b []byte) (*Meta, error) {
	var m Meta
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("store: sidecar: %w", err)
	}
	if err := m.validate(); err != nil {
		return nil, err
	}
	return &m, nil
}
