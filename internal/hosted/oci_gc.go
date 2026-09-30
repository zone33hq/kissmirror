package hosted

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/index"
	"github.com/zone33hq/kissmirror/internal/store"
)

// The blob collection of a hosted oci repo (Plan S ruling S6). A layer's
// reference is per repo, and nothing counts which manifests name it: in the
// nightly retention pass, every hosted oci repo, with rules or without, is
// marked and swept. The mark is every digest the record summary of a
// manifest of the repo in the store names as its config or a layer (Plan S
// ruling S80: the store, not the index); the sweep removes, without a
// tombstone, each layer the mark did not reach that was published, mounted
// or last used (Plan S ruling S33) more than OCIBlobGrace ago (a layer goes
// at the next nightly pass once unreferenced, a day after its upload at the
// earliest), and its bytes with its last reference in the store. Both run under the repo's
// collection lock, which a manifest PUT takes from its check that its
// layers are there to its commit, so that no manifest committed between
// the mark and the sweep names a layer the sweep removes. The retention.pass
// record of the repo names what the sweep is to remove before it does (the
// count, the bytes and the first 100 digests), fail closed: a record that
// cannot be written sweeps nothing.

// ociSweep is what a mark found to sweep.
type ociSweep struct {
	candidates []ociCandidate
	bytes      int64
}

type ociCandidate struct {
	hex  string
	size int64
}

// ociMark lists the layers of a hosted oci repo that no manifest of the
// store names and that are older than the grace, the repo's collection lock
// held. The mark is read from the manifests' records in the store, the
// truth, not from the index (Plan S ruling S80, review 1 C1): a row that
// never reached the index (a crash between the commit and the upsert, a
// power loss that rolled the index back, an index restored from an older
// backup) must not cost a stored manifest its layers, which only the weekly
// reconcile would otherwise notice. What ociMarked cannot judge stops it:
// nothing is swept. It does not run while the hosted index is not ready:
// the candidates are read from it, and a resync that is owed may be putting
// rows back.
func (s *Service) ociMark(ctx context.Context, repo *config.Repo) (*ociSweep, error) {
	if !s.IndexReady() {
		return nil, ErrIndexNotReady
	}
	marked, err := s.ociMarked(ctx, repo.Name, 0)
	if err != nil {
		return nil, fmt.Errorf("hosted: the layers of %s cannot be collected: %w", repo.Name, err)
	}
	cutoff := s.now().Add(-OCIBlobGrace)
	sw := &ociSweep{}
	err = eachRowPaged(ctx, s.d.Index.HostedRowsBare, repo.Name, ociBlobs, unitPage, func(row index.Row) error {
		h, ok := store.IsBlobKey(row.Key)
		if !ok || marked[h] {
			return nil
		}
		at := row.PublishedAt
		if at.IsZero() {
			at = row.FetchedAt
		}
		// A layer a client was told is there (a HEAD, a GET, the same bytes
		// uploaded or mounted again: TouchOCIBlob) is as good as a new one
		// (Plan S ruling S33): the push that asked goes on to send its
		// manifest, which must find it.
		if row.LastAccess.After(at) {
			at = row.LastAccess
		}
		if at.After(cutoff) {
			return nil
		}
		sw.candidates = append(sw.candidates, ociCandidate{hex: h, size: row.Size})
		sw.bytes += row.Size
		return nil
	})
	if err != nil {
		return nil, err
	}
	return sw, nil
}

// OCIMarkedLayers is ociMarked over every hosted oci repo of the
// configuration, each hex with the first repo, in the configuration's order,
// whose manifests name it: what reconcile keeps of the blobs no sidecar
// references (Plan S final review I1). The first repo it cannot judge stops
// it, the error naming the repo and the key.
func (s *Service) OCIMarkedLayers(ctx context.Context, settle time.Duration) (map[string]string, error) {
	out := map[string]string{}
	for _, repo := range s.d.Config.Repos {
		if !repo.Hosted() || repo.Format != config.FormatOCI {
			continue
		}
		marked, err := s.ociMarked(ctx, repo.Name, settle)
		if err != nil {
			return nil, fmt.Errorf("hosted: the layers the manifests of %s name cannot be told: %w", repo.Name, err)
		}
		for h := range marked {
			if _, ok := out[h]; !ok {
				out[h] = repo.Name
			}
		}
	}
	return out, nil
}

