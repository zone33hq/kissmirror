package hosted

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/authz"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/index"
	"github.com/zone33hq/kissmirror/internal/store"
)

// What a hosted format renders its pages from (Plan Q rulings Q12, Q20):
// the index rows of a project's files, and generations that say when a page
// must be rendered again. A page is cached under its generation, read before
// the rows: every change of a project bumps its generation after the change,
// under the package lock, so a page rendered from rows read before a change
// is cached under the generation before it, and the next request renders
// again.

// genBuckets is how many counters the project generations are spread over.
// A project's generation is the counter of its bucket: two projects that
// share one only render each other's pages again once in a while. The
// counters are fixed in number, so that no request, however many projects
// it names, grows them.
const genBuckets = 4096

// generations are the change counters of the hosted repos' pages.
type generations struct {
	// epoch is mixed into every generation, so that the counters of one
	// process, which start from zero, never repeat the values of another
	// (a client's ETag, a page cache that outlived a restart).
	epoch   uint64
	buckets [genBuckets]atomic.Uint64
	// repos counts every change of a configured hosted repo, for its root
	// listing; the map is built at New and only read after.
	repos map[string]*atomic.Uint64
	// resyncs counts the hosted resyncs that finished, which move every
	// generation as a rebuild does: a resync can add or remove rows of any
	// project (Plan Q final review I2).
	resyncs atomic.Uint64
}

// lastEpoch is the latest epoch handed out in this process: each service's
// is past the one before by at least 2^32, however fast they are built, so
// that the generations of two services never meet.
var lastEpoch atomic.Uint64

func newGenerations(cfg *config.Config) *generations {
	g := &generations{repos: map[string]*atomic.Uint64{}}
	for {
		last := lastEpoch.Load()
		e := uint64(time.Now().UnixNano())
		if e < last+1<<32 {
			e = last + 1<<32
		}
		if lastEpoch.CompareAndSwap(last, e) {
			g.epoch = e
			break
		}
	}
	for _, r := range cfg.Repos {
		if r.Hosted() {
			g.repos[r.Name] = new(atomic.Uint64)
		}
	}
	return g
}

func genBucket(repo, project string) int {
	h := fnv.New64a()
	h.Write([]byte(repo))
	h.Write([]byte{0})
	h.Write([]byte(project))
	return int(h.Sum64() % genBuckets)
}

// bump records a change of one package of a repo: its bucket and its repo.
func (g *generations) bump(repo, pkg string) {
	g.buckets[genBucket(repo, pkg)].Add(1)
	if c := g.repos[repo]; c != nil {
		c.Add(1)
	}
}

// Generation is the change counter of one project of a hosted repo, or of
// the repo as a whole when project is "" (Plan Q ruling Q12). Every publish,
// delete, retention delete, hold, release, yank and unyank of the project
// bumps both, under the project's package lock and after the change, as do
// reconcile's removals; every index rebuild that finishes moves them all,
// since it can add rows of any project (Plan Q ruling Q35). A page cached
// under the generation it read before the rows it was rendered from is
// current while the generation is the same. The values are opaque: equal
// means unchanged. Each part only grows, so their sum never comes back.
func (s *Service) Generation(repo, project string) uint64 {
	g := s.gens.epoch + s.d.Index.Builds() + s.gens.resyncs.Load()
	if project == "" {
		if c := s.gens.repos[repo]; c != nil {
			return g + c.Load()
		}
		return g
	}
	return g + s.gens.buckets[genBucket(repo, project)].Load()
}

// Rows returns the index rows of the files of one package of a hosted pypi
// or npm repo, ordered by key: what the package's page is rendered from
// (hosted spec §8.2, §8.3, Plan Q rulings Q12, Q20, Plan R ruling R5). A page
// is rendered from the index, never from the sidecars, whose format
// documents can be a megabyte each: the row carries the record's version,
// state and its reason, and summary. project is the key's package segment,
// normalised by the format: a PyPI project, or an npm name, a scope kept
// (@corp/lib). A package of more than 10,000 files is ErrTooManyFiles;
// ErrIndexNotReady while the index is being built or its hosted part is
// stale. Read the package's Generation first, and cache what is rendered
// under it.
//
// A row whose object was lost stays until reconcile reports it: its link
// then answers 404, as a proxy page's link to a file its upstream lost.
func (s *Service) Rows(ctx context.Context, repo, project string) ([]index.Row, error) {
	r, prefix, what, err := s.packageOfRows(ctx, repo, project)
	if err != nil {
		return nil, err
	}
	return packageRows(ctx, s.d.Index, r.Name, prefix, what, maxProjectFiles)
}

