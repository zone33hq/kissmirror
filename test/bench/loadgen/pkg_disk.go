package main

import "fmt"

// freeSpaceMargin is the share of the estimate a generation wants free on
// top of it: the estimate leaves out directories and the filesystem's own
// overhead, and a disk filled to the last byte takes the next phase down.
const freeSpaceMargin = 0.10

// freeBytes reports the bytes an unprivileged writer has left on the
// filesystem holding dir, and false where the platform cannot say. It is a
// variable so that the tests can pretend a disk is full.
var freeBytes = statfsFree

// checkFreeSpace refuses a generation that would not fit: need, about what
// it writes (pkgProfile.footprint less what the set already holds), plus a
// tenth, against the tree's free space. A disk filled half-way through a
// set of wheels is an hour lost on a cloud bench; the refusal costs nothing.
func checkFreeSpace(tree, set string, need int64) error {
	if need <= 0 {
		return nil
	}
	free, ok := freeBytes(tree)
	if !ok {
		return nil
	}
	want := uint64(float64(need) * (1 + freeSpaceMargin))
	if free < want {
		return fmt.Errorf("loadgen: generating the %s set writes about %s into %s, and its filesystem has %s free "+
			"(a tenth more than the estimate is wanted): free space, or seed fewer copies (--working-set fit)",
			set, human(float64(need)), tree, human(float64(free)))
	}
	return nil
}
