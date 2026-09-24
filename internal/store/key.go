// Package store holds the cached objects: natural paths, one JSON sidecar
// per object, and a commit protocol in which an object that exists is
// complete and described (spec §4). Image layers add one content-addressed
// tree, blobs/, in which a blob is stored once and each repo holds a
// reference sidecar to it (OCI spec §6.1).
package store

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// MaxSegment is the longest key segment, in bytes. It leaves room for
	// the ".json" of the sidecar under the 255-byte limit of file names.
	MaxSegment = 250
	// MaxKey is the longest key, in bytes.
	MaxKey = 2048
)

// ErrInvalidKey is wrapped by every validation error of an ID.
var ErrInvalidKey = errors.New("store: invalid key")

var (
	repoRE     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	upstreamRE = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*$`)
)

// ValidateRepo checks a repo name: lower-case letters, digits and '-'. The
// name "v2" is reserved, because a Docker client asks for /v2/ at the host
// root and a repo of that name would sit on the same path.
func ValidateRepo(name string) error {
	if name == "v2" {
		return fmt.Errorf("invalid repo name %q (reserved: Docker clients require /v2/ at the host root)", name)
	}
	if len(name) > MaxSegment || !repoRE.MatchString(name) {
		return fmt.Errorf("invalid repo name %q (lower-case letters, digits and '-', not starting with '-')", name)
	}
	return nil
}

// ValidateUpstream checks an upstream name: like a repo name, plus '.'.
func ValidateUpstream(name string) error {
	if len(name) > MaxSegment || !upstreamRE.MatchString(name) {
		return fmt.Errorf("invalid upstream name %q (lower-case letters, digits, '-' and '.', starting with a letter or digit)", name)
	}
	return nil
}

// ValidateKey checks a key: '/'-separated segments, each non-empty, at most
// MaxSegment bytes, not "." or "..", without control characters or
// backslashes; valid UTF-8 and at most MaxKey bytes overall.
func ValidateKey(key string) error {
	if key == "" || len(key) > MaxKey || !utf8.ValidString(key) {
		return fmt.Errorf("%w: %.80q", ErrInvalidKey, key)
	}
	for _, seg := range strings.Split(key, "/") {
		if seg == "" || seg == "." || seg == ".." || len(seg) > MaxSegment {
			return fmt.Errorf("%w: %.80q", ErrInvalidKey, key)
		}
		// Every Unicode control character, not only the C0 bytes: the C1
		// range is two UTF-8 bytes and just as invisible in a file name.
		for _, r := range seg {
			if unicode.IsControl(r) || r == '\\' {
				return fmt.Errorf("%w: %.80q", ErrInvalidKey, key)
			}
		}
	}
	return nil
}

// ID names one object.
type ID struct {
	Repo, Upstream, Key string
}

// Validate checks the three parts. Every error wraps ErrInvalidKey.
func (id ID) Validate() error {
	if err := ValidateRepo(id.Repo); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidKey, err)
	}
	if err := ValidateUpstream(id.Upstream); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidKey, err)
	}
	return ValidateKey(id.Key)
}

func (id ID) String() string { return id.Repo + "/" + id.Upstream + "/" + id.Key }
