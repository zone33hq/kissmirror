package config

import (
	"errors"
	"fmt"
)

// DefaultRPMIndexCache is rpm.index_cache when the file does not set it
// (rpm spec §5.2).
const DefaultRPMIndexCache = Size(64 << 20)

// RPM holds the format-wide settings of the rpm spec §5.2.
type RPM struct {
	// IndexCache bounds the parsed repomd.xml and primary.xml tables kept in
	// memory (rpm spec §4.4), counted as the bytes of their paths and
	// checksums: the process takes two to three times that.
	IndexCache Size `yaml:"index_cache"`
}

// rawRPM is the `rpm` block as written. The size is decoded as text and
// parsed in resolveRPM, so that a value that does not parse is refused with
// the key's name, which Size's own decoding cannot give.
type rawRPM struct {
	IndexCache string `yaml:"index_cache"`
}

// resolveRPM checks the `rpm` block (rpm spec §5.2). The built-in defaults
// set index_cache, so an empty value is one the user wrote.
func resolveRPM(raw rawRPM) (RPM, error) {
	size, err := ParseSize(raw.IndexCache)
	switch {
	case err != nil:
		return RPM{}, fmt.Errorf("rpm.index_cache: %w", err)
	case size <= 0:
		return RPM{}, errors.New("rpm.index_cache: must be positive (the memory kept for parsed repomd.xml and primary.xml tables, such as 64MiB)")
	}
	return RPM{IndexCache: size}, nil
}
