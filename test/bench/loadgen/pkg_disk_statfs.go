//go:build linux || darwin

package main

import "syscall"

// statfsFree is the free space of dir's filesystem, as df shows it
// available: the blocks an unprivileged writer may still use.
func statfsFree(dir string) (uint64, bool) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, false
	}
	return uint64(st.Bavail) * uint64(st.Bsize), true //nolint:unconvert // Bsize is int64 on linux, uint32 on darwin
}
