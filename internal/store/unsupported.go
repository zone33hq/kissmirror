//go:build !linux && !darwin

package store

import (
	"context"
	"errors"
	"os"
)

// The store relies on flock and statfs as Linux and macOS have them. On
// other systems the binary still builds, so that the commands which never
// open a data directory work, and opening one says why it cannot.
var errUnsupported = errors.New("kissmirror: the store supports Linux and macOS only")

func lockFile(string) (*os.File, error) { return nil, errUnsupported }

// DiskUsage is never reached: OpenFS fails before an FS exists.
func (s *FS) DiskUsage(context.Context) (Usage, error) { return Usage{}, errUnsupported }
