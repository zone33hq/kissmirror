package npm

import (
	"net/url"
)

// The bounds of a document render (review 1 C1), declared beside the
// format so that its state can name them: the threshold over which a render
// takes a slot, the slots, the rewriter a render calls and the flight that
// concurrent requests for one document share. The render itself is in
// page.go.

// largeDocument is the stored size over which a render takes one of
// renderSlots (review 1 C1). Most documents are a few kilobytes and render
// in no time; a few, @types/node and typescript among them, are tens of
// megabytes. Tests lower it.
var largeDocument int64 = 1 << 20

// renderSlots bounds the renders of large documents in progress, across
// every repo of the process (review 1 C1). A render holds the stored
// document and the copy it makes, about two documents; four at a time is
// at most eight times the largest document in transit, whatever the
// clients do, and renders of distinct large documents at the same moment
// are rare: each document renders once, and is then served from the copy.
var renderSlots = make(chan struct{}, 4)

// rewriter is what renders a document: rewrite, or a test's stand-in.
type rewriter func(doc []byte, name string, docURL *url.URL, keep keepFunc) (*rendered, error)

// renderFlight is one render in progress, shared by every request that
// finds no copy of the same document meanwhile (review 1 C1): a fleet of CI
// runners asking for @types/node in the same second renders it once.
type renderFlight struct {
	done    chan struct{} // closed when v and err are set
	v       *rendered
	err     error
	waiters int // requests waiting for it, under Format.mu
}
