package audit

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// MaxPage is the most records one Read returns (spec §8.5).
const MaxPage = 100

// Query selects records. Every field is optional. Action matches exactly, or
// as a prefix when it ends with '.' ("token." is every token action). Since
// is inclusive and Until exclusive. Cursor is the next value of the previous
// page. Limit is at most MaxPage; 0 is MaxPage.
type Query struct {
	Actor, Action, Result string
	Since, Until          time.Time
	Cursor                string
	Limit                 int
}

func (q Query) match(r Record) bool {
	switch {
	case q.Actor != "" && r.Actor != q.Actor,
		q.Result != "" && r.Result != q.Result,
		!q.Since.IsZero() && r.TS.Before(q.Since),
		!q.Until.IsZero() && !r.TS.Before(q.Until):
		return false
	case q.Action == "":
		return true
	case strings.HasSuffix(q.Action, "."):
		return strings.HasPrefix(r.Action, q.Action)
	}
	return r.Action == q.Action
}

// Read returns the records that match, newest first, and the cursor of the
// next page, "" when there is none. The UI's Audit page, `kissmirror audit`
// and the MCP audit tool all read through it (§8.5).
func (l *Log) Read(ctx context.Context, q Query) ([]Record, string, error) {
	return ReadDir(ctx, l.dir, q)
}

// ReadDir is Read on a directory, without a Log: the files are only ever
// appended to, so a reader needs no lock. A line being written, not yet
// whole, is not read; a line that is not a record is skipped (Verify is what
// reports it).
func ReadDir(ctx context.Context, dir string, q Query) ([]Record, string, error) {
	if q.Limit <= 0 || q.Limit > MaxPage {
		q.Limit = MaxPage
	}
	var before uint64
	if q.Cursor != "" {
		n, err := strconv.ParseUint(q.Cursor, 10, 64)
		if err != nil || n == 0 {
			return nil, "", fmt.Errorf("audit: %.40q is not a cursor of this log", q.Cursor)
		}
		before = n
	}
	days, err := listDays(dir)
	if err != nil {
		return nil, "", err
	}
	var out []Record
	keep := func(r Record) bool { return (before == 0 || r.Seq < before) && q.match(r) }
	for _, day := range slices.Backward(days) {
		if skipDay(day, q.Since, q.Until) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, "", err
		}
		// One more than the page says whether there is a next one.
		recs, err := readDay(filepath.Join(dir, day+fileExt), keep, q.Limit+1-len(out))
		if err != nil {
			return nil, "", err
		}
		for _, r := range slices.Backward(recs) {
			if len(out) == q.Limit {
				return out, strconv.FormatUint(out[len(out)-1].Seq, 10), nil
			}
			out = append(out, r)
		}
	}
	return out, "", nil
}

// skipDay reports whether a day's file cannot hold a record of the window.
func skipDay(day string, since, until time.Time) bool {
	start, err := time.Parse(dayLayout, day)
	if err != nil {
		return true
	}
	end := start.Add(24 * time.Hour)
	return !since.IsZero() && !end.After(since) || !until.IsZero() && !start.Before(until)
}

// readDay reads a file's records that keep accepts, and returns the newest
// max of them, oldest first. The file is streamed, never held whole, and
// only max records are: a day of a hundred thousand failures costs a read of
// the file and a page of memory (fix wave M5).
func readDay(path string, keep func(Record) bool, max int) ([]Record, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("audit: %w", err)
	}
	defer f.Close()
	// A ring of the last max records kept.
	ring := make([]Record, 0, max)
	next := 0
	err = eachLine(f, func(line []byte, _ int) error {
		var r Record
		if json.Unmarshal(line, &r) != nil || !keep(r) {
			return nil
		}
		if len(ring) < max {
			ring = append(ring, r)
			return nil
		}
		ring[next] = r
		next = (next + 1) % max
		return nil
	})
	return append(ring[next:], ring[:next]...), err
}

// maxLine bounds a line the reader holds: a record is a few hundred bytes,
// an audit.prune naming a year of files some tens of kilobytes. A longer
// line is not one this log wrote; it is handed on as nil, which is not a
// record, without ever being held whole.
const maxLine = 1 << 20

// eachLine calls fn with every whole line, without its newline, numbered
// from 1; a line longer than maxLine is nil. A last piece without a newline
// is not a line.
func eachLine(r io.Reader, fn func(line []byte, n int) error) error {
	br := bufio.NewReaderSize(r, 64<<10)
	var line []byte
	long := false
	for n := 1; ; {
		chunk, err := br.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			if !long {
				line = append(line, chunk...)
				if len(line) > maxLine {
					line, long = line[:0], true
				}
			}
			continue
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("audit: %w", err)
		}
		var whole []byte
		if !long {
			line = append(line, chunk...)
			whole = bytes.TrimSuffix(line, []byte("\n"))
			if len(whole) > maxLine {
				whole = nil
			}
		}
		if err := fn(whole, n); err != nil {
			return err
		}
		line, long = line[:0], false
		n++
	}
}

// Problem is the first place the chain does not hold.
type Problem struct {
	File   string `json:"file"`
	Line   int    `json:"line"`
	Reason string `json:"reason"`
	// Start says the problem is the log's start, missing (fix wave I2):
	// every record read chains, so no break follows the good ones.
	Start bool `json:"start,omitempty"`
}