// ociMarked is the hex of every config and layer the manifest records of a
// hosted oci repo in the store name. It fails closed, the error naming the
// key, on what it cannot judge: a record it cannot read, a sidecar under
// manifests/ whose key is not a manifest's (Plan S final review T6-61),
// which would otherwise be passed over with the layers it names, a
// manifest without its record or its summary, and a manifest whose bytes
// stand under objects/ while its sidecar is lost (Plan S final review I2):
// the layers it names cannot be read from a record, and reconcile judges
// it first. A file under manifests/ modified less than settle ago is not
// judged: a commit in progress writes its bytes before its sidecar, which
// the collection, holding the lock every manifest PUT takes, never meets,
// and reconcile, which holds no lock, may.
func (s *Service) ociMarked(ctx context.Context, repo string, settle time.Duration) (map[string]bool, error) {
	marked := map[string]bool{}
	described := map[string]bool{}
	err := s.d.Store.WalkHostedSidecars(ctx, repo, strings.TrimSuffix(ociManifests, "/"), func(m *store.Meta) error {
		if _, _, ok := ociManifestOfKey(m.Key); !ok {
			return fmt.Errorf("%s: a sidecar under manifests/ whose key is not a manifest's", m.Key)
		}
		if m.Record == nil {
			return fmt.Errorf("%s: a manifest without its record", m.Key)
		}
		// Only the digests are decoded: a summary's annotations and its
		// children are not the mark's.
		var sum struct {
			Blobs []string `json:"blobs"`
		}
		if len(m.Record.Summary) == 0 {
			return fmt.Errorf("%s: a manifest without its summary", m.Key)
		}
		if err := json.Unmarshal(m.Record.Summary, &sum); err != nil {
			return fmt.Errorf("%s: a manifest's summary: %w", m.Key, err)
		}
		for _, b := range sum.Blobs {
			marked[b] = true
		}
		described[m.Key] = true
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = s.d.Store.WalkHostedObjects(ctx, repo, strings.TrimSuffix(ociManifests, "/"), func(key string, mod time.Time) error {
		if described[key] || settle > 0 && time.Since(mod) < settle {
			return nil
		}
		// Looked at again: a manifest committed since its directory was
		// walked has its sidecar now, and one deleted since has neither.
		id := store.ID{Repo: repo, Upstream: store.HostedUpstream, Key: key}
		switch _, err := s.d.Store.Sidecar(ctx, id); {
		case err == nil:
			return nil
		case !errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrUnreadable):
			return fmt.Errorf("%s: %w", key, err)
		}
		if there, err := s.d.Store.HasObject(ctx, id); err != nil {
			return fmt.Errorf("%s: %w", key, err)
		} else if !there {
			return nil
		}
		return fmt.Errorf("%s: a manifest whose sidecar is lost; reconcile reports it, and its sidecar must be restored from a backup", key)
	})
	if err != nil {
		return nil, err
	}
	return marked, nil
}

// digests are the first maxListedKeys candidates, as the record names them.
func (sw *ociSweep) digests() []string {
	var out []string
	for _, c := range sw.candidates {
		if len(out) == maxListedKeys {
			break
		}
		out = append(out, ociSHA256+c.hex)
	}
	return out
}

// ociSweepLocked removes the marked candidates, the collection lock held,
// each under its layer's package lock and looked at again there: gone,
// unreadable, published again since the mark (a restore) or held is passed
// over. It returns how many went and their bytes.
func (s *Service) ociSweepLocked(ctx context.Context, repo *config.Repo, sw *ociSweep) (int, int64) {
	cctx := context.WithoutCancel(ctx)
	cutoff := s.now().Add(-OCIBlobGrace)
	n, bytes, failed := 0, int64(0), 0
	for _, cand := range sw.candidates {
		if ctx.Err() != nil {
			break // the rest waits for the next pass
		}
		key := OCIBlobKey(cand.hex)
		pkg := PackageOf(repo, key)
		id := store.ID{Repo: repo.Name, Upstream: store.HostedUpstream, Key: key}
		func() {
			defer s.d.Engine.PackageLock(repo.Name, pkg)()
			m, err := s.d.Store.Sidecar(cctx, id)
			if errors.Is(err, store.ErrUnreadable) {
				// Asked first: ErrUnreadable wraps ErrNotFound, and a
				// sidecar that is there and cannot be read (garbled, or
				// written by a later version) is no reference that went
				// (Plan S ruling S106, re-review 1 M-new-1). Passed over,
				// as everything the collection cannot read; reconcile
				// reports it.
				s.log.Warn("the blob collection passed over a layer whose sidecar cannot be read", "repo", repo.Name, "key", key, "err", err)
				return
			}
			if errors.Is(err, store.ErrNotFound) {
				// A collection a kill cut short (Plan S lane E): the
				// reference went, and its bytes, its row or both stayed,
				// since the store removes the reference, then the bytes
				// nothing else references, and the engine the row. Nothing
				// can have published it again since the mark: that takes
				// this lock and writes the reference first. The rest goes.
				if err := s.d.Engine.DeleteHosted(cctx, id); err != nil {
					failed++
					s.log.Warn("the blob collection could not finish removing a layer", "repo", repo.Name, "key", key, "err", err)
					return
				}
				s.gens.bump(repo.Name, pkg)
				n++
				bytes += cand.size
				return
			}
			if err != nil || m.Record == nil || m.Record.Hold != nil || m.Record.PublishedAt.After(cutoff) {
				return
			}
			// Used since the mark (Plan S ruling S33): the access stamps not
			// yet written to the index, then the index's.
			if s.d.Engine.Stamps().Peek(id).After(cutoff) {
				return
			}
			if row, ok, err := s.d.Index.Get(repo.Name, store.HostedUpstream, key); err != nil || ok && row.LastAccess.After(cutoff) {
				return
			}
			if err := s.d.Engine.DeleteHosted(cctx, id); err != nil {
				failed++
				s.log.Warn("the blob collection could not remove a layer", "repo", repo.Name, "key", key, "err", err)
				return
			}
			s.gens.bump(repo.Name, pkg)
			n++
			bytes += m.Size
		}()
	}
	if failed > 0 {
		s.log.Warn("the blob collection left layers it could not remove; the next pass tries again", "repo", repo.Name, "failed", failed)
	}
	return n, bytes
}
