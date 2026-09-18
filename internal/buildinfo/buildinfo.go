// Package buildinfo carries the version stamped at build time.
package buildinfo

// Version is set by the Makefile with -ldflags "-X …".
var Version = "dev"