// Verification is what Verify found.
type Verification struct {
	// Checked is the number of records read; First and Last their seqs.
	Checked     int    `json:"checked"`
	First, Last uint64 `json:"-"`
	// Anchor is the prev of the first record read: what nothing read
	// vouches for. It is the hash of nothing when the log starts at seq 1,
	// which Verify checks; after a prune it is the hash an audit.prune
	// record names, and AnchorPruned says whether one did.
	Anchor       string   `json:"anchor"`
	AnchorPruned bool     `json:"anchor_pruned"`
	Problem      *Problem `json:"problem,omitempty"`
	// LogLast is the seq of the log's last record, 0 when the log holds
	// none: what tells a quiet --since window from a wiped log (auth spec
	// §19).
	LogLast uint64 `json:"log_last"`
}

// Verify recomputes the chain from the first record at or after since (the
// zero time: from the oldest file) and reports the first line whose prev or
// seq does not follow, with its file and line number (spec §8.5).
//
// The rule: every record after the first read must have the seq after the
// previous record's and, as prev, the sha256 of the previous line's bytes.
// The first record's own prev cannot be checked against a line, since the
// line it names is before since or pruned: it is returned as the anchor, and
// checked only when it is the log's first record (the hash of nothing), or
// matched against the hashes the audit.prune records name; from the oldest
// file (since zero) one of the two must hold. A changed line is
// reported at the line after it, whose prev no longer matches; a deleted
// line or a reordered pair at the first seq that does not follow.
func Verify(dir string, since time.Time) (Verification, error) {
	var v Verification
	days, err := listDays(dir)
	if err != nil {
		return v, err
	}
	var prevHash string
	var start Problem // where the first record read is, for a log without its start
	pruned := map[string]bool{}
	for _, day := range days {
		if !since.IsZero() && skipDay(day, since, time.Time{}) {
			continue
		}
		path := filepath.Join(dir, day+fileExt)
		f, err := os.Open(path)
		if err != nil {
			return v, fmt.Errorf("audit: %w", err)
		}
		err = eachLine(f, func(line []byte, n int) error {
			var r Record
			if err := json.Unmarshal(line, &r); err != nil || r.Seq == 0 {
				v.Problem = &Problem{File: path, Line: n, Reason: "not a record"}
				return errStop
			}
			if !since.IsZero() && r.TS.Before(since) && v.Checked == 0 {
				return nil
			}
			switch {
			case v.Checked == 0:
				v.First, v.Anchor = r.Seq, r.Prev
				start = Problem{File: path, Line: n}
				if r.Seq == 1 && r.Prev != emptyHash {
					v.Problem = &Problem{File: path, Line: n, Reason: "the first record's prev is not the hash of nothing"}
					return errStop
				}
			case r.Seq != v.Last+1:
				v.Problem = &Problem{File: path, Line: n, Reason: fmt.Sprintf("seq %d follows seq %d", r.Seq, v.Last)}
				return errStop
			case r.Prev != prevHash:
				where := fmt.Sprintf("line %d", n-1)
				if n == 1 {
					where = "the last line of the previous file"
				}
				v.Problem = &Problem{File: path, Line: n, Reason: "prev does not match " + where + ": it was changed, or this line was"}
				return errStop
			}
			if r.Action == ActionAuditPrune {
				for _, h := range prunedHashes(r) {
					pruned[h] = true
				}
			}
			v.Checked++
			v.Last, prevHash = r.Seq, hashLine(line)
			return nil
		})
		f.Close()
		if err != nil && !errors.Is(err, errStop) {
			return v, err
		}
		if v.Problem != nil {
			return v, nil
		}
	}
	v.AnchorPruned = v.Checked > 0 && pruned[v.Anchor]
	v.LogLast = v.Last
	if v.Checked == 0 {
		// Nothing in the window: the newest file with a record says whether
		// the log holds any at all.
		for _, day := range slices.Backward(days) {
			line, err := lastLine(filepath.Join(dir, day+fileExt), false)
			if err != nil {
				return v, err
			}
			var r Record
			if line != nil && json.Unmarshal(line, &r) == nil && r.Seq != 0 {
				v.LogLast = r.Seq
				break
			}
		}
	}
	// From the oldest file, the first record must be the log's first, or the
	// one right after files an audit.prune deleted and named: a log whose
	// start was deleted by hand chains perfectly from what is left (fix wave
	// I2). Its end cut off is what no file can show; the SIEM's copy does.
	if since.IsZero() && v.Checked > 0 && v.First != 1 && !v.AnchorPruned {
		start.Reason, start.Start = "the log does not start at its first record and no audit.prune names its anchor", true
		v.Problem = &start
	}
	return v, nil
}

var errStop = errors.New("audit: stop")

// prunedHashes reads the last_hash of each file an audit.prune record names.
func prunedHashes(r Record) []string {
	files, _ := r.Detail["files"].([]any)
	var out []string
	for _, f := range files {
		if m, ok := f.(map[string]any); ok {
			if h, ok := m["last_hash"].(string); ok {
				out = append(out, h)
			}
		}
	}
	return out
}
