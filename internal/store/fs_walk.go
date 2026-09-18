package store

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// sidecarAt reads the sidecar at path and checks that it sits where its
// content says and that its object is complete. reason is empty for a
// healthy pair.
func (s *FS) sidecarAt(path string) (m *Meta, reason string) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, ReasonUnreadable
	}
	m, err = DecodeMeta(b)
	if err != nil || s.metaPath(m.ID()) != path {
		return nil, ReasonUnreadable
	}
	if s.checkObject(m.ID(), m) != nil {
		return nil, ReasonNoObject
	}
	return m, ""
}

// Walk calls fn for every complete, described object. Entries that vanish
// during the walk are skipped.
func (s *FS) Walk(ctx context.Context, fn func(*Meta) error) error {
	return filepath.WalkDir(s.meta, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if absent(err) {
				return nil
			}
			return fmt.Errorf("store: walk: %w", err)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".json") {
			return nil
		}
		if m, reason := s.sidecarAt(path); reason == "" {
			return fn(m)
		}
		return nil
	})
}

// Orphans calls fn for every file of meta/ and objects/ that is not part of
// a complete, described object and is older than olderThan.
func (s *FS) Orphans(ctx context.Context, olderThan time.Duration, fn func(Orphan) error) error {
	cutoff := time.Now().Add(-olderThan)
	visit := func(root string, check func(path string) string) error {
		return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				if absent(err) {
					return nil
				}
				return fmt.Errorf("store: orphans: %w", err)
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			info, err := d.Info()
			if err != nil || info.ModTime().After(cutoff) {
				return nil
			}
			if reason := check(path); reason != "" {
				return fn(Orphan{Path: path, Reason: reason})
			}
			return nil
		})
	}
	if err := visit(s.meta, func(path string) string {
		_, reason := s.sidecarAt(path)
		return reason
	}); err != nil {
		return err
	}
	return visit(s.objects, func(path string) string {
		rel, err := filepath.Rel(s.objects, path)
		if err != nil {
			return ReasonNoSidecar
		}
		parts := strings.SplitN(filepath.ToSlash(rel), "/", 3)
		if len(parts) < 3 {
			return ReasonNoSidecar
		}
		id := ID{Repo: parts[0], Upstream: parts[1], Key: parts[2]}
		if _, err := os.Lstat(s.metaPath(id)); err != nil {
			return ReasonNoSidecar
		}
		// A sidecar that does not describe this object is reported from the
		// meta tree; once it is gone, the object is reported here.
		return ""
	})
}

// RemoveOrphan removes a file that Orphans reported, and the directories
// that became empty. It refuses any path outside objects/ and meta/.
func (s *FS) RemoveOrphan(o Orphan) error {
	for _, root := range []string{s.objects, s.meta} {
		if strings.HasPrefix(o.Path, root+string(filepath.Separator)) && filepath.Clean(o.Path) == o.Path {
			if err := os.Remove(o.Path); err != nil && !absent(err) {
				return fmt.Errorf("store: remove orphan: %w", err)
			}
			s.prune(filepath.Dir(o.Path), root)
			return nil
		}
	}
	return fmt.Errorf("store: remove orphan: %s is outside the store", o.Path)
}
