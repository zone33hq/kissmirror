package store

import (
	"encoding/json"
	"fmt"
	"regexp"
	"time"
	"unicode/utf8"
)

// Record is what the sidecar of a hosted object says about its publication
// (hosted spec §5.2): who published it and when, its state, its hold, and the
// format's own data. Only a sidecar of HostedUpstream carries one, and every
// such sidecar this version writes does.
type Record struct {
	// Package and Version are the normalised name and the version; for raw,
	// the directory and nothing.
	Package     string    `json:"package,omitempty"`
	Version     string    `json:"version,omitempty"`
	PublishedAt time.Time `json:"published_at"`
	PublishedBy Publisher `json:"published_by"`
	// State is empty, StateYanked (PyPI) or StateDeprecated (npm), with why,
	// when and by whom it was last set.
	State       string    `json:"state,omitempty"`
	StateReason string    `json:"state_reason,omitempty"`
	StateAt     time.Time `json:"state_at,omitzero"`
	StateBy     string    `json:"state_by,omitempty"`
	// Hold exempts the object's unit from every retention rule (hosted spec
	// §9.5); nil when there is none.
	Hold *Hold `json:"hold,omitempty"`
	// Format is the format's own data: PyPI core metadata, npm's version
	// manifest, OCI's media type, config digest, platform and subject.
	Format json.RawMessage `json:"format,omitempty"`
}

// Publisher is who made a change: the actor, the public id of the token it
// used, and the client address (hosted spec §7.3).
type Publisher struct {
	Actor string `json:"actor"`
	Token string `json:"token,omitempty"`
	IP    string `json:"ip,omitempty"`
}

// Hold is a retention hold (hosted spec §9.5).
type Hold struct {
	By     string    `json:"by"`
	At     time.Time `json:"at"`
	Reason string    `json:"reason"`
}

// The states of a Record.
const (
	StateYanked     = "yanked"
	StateDeprecated = "deprecated"
)

// Bounds of the text a record carries. They keep a record small enough to be
// read whole and printed on a page: a record is written from what a client
// sent (a version, a reason), which is as hostile as upstream data.
const (
	maxRecordName   = 256  // actor, token, address, version, state_by, hold by
	maxRecordReason = 1024 // state_reason, hold reason
	// MaxRecordFormat is the largest format document a record carries: npm's
	// version manifest and PyPI's core metadata fit well within it.
	MaxRecordFormat = 256 << 10
)

// stateRE is what a well-formed state looks like. Decoding accepts any of
// them, like kinds: a later version may add a state, and this one must leave
// such a sidecar alone rather than find it unreadable.
var stateRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// text checks one field of a record: valid UTF-8, no longer than max bytes.
func text(where, field, s string, max int) error {
	if len(s) > max || !utf8.ValidString(s) {
		return fmt.Errorf("store: sidecar of %s: record %s is longer than %d bytes or not UTF-8", where, field, max)
	}
	return nil
}

// validate checks a record as decoding accepts it. Encode adds strict checks.
func (r *Record) validate(where string) error {
	if r.PublishedAt.IsZero() {
		return fmt.Errorf("store: sidecar of %s: record published_at is not set", where)
	}
	if r.PublishedBy.Actor == "" {
		return fmt.Errorf("store: sidecar of %s: record published_by has no actor", where)
	}
	if r.State != "" && !stateRE.MatchString(r.State) {
		return fmt.Errorf("store: sidecar of %s: record state %.40q is malformed", where, r.State)
	}
	for _, f := range []struct {
		name, v string
		max     int
	}{
		{"package", r.Package, MaxKey},
		{"version", r.Version, maxRecordName},
		{"published_by.actor", r.PublishedBy.Actor, maxRecordName},
		{"published_by.token", r.PublishedBy.Token, maxRecordName},
		{"published_by.ip", r.PublishedBy.IP, maxRecordName},
		{"state_reason", r.StateReason, maxRecordReason},
		{"state_by", r.StateBy, maxRecordName},
	} {
		if err := text(where, f.name, f.v, f.max); err != nil {
			return err
		}
	}
	if h := r.Hold; h != nil {
		if h.By == "" || h.At.IsZero() || h.Reason == "" {
			return fmt.Errorf("store: sidecar of %s: record hold needs by, at and reason", where)
		}
		if err := text(where, "hold.by", h.By, maxRecordName); err != nil {
			return err
		}
		if err := text(where, "hold.reason", h.Reason, maxRecordReason); err != nil {
			return err
		}
	}
	if len(r.Format) > MaxRecordFormat {
		return fmt.Errorf("store: sidecar of %s: record format is larger than %d bytes", where, MaxRecordFormat)
	}
	return nil
}

// validateStrict is what Encode adds: this version writes only the states it
// knows, and a state's reason, time and author only with a state.
func (r *Record) validateStrict(where string) error {
	switch r.State {
	case "":
		if r.StateReason != "" || r.StateBy != "" {
			return fmt.Errorf("store: sidecar of %s: record state_reason and state_by need a state", where)
		}
	case StateYanked, StateDeprecated:
	default:
		return fmt.Errorf("store: sidecar of %s: unknown record state %q", where, r.State)
	}
	if len(r.Format) > 0 && !json.Valid(r.Format) {
		return fmt.Errorf("store: sidecar of %s: record format is not JSON", where)
	}
	return nil
}

// normalise puts a record's times in UTC, which is how every sidecar keeps
// them.
func (r *Record) normalise() *Record {
	c := *r
	c.PublishedAt = r.PublishedAt.UTC()
	if !r.StateAt.IsZero() {
		c.StateAt = r.StateAt.UTC()
	}
	if r.Hold != nil {
		h := *r.Hold
		h.At = h.At.UTC()
		c.Hold = &h
	}
	return &c
}
