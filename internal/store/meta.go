package store

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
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
)

// Meta is the JSON sidecar of one object (spec §4.4). The path of an object
// is a hint; the sidecar is the truth.
type Meta struct {
	V            int    `json:"v"`
	Repo         string `json:"repo"`
	Upstream     string `json:"upstream"`
	Key          string `json:"key"`
	Kind         Kind   `json:"kind"`
	Name         string `json:"name"` // the package name; empty for raw
	URL          string `json:"url"`
	Size         int64  `json:"size"`
	SHA256       string `json:"sha256"`
	ContentType  string `json:"content_type"`
	ETag         string `json:"etag,omitempty"`          // the upstream's validator
	LastModified string `json:"last_modified,omitempty"` // the upstream's validator
	// FetchedAt is when the bytes were fetched. It keeps its nanoseconds,
	// because it is also the modification time of the object (the stamp
	// check of spec §4.5).
	FetchedAt time.Time `json:"fetched_at"`
	// CheckedAt is the last time the upstream confirmed the object.
	CheckedAt time.Time `json:"checked_at"`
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
	switch m.Kind {
	case KindPage, KindFile, KindMetadata, KindRaw:
	default:
		return fmt.Errorf("store: sidecar of %s: unknown kind %q", m.ID(), m.Kind)
	}
	if m.Size < 0 {
		return fmt.Errorf("store: sidecar of %s: negative size", m.ID())
	}
	if sum, err := hex.DecodeString(m.SHA256); err != nil || len(sum) != 32 {
		return fmt.Errorf("store: sidecar of %s: sha256 is not 64 hexadecimal digits", m.ID())
	}
	if m.FetchedAt.IsZero() {
		return fmt.Errorf("store: sidecar of %s: fetched_at is not set", m.ID())
	}
	return nil
}

// Encode validates the sidecar and returns its JSON form.
func (m *Meta) Encode() ([]byte, error) {
	if err := m.validate(); err != nil {
		return nil, err
	}
	c := *m
	c.FetchedAt = m.FetchedAt.UTC()
	c.CheckedAt = m.CheckedAt.UTC().Truncate(time.Second)
	b, err := json.MarshalIndent(&c, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// DecodeMeta parses and validates a sidecar. Unknown fields are accepted, so
// that a later version can add some.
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
