//go:build linux || darwin

package store

import (
	"fmt"
	"syscall"
)

// DiskUsage returns the bytes available to this process and the size of the
// filesystem that holds the data directory.
func (s *FS) DiskUsage() (free, total uint64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(s.root, &st); err != nil {
		return 0, 0, fmt.Errorf("store: statfs %s: %w", s.root, err)
	}
	blockSize := uint64(st.Bsize)
	return uint64(st.Bavail) * blockSize, uint64(st.Blocks) * blockSize, nil
}
