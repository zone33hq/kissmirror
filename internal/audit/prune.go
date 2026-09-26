package audit

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// Prune deletes the daily files older than KeepDays (spec §8.4): the nightly
// workers call it. The deletion is audited first, as audit.prune by system,
// with each file's name, last seq and the hash of its last line, so that the
// chain goes on from a recorded hash (Verify's anchor). The record comes
// before the deletion because a deletion cannot be undone: a prune that
// cannot be audited deletes nothing. A file that then cannot be deleted
// stays, and the next night's prune records it again.
func (l *Log) Prune(now time.Time) error {
	if l.o.KeepDays <= 0 {
		return nil
	}
	cutoff := now.UTC().AddDate(0, 0, -l.o.KeepDays).Format(dayLayout)
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return ErrClosed
	}
	days, err := listDays(l.dir)
	if err != nil {
		return err
	}
	var files []any
	var paths []string
	for _, day := range days {
		// The open file is today's, never older than a day of keeping.
		if day >= cutoff || day == l.day {
			continue
		}
		path := filepath.Join(l.dir, day+fileExt)
		line, err := lastLine(path, false)
		if err != nil {
			return err
		}
		entry := map[string]any{"file": day + fileExt}
		if line != nil {
			var r Record
			if json.Unmarshal(line, &r) == nil {
				entry["last_seq"] = r.Seq
			}
			entry["last_hash"] = hashLine(line)
		}
		files = append(files, entry)
		paths = append(paths, path)
	}
	if len(paths) == 0 {
		return nil
	}
	r := Record{Actor: "system", ActorKind: "system", Via: ViaSystem, Action: ActionAuditPrune, Result: ResultOK,
		Detail: map[string]any{"files": files, "keep_days": l.o.KeepDays}}
	now = l.o.Now().UTC()
	l.flushDue(now, false)
	if err := l.append(r, now); err != nil {
		return err
	}
	var errs []error
	for _, p := range paths {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	if err := syncDir(l.dir); err != nil {
		errs = append(errs, err)
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("audit: prune: %w", err)
	}
	return nil
}
