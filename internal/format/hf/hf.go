// Package hf is the Hugging Face Hub format (AI spec §5 to §10, as the
// survey's rulings U1 to U26 amend them): the read side of the Hub's API
// and of its resolve downloads, which huggingface_hub and everything built
// on it (transformers, datasets, the hf CLI, vLLM) reach through
// HF_ENDPOINT. What the mirror keeps:
//
//   - a ref per revision a client names, the Hub's own small answer
//     (id, commit, gated), revalidated after the upstream's ttl;
//   - an info per commit, fetched once with blobs=true, which gives every
//     file's path, size and hash, so that a HEAD, a file's hash and an
//     EntryNotFound need no upstream request (survey U1);
//   - the tree pages of a commit, immutable, with their next cursor;
//   - the files, by hash, shared by every repo, fork and commit.
//
// Nothing of Xet is spoken or passed on (§5.3): a client that finds no Xet
// signal downloads with one plain GET, through the mirror. Uploads answer
// 405. Like every format it talks to the engine only (spec §12).
//
// Plan U implements no air-gap code (survey U20): the keys only keep the
// companions of AI spec §7.1 derivable, a blob's commits through the infos
// that list it and a commit's refs by key prefix.
package hf

import (
	"log/slog"
	"net/http"
	"sync"

	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/format"
	"github.com/zone33hq/kissmirror/internal/guides"
	"github.com/zone33hq/kissmirror/internal/metrics"
)

// Format is the hf repository format.
type Format struct {
	deps   format.Deps
	log    *slog.Logger
	events reporter
	infos  *infoCache
	// unreadable remembers the Hub's answers the mirror could not read
	// (the review of Plan U, U-I3).
	unreadable *unreadables
	// refused counts the files refused by class (AI spec §8.2).
	refused *metrics.Counter
}

// New builds the format. Deps.Engine may be nil for a caller that only
// renders guides, such as `kissmirror client-config`; such a Format must
// never serve a request. Deps.Registry nil keeps the counter to the format
// (a caller that publishes no metrics).
func New(d format.Deps) *Format {
	log := d.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	var events reporter
	if d.Events != nil {
		events = newOnceEvents(d.Events)
	}
	reg := d.Registry
	if reg == nil {
		reg = metrics.NewRegistry()
	}
	return &Format{
		deps: d, log: log, events: events, infos: newInfoCache(), unreadable: newUnreadables(),
		refused: reg.Counter("kissmirror_hf_refused_total", "Files of a Hugging Face repo refused by their class (refuse:).", "repo", "class"),
	}
}

func (f *Format) Name() string { return config.FormatHF }

// PackageName is the Hub repo a key belongs to (AI spec §6.5).
func (f *Format) PackageName(key string) string { return packageName(key) }

// Handler serves one repo.
func (f *Format) Handler(repo *config.Repo) http.Handler {
	return &repoHandler{f: f, repo: repo, pol: newPolicy(repo), background: make(chan struct{}, backgroundFills)}
}

// Guides are the environments of AI spec §9.1.
func (f *Format) Guides() []guides.Template { return Templates() }

// reporter is where the format says what an operator must act on:
// *metrics.Events, or the deduplicating wrapper in front of one.
type reporter interface {
	Add(metrics.Event)
}

// onceEvents raises each distinct event once per process, as npm's does: a
// gated repo whose files the upstream token cannot read is one line for an
// operator, not one per request.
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
	// Bounded: the events name only repos the Hub knows, and a map that
	// fills is cleared, and says so again, rather than grown.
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
