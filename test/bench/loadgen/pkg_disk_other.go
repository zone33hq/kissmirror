//go:build !linux && !darwin

package main

// statfsFree cannot say on this platform: the check is skipped.
func statfsFree(string) (uint64, bool) { return 0, false }