// packageOfRows checks a request for a package's rows: the repo, a hosted
// pypi or npm one, the package, and the index, which must be ready. It
// returns the repo, the package's key prefix and how an error names it.
func (s *Service) packageOfRows(ctx context.Context, repo, project string) (*config.Repo, string, string, error) {
	r := s.d.Config.Repo(repo)
	if err := s.hostedRepo(r); err != nil {
		return nil, "", "", err
	}
	if r.Format != config.FormatPyPI && r.Format != config.FormatNPM {
		return nil, "", "", fmt.Errorf("%w: %s is a %s repo, which has no packages", ErrInvalid, repo, r.Format)
	}
	prefix, ok := packagePrefix(r, project)
	if !ok {
		return nil, "", "", fmt.Errorf("%w: package %q", ErrInvalid, project)
	}
	if _, err := hostedID(repo, prefix+"x"); err != nil {
		return nil, "", "", fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if err := ctx.Err(); err != nil {
		return nil, "", "", err
	}
	if !s.IndexReady() {
		return nil, "", "", ErrIndexNotReady
	}
	what := "the package " + project
	if r.Format == config.FormatPyPI {
		what = "the project " + project
	}
	return r, prefix, what, nil
}

// BareRows is Rows without the summaries (Plan R ruling R34): each row's
// Summary is "{}" when it is a JSON object and "" otherwise. What compares a
// package's versions, sha256s and states with a client's (npm's _rev, its
// deprecations) reads it, so that a package's summaries, which may be 64 KiB
// each for npm, are never all held for it.
func (s *Service) BareRows(ctx context.Context, repo, project string) ([]index.Row, error) {
	r, prefix, what, err := s.packageOfRows(ctx, repo, project)
	if err != nil {
		return nil, err
	}
	var out []index.Row
	err = eachPackageRowBare(ctx, s.d.Index, r.Name, prefix, func(row index.Row) error {
		if len(out) == maxProjectFiles {
			return fmt.Errorf("%w: %s", ErrTooManyFiles, what)
		}
		out = append(out, row)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Record returns the sidecar of one hosted object, with its record: what a
// request for the one file that needs it reads, a pypi wheel's core
// metadata (Plan Q rulings Q11, Q20). It is ErrNotFound when nothing is
// stored there, or what is stored cannot be served (lost, or not matching
// its sidecar), and an *UnreadableError when the sidecar cannot be read.
func (s *Service) Record(ctx context.Context, repo, key string) (*store.Meta, error) {
	if err := s.hostedRepo(s.d.Config.Repo(repo)); err != nil {
		return nil, err
	}
	id, err := hostedID(repo, key)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	m, err := s.d.Store.Stat(ctx, id)
	switch {
	case err == nil:
		return m, nil
	case errors.Is(err, store.ErrUnreadable):
		return nil, &UnreadableError{Key: key}
	case errors.Is(err, store.ErrNotFound), errors.Is(err, store.ErrNotDescribed):
		return nil, fmt.Errorf("%w: %s", ErrNotFound, key)
	}
	return nil, fmt.Errorf("hosted: %w", err)
}

// The bounds of what RefuseUpload records: both come from the client.
const (
	maxRefusedName   = 256
	maxRefusedReason = 1024
)

// RefuseUpload records an upload that a format refused before it had a key
// to publish under (Plan Q ruling Q8): a malformed form, a missing field, a
// file name that is no distribution's. Every refusal of a caller that passed
// admission is audited (hosted spec §14): this one as a refused publish,
// best effort, and counted as refused. name is what the client called the
// file, if anything; name and reason are cut to bounded lengths, since the
// client wrote them. A repo that is not a configured hosted repo is not
// counted.
func (s *Service) RefuseUpload(ctx context.Context, c authz.Caller, repo, name, reason string) {
	if r := s.d.Config.Repo(repo); r != nil && r.Hosted() {
		s.uploads.Inc(repo, resultRefused)
	}
	s.auditRefused(ctx, c, audit.ActionPublish, repo, clip(name, maxRefusedName), map[string]any{"reason": clip(reason, maxRefusedReason)})
}

// RefuseRequest records a request of a hosted repo that a format refused
// for what the client sent before it asked this package for the change
// (Plan R, hosted spec §14: every refusal of an admitted caller is audited):
// npm's dist-tag name that is a semver range, a metadata PUT that does not
// parse, a _rev that is not the package's. It is audited as a refused
// action on key, best effort, with key and reason cut to bounded lengths as
// RefuseUpload's; an upload's refusal is RefuseUpload, which counts it too.
func (s *Service) RefuseRequest(ctx context.Context, c authz.Caller, repo, action, key, reason string) {
	s.auditRefused(ctx, c, action, repo, clip(key, maxRefusedName), map[string]any{"reason": clip(reason, maxRefusedReason)})
}

// FailedUpload counts an upload whose body could not be read before it had
// a key, a form that failed in its head, as failed in
// kissmirror_hosted_uploads_total (Plan Q final review M2): a body that
// fails later is counted by Publish. It is not audited, as no body that
// fails is: it is the client's connection, not a refusal.
func (s *Service) FailedUpload(repo string) {
	if r := s.d.Config.Repo(repo); r != nil && r.Hosted() {
		s.uploads.Inc(repo, resultFailed)
	}
}

// clip cuts s to at most n bytes of valid UTF-8, marking the cut.
func clip(s string, n int) string {
	s = strings.ToValidUTF8(s, "�")
	if len(s) <= n {
		return s
	}
	cut := n - len("…")
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}
