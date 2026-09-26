package main

import (
	"bytes"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
)

// The generator's side of the package formats: the files a format's
// generate writes, deterministic and skipped when already on disk.

// pkgGen writes a set's files into the tree. It is what a format's generate
// is given: random files of a size (tarballs, wheels, .debs) and documents
// built in memory, each skipped when it is already on disk as it would be
// written.
type pkgGen struct {
	tree string
	seed uint64
	// known are the random files the tree's manifest names, by File; byKey
	// the ones on disk by the key their content came from, which a copy
	// with the same key is hard-linked to.
	known map[string]pkgObject
	byKey map[string]pkgObject

	written, linked, skipped int
	writtenBytes             int64
	buf                      []byte
}

func newPkgGen(tree string, seed uint64, t *pkgTree) (*pkgGen, error) {
	if err := os.MkdirAll(tree, 0o755); err != nil {
		return nil, fmt.Errorf("loadgen: %w", err)
	}
	if err := removeStaleParts(tree); err != nil {
		return nil, err
	}
	g := &pkgGen{tree: tree, seed: seed, known: map[string]pkgObject{}, byKey: map[string]pkgObject{}, buf: make([]byte, 1<<20)}
	for _, o := range t.objectsOf("") {
		if o.Key != "" {
			g.known[o.File] = o
		}
	}
	return g, nil
}

// removeStaleParts deletes the temporary files an interrupted generation
// left anywhere in the tree: nothing else would remove them, and phases do
// not run at the same time on one tree.
func removeStaleParts(tree string) error {
	return filepath.WalkDir(tree, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return fmt.Errorf("loadgen: %w", err)
		}
		if !d.IsDir() && strings.HasSuffix(p, ".part") {
			if err := os.Remove(p); err != nil {
				return fmt.Errorf("loadgen: %w", err)
			}
		}
		return nil
	})
}

// newHash is a hash by the name a pkgObject's Hashes use.
func newHash(algo string) (hash.Hash, error) {
	switch algo {
	case "sha256":
		return sha256.New(), nil
	case "sha512":
		return sha512.New(), nil
	case "sha1":
		return sha1.New(), nil //nolint:gosec // see the import
	}
	return nil, fmt.Errorf("loadgen: no hash called %q", algo)
}

// random writes size bytes of deterministic pseudo-random data from key to
// rel, a slash path under the tree, and returns its object: the sha256
// Digest and, in Hashes, every other algorithm asked for. The bytes are a
// function of the generator's seed and the key, so a file the manifest
// already names under the same key, with the right size on disk, is the
// right file and is not written again. The data streams through the hashes
// into a temporary file that is renamed: a file never sits whole in memory,
// and an interrupted generation never leaves a short one.
//
// The key is a format's choice, and the formats leave the copy out of it
// (bench packages spec §6, review 1 I3): the copies of a set only need
// names and documents of their own, and a second file with a key already
// written is a hard link to the first. An overflow working set of pypi.json
// is then one torch wheel on the client's disk, not fifty-two; the mirror
// still stores one per package, since it keys by name.
func (g *pkgGen) random(rel, key string, size int64, algos ...string) (pkgObject, error) {
	key = fmt.Sprintf("%d/%s", g.seed, key)
	p := filepath.Join(g.tree, filepath.FromSlash(rel))
	onDisk := func(o pkgObject) bool {
		st, err := os.Stat(filepath.Join(g.tree, filepath.FromSlash(o.File)))
		return err == nil && st.Size() == o.Size
	}
	if o, ok := g.known[rel]; ok && o.Key == key && o.Size == size && hasAll(o.Hashes, algos) && onDisk(o) {
		g.skipped++
		g.byKey[key] = o
		return o, nil
	}
	if src, ok := g.byKey[key]; ok && src.Size == size && hasAll(src.Hashes, algos) && onDisk(src) {
		if err := g.link(src.File, p); err == nil {
			g.linked++
			o := src
			o.File = rel
			return o, nil
		}
		// A filesystem without hard links: the bytes are written again.
	}
	o, err := g.write(p, key, size, algos)
	if err != nil {
		return pkgObject{}, err
	}
	o.File = rel
	g.byKey[key] = o
	return o, nil
}

// link makes p a hard link to the tree's file src, through a temporary
// name, so that a failure leaves whatever p was.
func (g *pkgGen) link(src, p string) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	tmp := p + ".part"
	os.Remove(tmp)
	if err := os.Link(filepath.Join(g.tree, filepath.FromSlash(src)), tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, p); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// write streams the random bytes of key into p.
func (g *pkgGen) write(p, key string, size int64, algos []string) (pkgObject, error) {
	hashes := map[string]hash.Hash{"sha256": sha256.New()}
	for _, a := range algos {
		h, err := newHash(a)
		if err != nil {
			return pkgObject{}, err
		}
		hashes[a] = h
	}
	writers := []io.Writer{}
	for _, h := range hashes {
		writers = append(writers, h)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return pkgObject{}, fmt.Errorf("loadgen: %w", err)
	}
	tmp := p + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return pkgObject{}, fmt.Errorf("loadgen: %w", err)
	}
	w := io.MultiWriter(append(writers, f)...)
	rnd := rand.New(rand.NewPCG(g.seed, pathSeed(key)))
	for remaining := size; remaining > 0; {
		n := min(int64(len(g.buf)), remaining)
		fillRandom(g.buf[:n], rnd)
		if _, err := w.Write(g.buf[:n]); err != nil {
			f.Close()
			os.Remove(tmp)
			return pkgObject{}, fmt.Errorf("loadgen: %w", err)
		}
		remaining -= n
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return pkgObject{}, fmt.Errorf("loadgen: %w", err)
	}
	if err := os.Rename(tmp, p); err != nil {
		os.Remove(tmp)
		return pkgObject{}, fmt.Errorf("loadgen: %w", err)
	}
	g.written++
	g.writtenBytes += size
	o := pkgObject{Size: size, Digest: "sha256:" + hex.EncodeToString(hashes["sha256"].Sum(nil)), Key: key}
	for _, a := range algos {
		if o.Hashes == nil {
			o.Hashes = map[string]string{}
		}
		o.Hashes[a] = hex.EncodeToString(hashes[a].Sum(nil))
	}
	return o, nil
}

func hasAll(have map[string]string, algos []string) bool {
	for _, a := range algos {
		if have[a] == "" {
			return false
		}
	}
	return true
}

// document writes a document built in memory to rel, unless the file there
// already holds exactly these bytes, and returns its object.
func (g *pkgGen) document(rel string, b []byte) (pkgObject, error) {
	sum := sha256.Sum256(b)
	o := pkgObject{File: rel, Size: int64(len(b)), Digest: "sha256:" + hex.EncodeToString(sum[:])}
	p := filepath.Join(g.tree, filepath.FromSlash(rel))
	if st, err := os.Stat(p); err == nil && st.Size() == o.Size {
		if old, err := os.ReadFile(p); err == nil && bytes.Equal(old, b) {
			g.skipped++
			return o, nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return pkgObject{}, fmt.Errorf("loadgen: %w", err)
	}
	tmp := p + ".part"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		os.Remove(tmp)
		return pkgObject{}, fmt.Errorf("loadgen: %w", err)
	}
	if err := os.Rename(tmp, p); err != nil {
		os.Remove(tmp)
		return pkgObject{}, fmt.Errorf("loadgen: %w", err)
	}
	g.written++
	g.writtenBytes += o.Size
	return o, nil
}
