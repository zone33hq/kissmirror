package config

import (
	"errors"
	"fmt"
)

// DefaultAPKIndexCache is apk.index_cache when the file does not set it
// (apk spec §5.2).
const DefaultAPKIndexCache = Size(64 << 20)

// APK holds the format-wide settings of the apk spec §5.2.
type APK struct {
	// IndexCache bounds the parsed APKINDEX tables kept in memory (apk spec
	// §4.4), counted as the bytes of their entries: the process takes two to
	// three times that.
	IndexCache Size `yaml:"index_cache"`
}

// rawAPK is the `apk` block as written. The size is decoded as text and
// parsed in resolveAPK, so that a value that does not parse is refused with
// the key's name, which Size's own decoding cannot give.
type rawAPK struct {
	IndexCache string `yaml:"index_cache"`
}

// resolveAPK checks the `apk` block (apk spec §5.2). The built-in defaults
// set index_cache, so an empty value is one the user wrote.
func resolveAPK(raw rawAPK) (APK, error) {
	size, err := ParseSize(raw.IndexCache)
	switch {
	case err != nil:
		return APK{}, fmt.Errorf("apk.index_cache: %w", err)
	case size <= 0:
		return APK{}, errors.New("apk.index_cache: must be positive (the memory kept for parsed APKINDEX tables, such as 64MiB)")
	}
	return APK{IndexCache: size}, nil
}
