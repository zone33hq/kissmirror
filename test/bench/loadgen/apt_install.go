package main

import (
	"context"
	"path"
	"strings"
)

// One apt install (bench packages spec §4.3, as ruled by the coordinator,
// K1), as a CI job's `apt-get update && apt-get install` does it in a fresh
// container: the suite's InRelease, then the Packages.gz its SHA256 table
// lists, by hash (the suite says Acquire-By-Hash: yes), then three .debs at
// the Filename the index gives. The update's two requests are measured with
// the install, in the metadata row: apt's figure is InRelease and index
// service under load (spec §6), next to .deb throughput in the file row.
//
// prepare is the same update, of every suite of the set, once per client at
// the start of each phase and unmeasured: the mirror stores a .deb it does
// not hold only once its suite's InRelease and index were served since it
// started (internal/format/apt/lookup.go, readable), and the cloud bench
// restarts the mirror between legs. A package asked for before that is
// proxied and not stored; hits need nothing.

func init() { registerPkgFormat(aptFormat{}) }

func (aptFormat) repoYAML(upstream string) string {
	return "format: apt\nupstreams:\n  - name: seed\n    url: \"" + upstream + "\"\n    ttl: 8760h\n"
}

// aptUpdate is apt-get update of one suite through the mirror: the
// InRelease, then the index by hash. Both must be the tree's bytes: the
// mirror serves a release file and an index as it stored them. The index's
// by-hash name is the manifest's, which is the one the InRelease lists
// (the generator writes it from the same digest), so the InRelease served,
// once it is the tree's, needs no parsing.
func aptUpdate(ctx context.Context, c *pkgClient, inRelease, index pkgObject) []pkgFetch {
	f, body := c.metadata(ctx, inRelease.Path, inRelease.Path, nil)
	verifyBody(&f, body, inRelease)
	if f.Err != nil {
		return []pkgFetch{f}
	}
	g, body := c.metadata(ctx, index.Path, index.Path, nil)
	verifyBody(&g, body, index)
	return []pkgFetch{f, g}
}

// aptSuiteUpdate is the pair of objects one suite's update fetches.
type aptSuiteUpdate struct{ inRelease, index pkgObject }

// aptUpdates finds, among a set's shared objects, each suite's InRelease
// and the index it is updated with: the object of the same suite that the
// mirror fetches by hash.
func aptUpdates(shared []pkgObject) []aptSuiteUpdate {
	var out []aptSuiteUpdate
	for _, in := range shared {
		if path.Base(in.Path) != "InRelease" {
			continue
		}
		dists := path.Dir(in.Path) + "/"
		for _, ix := range shared {
			if strings.HasPrefix(ix.Path, dists) && strings.Contains(ix.Path, "/by-hash/") {
				out = append(out, aptSuiteUpdate{in, ix})
				break
			}
		}
	}
	return out
}

// prepare updates every suite of the set, in order, and stops at the first
// failure.
func (aptFormat) metadataRow() string {
	return "the suite's InRelease, read whole from the store on every hit, and its Packages.gz by hash, " +
		"sent from the store with sendfile: an update, half the requests each"
}

func (aptFormat) prepare(ctx context.Context, c *pkgClient, shared []pkgObject) []pkgFetch {
	var out []pkgFetch
	for _, u := range aptUpdates(shared) {
		fs := aptUpdate(ctx, c, u.inRelease, u.index)
		out = append(out, fs...)
		if fetchesErr(fs) != nil {
			break
		}
	}
	return out
}

// install is the update of the package's suite (its Metadata: InRelease,
// then the index), then its three .debs, each checked for its length and,
// in seed and cold, its sha256.
func (aptFormat) install(ctx context.Context, c *pkgClient, p *pkgPackage) []pkgFetch {
	fs := aptUpdate(ctx, c, p.Metadata[0], p.Metadata[1])
	if fetchesErr(fs) != nil {
		return fs
	}
	for _, deb := range p.Files {
		f := c.file(ctx, deb.Path, deb)
		fs = append(fs, f)
		if f.Err != nil {
			break
		}
	}
	return fs
}
