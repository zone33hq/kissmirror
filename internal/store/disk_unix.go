//go:build linux || darwin

package store

import (
	"context"
	"fmt"
	"syscall"
)

// DiskUsage reports what the filesystem that holds the data directory has
// left: the bytes available to this process, its size, and the inodes,
// which a cache of many small files exhausts first.
func (s *FS) DiskUsage(ctx context.Context) (Usage, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(s.root, &st); err != nil {
		return Usage{}, fmt.Errorf("store: statfs %s: %w", s.root, err)
	}
	blockSize := uint64(st.Bsize)
	return Usage{
		FreeBytes:   uint64(st.Bavail) * blockSize,
		TotalBytes:  uint64(st.Blocks) * blockSize,
		FreeInodes:  uint64(st.Ffree),
		TotalInodes: uint64(st.Files),
	}, nil
}
