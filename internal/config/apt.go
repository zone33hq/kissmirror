package config

import (
	"errors"
	"fmt"
)

// DefaultAPTIndexCache is apt.index_cache when the file does not set it
// (apt spec §5.2).
const DefaultAPTIndexCache = Size(64 << 20)

// APT holds the format-wide settings of the apt spec §5.2.
type APT struct {
	// IndexCache bounds the parsed Packages and Sources lookups kept in
	// memory (apt spec §4.4), counted as the bytes of their entries: the
	// process takes two to three times that.
	IndexCache Size `yaml:"index_cache"`
}

// rawAPT is the `apt` block as written. The size is decoded as text and
// parsed in resolveAPT, so that a value that does not parse is refused with
// the key's name, which Size's own decoding cannot give.
type rawAPT struct {
	IndexCache string `yaml:"index_cache"`
}

// resolveAPT checks the `apt` block (apt spec §5.2). The built-in defaults
// set index_cache, so an empty value is one the user wrote.
func resolveAPT(raw rawAPT) (APT, error) {
	size, err := ParseSize(raw.IndexCache)
	switch {
	case err != nil:
		return APT{}, fmt.Errorf("apt.index_cache: %w", err)
	case size <= 0:
		return APT{}, errors.New("apt.index_cache: must be positive (the memory kept for parsed Packages and Sources indexes, such as 64MiB)")
	}
	return APT{IndexCache: size}, nil
}

// checkAPTNames refuses names on an upstream of an apt repo (apt spec §5.3,
// as amended by Plan H). What pins would match is the suite, and a suite
// pinned to a private upstream would still share its package paths, its
// pool and its keys with the public archive of the same repo; one repo per
// archive says the same thing with nothing to get wrong. Several upstreams
// of one apt repo are an ordered failover.
func checkAPTNames(where, format string, names []string) error {
	if format == FormatAPT && len(names) > 0 {
		return fmt.Errorf("%s.names: apt repos take no names; give a private archive a repo of its own", where)
	}
	return nil
}
