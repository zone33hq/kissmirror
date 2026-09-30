// Package npm is the npm format (npm spec): the registry read API that npm,
// yarn, pnpm and bun install through. A package's metadata document is a
// page of the engine, one per variant, rewritten so that its tarball URLs
// point at this mirror; a tarball is an immutable file, verified against
// the document's integrity. Audit and search are relayed to one upstream,
// never stored. Like every format it talks to the engine only (spec §12).
//
// What a large document costs in memory (review 1 C1, I3). Most documents
// are kilobytes; a few are tens of megabytes (@types/node's full document
// is 11 MB, typescript's 16 MB), and a CI fleet asks for them all at once.
// The stored page is on disk, and in memory only while the upstream sends
// it or while a render reads it. Its rendered copy, one per stored
// document whatever the host, prefix or number of clients, stays in the
// rendered-document cache, which holds at most renderedBytes (128 MiB) of
// copies; every answer is written from that copy, with the client's base
// put in on the way out, and costs no copy of its own. A render holds the
// stored bytes and the copy it builds, a little over two documents, once
// per document however many requests wait for it, and at most
// cap(renderSlots), four, renders of documents over largeDocument, 1 MiB,
// run at a time: four renders of typescript are about 140 MB for a
// second. The Go heap gives memory back to the system slowly: on a small
// machine, set GOMEMLIMIT a little under what the mirror may use
// (GOMEMLIMIT=700MiB on a 1 GiB machine, say), so that the collector works
// harder near the limit rather than the process growing past it.
package npm

import (
	"log/slog"
	"strings"
	"sync"

	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/format"
	"github.com/zone33hq/kissmirror/internal/metrics"
	"github.com/zone33hq/kissmirror/internal/semver"
	"github.com/zone33hq/kissmirror/internal/store"
)

// The keys of npm spec §7, per repo and upstream. Both documents and every
// tarball of a package live under <name>/-/, so that a package is one
// subtree of the store: "-" is not a name npm allows, so no other package's
// keys can ever start there.
const (
	sep          = "/-/"
	abbrevSuffix = sep + "abbrev"
	fullSuffix   = sep + "full"
)

// docKey is the store key of one variant of a package's document.
func docKey(name string, abbrev bool) string {
	if abbrev {
		return name + abbrevSuffix
	}
	return name + fullSuffix
}

// tarballKey is the store key of a tarball (npm spec §4.3).
func tarballKey(name, file string) string { return name + sep + file }

// validKey reports whether a key can be stored at all. An invalid key never
// reaches the store (spec §4.3).
func validKey(key string) bool { return store.ValidateKey(key) == nil }

// Sizes of the in-memory caches. A rendered document is the upstream's
// document with its tarball URLs rewritten: a few kilobytes for most
// packages and tens of megabytes for a few, so the rendered documents are
// bounded by bytes as well as by number. An origin is two short strings.
const (
	renderedDocs  = 256
	renderedBytes = 128 << 20
	originsMax    = 16384
)

// Format is the npm repository format.
type Format struct {
	deps   format.Deps
	events reporter // deduplicated: one line per misconfiguration, not per request
	// docs holds the rendered copy of each document (§4.2), one for every
	// client whatever its host (review 1 C1).
	docs *lru[renderKey, *rendered]
	// mu guards flights, the renders in progress, and rewrite, which the
	// tests replace.
	mu      sync.Mutex
	flights map[renderKey]*renderFlight
	rewrite rewriter
	// origins remembers which upstream's document listed a tarball, so that
	// a repo with several open upstreams serves a held tarball without
	// reading a document first (§4.3). Keyed by repo, name and file.
	origins *lru[string, string]
}

// New builds the format.
func New(d format.Deps) *Format {
	if d.Logger == nil {
		d.Logger = slog.New(slog.DiscardHandler)
	}
	// A typed nil in an interface is not nil: the ring is left out entirely
	// rather than wrapped, so that Add is never called on nothing.
	var events reporter
	if d.Events != nil {
		events = newOnceEvents(d.Events)
	}
	if d.Hosted != nil {
		// Where latest moves when the version it names goes (Plan R rulings
		// R9, R22, R25): the hosted package keeps no version order, and
		// npm's is node-semver's.
		d.Hosted.SetLatestOf(config.FormatNPM, semver.Latest)
	}
	return &Format{
		deps: d, events: events,
		docs:    newLRU[renderKey, *rendered](renderedDocs, renderedBytes, renderedSize),
		flights: map[renderKey]*renderFlight{}, rewrite: rewrite,
		origins: newLRU[string, string](originsMax, 0, nil),
	}
}

func (f *Format) Name() string { return config.FormatNPM }

// PackageName is the package a key belongs to (npm spec §7): the part before
// "/-/", scope included, when it is a package name. Both documents and every
// tarball of a package map to it, so that the index, the dashboard and a
// purge by package act on all of them at once.
func (f *Format) PackageName(key string) string {
	name, rest, ok := strings.Cut(key, sep)
	if !ok || !validName(name) {
		return ""
	}
	switch {
	case rest == "abbrev" || rest == "full":
		return name
	case !strings.Contains(rest, "/") && validFile(rest):
		return name
	}
	return ""
}

// reporter is where the format says what it will not serve: *metrics.Events,
// or the deduplicating wrapper the format puts in front of one.
type reporter interface {
	Add(metrics.Event)
}

// onceEvents raises each distinct event once per process. A document whose
// tarballs are on a host that is not allowed is one line for an operator,
// not one per request for as long as the misconfiguration lasts, and a
// package without hashes is named once (npm spec §4.4).
type onceEvents struct {
	to   reporter
	mu   sync.Mutex
	seen map[string]bool
}

func newOnceEvents(to reporter) *onceEvents {
	return &onceEvents{to: to, seen: map[string]bool{}}
}

func (o *onceEvents) Add(ev metrics.Event) {
	k := ev.Level + "\x00" + ev.Repo + "\x00" + ev.Upstream + "\x00" + ev.Message
	o.mu.Lock()
	first := !o.seen[k]
	// The map is bounded: an upstream that keeps inventing hosts or
	// packages is itself the problem, so the map is cleared rather than
	// allowed to grow without end, and says so again.
	if len(o.seen) > 1024 {
		clear(o.seen)
		first = true
	}
	o.seen[k] = true
	o.mu.Unlock()
	if first {
		o.to.Add(ev)
	}
}
