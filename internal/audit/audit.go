// Package audit is the audit log of the auth spec §8: one JSON record per
// line in <data>/audit/YYYY-MM-DD.jsonl (UTC day), each chained to the one
// before by the sha256 of its bytes, durable before Write returns, and copied
// to the log stream for the SIEM. It also reads the files back (filters,
// pages, newest first) and verifies the chain.
//
// The chain does not stop someone with root on the host from rewriting every
// file; it makes a silent edit or deletion detectable, above all against the
// copy the SIEM holds (§8.5).
package audit

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

// Record is one line of the log (spec §8.1). TS, Seq and Prev are filled by
// Write; the rest is the caller's.
type Record struct {
	TS        time.Time `json:"ts"`
	Seq       uint64    `json:"seq"`
	Actor     string    `json:"actor"`
	ActorKind string    `json:"actor_kind"`
	Via       string    `json:"via"`
	IP        string    `json:"ip,omitempty"`
	Action    string    `json:"action"`
	Target    string    `json:"target,omitempty"`
	Result    string    `json:"result"`
	// Detail never holds a password, a password hash, a token secret or a
	// token hash; Write drops the keys that would (secretKeys).
	Detail map[string]any `json:"detail,omitempty"`
	// Count is set on aggregated failures (§8.3): 1 on the first of a
	// minute, the number of the others on the record that closes it.
	Count int    `json:"count,omitempty"`
	Prev  string `json:"prev"`
}

// The results of §8.1.
const (
	ResultOK      = "ok"
	ResultRefused = "refused" // a right was missing
	ResultFailed  = "failed"  // bad credentials, validation
)

// The values of via (§8.1).
const (
	ViaUI     = "ui"
	ViaCLI    = "cli"
	ViaAPI    = "api" // a repo or instance request
	ViaMCP    = "mcp"
	ViaSystem = "system" // expiry, cleanup, start
)

// The actions of §8.2, spelled once. sa.update is this step's addition for
// the Service accounts page, which edits a description and an owner.
const (
	ActionLogin          = "login"
	ActionLogout         = "logout"
	ActionPasswordChange = "password.change"
	ActionPasswordReset  = "password.reset"

	ActionUserCreate  = "user.create"
	ActionUserDisable = "user.disable"
	ActionUserEnable  = "user.enable"
	ActionUserDelete  = "user.delete"
	ActionUserGroups  = "user.groups"

	ActionSACreate  = "sa.create"
	ActionSAUpdate  = "sa.update"
	ActionSADisable = "sa.disable"
	ActionSAEnable  = "sa.enable"
	ActionSADelete  = "sa.delete"
	ActionSAGroups  = "sa.groups"

	ActionGroupCreate  = "group.create"
	ActionGroupGrant   = "group.grant"
	ActionGroupRevoke  = "group.revoke"
	ActionGroupAdmin   = "group.admin"
	ActionGroupMembers = "group.members"
	ActionGroupDelete  = "group.delete"

	ActionTokenCreate = "token.create"
	ActionTokenRevoke = "token.revoke"
	ActionTokenExpire = "token.expire"

	ActionAuthFailed  = "auth.failed"
	ActionAuthRefused = "auth.refused"

	// ActionTunnelRefused is a CONNECT the tunnel listener refused for a
	// reason of authorisation or of the client's address (tunnel spec §9.2).
	ActionTunnelRefused = "tunnel.refused"

	ActionPurge        = "purge"
	ActionInvalidate   = "invalidate"
	ActionCleanupRun   = "cleanup.run"
	ActionIndexRebuild = "index.rebuild"

	ActionServeStart    = "serve.start"
	ActionConfigChanged = "config.changed"
	ActionAuthImport    = "auth.import"
	ActionAuditPrune    = "audit.prune"
)

// The actions of hosted repositories (hosted spec §7.3). Their target is
// "repo:<repo>" and their detail carries the store key as "key"; digests go
// under "sha256", "old_sha256" and "new_sha256", never "hash", which the
// writer drops as a secret (secretKeys). They are declared together by the
// hosted core plan; the PyPI, npm and OCI plans use the ones they need.
const (
	ActionPublish                = "publish"
	ActionPublishFailed          = "publish.failed"
	ActionOverwrite              = "overwrite"
	ActionTagSet                 = "tag.set"
	ActionTagDelete              = "tag.delete"
	ActionYank                   = "yank"
	ActionUnyank                 = "unyank"
	ActionDeprecate              = "deprecate"
	ActionDelete                 = "delete"
	ActionHold                   = "hold"
	ActionRelease                = "release"
	ActionTombstoneRemove        = "tombstone.remove"
	ActionRetentionDelete        = "retention.delete"
	ActionRetentionPass          = "retention.pass"
	ActionRetentionStopped       = "retention.stopped"
	ActionReconcileAcceptMissing = "reconcile.accept_missing"
	ActionUndeprecate            = "undeprecate" // clears an npm deprecation, as unyank a yank (Plan R ruling R10)
)

// secretKeys are detail keys that could only hold what a record must never
// carry. A caller that sets one has a bug; the key is dropped rather than
// the record refused, because refusing would turn the bug into a refused
// sign-in or purge.
var secretKeys = []string{"password", "password_hash", "secret", "token_secret", "token_hash", "hash"}

// ErrClosed is Write's answer after Close.
var ErrClosed = errors.New("audit: the log is closed")

// Options tunes Open.
type Options struct {
	Now    func() time.Time // nil: time.Now
	Logger *slog.Logger     // the log stream; nil: discarded
	// KeepDays is auth.audit_keep_days: Prune deletes the files older than
	// that. 0 prunes nothing.
	KeepDays int
	// OnWrite and OnWriteError count kissmirror_audit_records_total and
	// kissmirror_audit_write_errors_total (spec §6.7); either may be nil.
	OnWrite      func()
	OnWriteError func()
	// OnUnrecorded is told of a change that was applied although its record
	// could not be written (Unrecorded): serve raises an event for it. nil:
	// the log stream's line alone says it.
	OnUnrecorded func(Record)

	// tick is how often ended minutes of failures are written with no other
	// write to carry them; tests shorten it.
	tick time.Duration
	// maxKeys bounds the failure keys of one minute; 0 is maxFailureKeys.
	// Tests lower it.
	maxKeys int
}

// maxFailureKeys is how many failure keys a minute holds (fix wave I3): each
// is a few hundred bytes, and a client that varies what it controls (its
// address behind a proxy, the repo it names) must not grow the map, nor the
// file, without bound.
const maxFailureKeys = 10_000

// file is what the log appends to; tests put a failing one in its place.
type file interface {
	io.Writer
	Sync() error
	Truncate(size int64) error
	Close() error
}

// Log appends records. One lock orders every append, so the sequence and the
// chain are those of the file: the spec's "one goroutine" (§8.4) is this
// lock.
type Log struct {
	dir string
	o   Options

	mu   sync.Mutex
	f    file
	day  string // of the open file
	size int64  // of the open file, to cut a half-written line
	seq  uint64
	prev string
	// lastTS is the timestamp of the last record written: new records are
	// clamped to be no earlier, so a clock step backward never moves a record
	// to an earlier day (task review I4).
	lastTS time.Time
	// broken is non-nil if a truncate failed after a write failure: the log is
	// then unsafe and all future writes are refused (task review I4).
	broken error
	agg    map[aggKey]*aggEntry
	// overflow counts the failures of overflowMinute whose key found the map
	// full: written as one record when the minute ends.
	overflow       int
	overflowMinute time.Time
	closed         bool
	// tightened says that Open made the directory 0700.
	tightened bool

	stop chan struct{}
	done chan struct{}
}

const (
	dayLayout = time.DateOnly
	fileExt   = ".jsonl"
)

// emptyHash is the prev of the first record ever: the sha256 of nothing.
var emptyHash = hashLine(nil)

func hashLine(line []byte) string {
	sum := sha256.Sum256(line)
	return hex.EncodeToString(sum[:])
}

// Open opens the log in dir (<data>/audit), creating it 0700. The sequence
// and the chain continue from the last record on disk (ruling 9). A last
// line without its newline is a write a crash cut: it was never
// acknowledged, so it is removed and the chain goes on from the line before.
// A last line that is whole but not a record stops the open: the log cannot
// say what comes next, and `kissmirror audit verify` says where it broke.
func Open(dir string, o Options) (*Log, error) {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.tick == 0 {
		o.tick = 10 * time.Second
	}
	if o.maxKeys == 0 {
		o.maxKeys = maxFailureKeys
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("audit: %w", err)
	}
	// MkdirAll leaves an existing directory as it is: one open to other
	// users is made private, like auth/ (auth spec §5.1, final review),
	// since the trail names every principal and address.
	fi, err := os.Stat(dir)
	if err != nil {
		return nil, fmt.Errorf("audit: %w", err)
	}
	tightened := false
	if fi.Mode().Perm()&0o077 != 0 {
		if err := os.Chmod(dir, 0o700); err != nil {
			return nil, fmt.Errorf("audit: %s is open to other users (%v) and cannot be made private: %w", dir, fi.Mode().Perm(), err)
		}
		tightened = true
	}
	l := &Log{dir: dir, o: o, prev: emptyHash, agg: map[aggKey]*aggEntry{}, stop: make(chan struct{}), done: make(chan struct{}), tightened: tightened}
	days, err := listDays(dir)
	if err != nil {
		return nil, err
	}
	for _, day := range slices.Backward(days) {
		line, err := lastLine(filepath.Join(dir, day+fileExt), true)
		if err != nil {
			return nil, err
		}
		if line == nil {
			continue
		}
		var r Record
		if err := json.Unmarshal(line, &r); err != nil || r.Seq == 0 {
			return nil, fmt.Errorf("audit: %s: the last line is not a record, so the log cannot continue its chain (run `kissmirror audit verify`)", filepath.Join(dir, day+fileExt))
		}
		l.seq, l.prev, l.lastTS = r.Seq, hashLine(line), r.TS
		break
	}
	go l.ticker()
	return l, nil
}

// listDays lists the days that have a file, oldest first.
func listDays(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("audit: %w", err)
	}
	var days []string
	for _, e := range entries {
		name := e.Name()
		day, ok := cutExt(name)
		if !ok || !e.Type().IsRegular() {
			continue
		}
		if _, err := time.Parse(dayLayout, day); err != nil {
			continue
		}
		days = append(days, day)
	}
	slices.Sort(days)
	return days, nil
}

func cutExt(name string) (string, bool) {
	if len(name) != len(dayLayout)+len(fileExt) || name[len(dayLayout):] != fileExt {
		return "", false
	}
	return name[:len(dayLayout)], true
}

// lastLine returns the last whole line of a file, without its newline, or
// nil for a file with none. With cut, a trailing piece without a newline is
// removed from the file.
func lastLine(path string, cut bool) ([]byte, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("audit: %w", err)
	}
	end := bytes.LastIndexByte(b, '\n')
	if end < len(b)-1 && cut {
		if err := os.Truncate(path, int64(end+1)); err != nil {
			return nil, fmt.Errorf("audit: %s: cutting an incomplete last line: %w", path, err)
		}
	}
	if end < 0 {
		return nil, nil
	}
	start := bytes.LastIndexByte(b[:end], '\n') + 1
	return b[start:end], nil
}

// Write appends one record and syncs it before returning (spec §8.4): what
// Write accepted survives a power cut. TS, Seq and Prev are filled here. An
// error leaves nothing behind: a half-written line is cut, and the sequence
// and the chain do not move. The caller of an identity change, a purge or a
// sign-in refuses it on an error (fail closed). If a truncate failed, the log
// is broken and refuses all future writes (task review I4).
func (l *Log) Write(ctx context.Context, r Record) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return ErrClosed
	}
	now := l.o.Now().UTC()
	l.flushDue(now, false)
	return l.append(r, now)
}

// safeDetail returns a clone of detail with secret keys removed, logging
// any dropped keys at error level (auth spec §8.1, task review I4).
func safeDetail(d map[string]any, logger *slog.Logger, action string) map[string]any {
	if d == nil {
		return nil
	}
	d = maps.Clone(d)
	for _, k := range secretKeys {
		if _, ok := d[k]; ok {
			delete(d, k)
			logger.Error("an audit record's detail held a secret field; it was dropped", "action", action, "key", k)
		}
	}
	return d
}

// append writes one record; the lock is held. If the log is broken after a
// truncate failure, append is refused so Failure, Prune, and flushDue never
// write to a file with a dangling partial line (task review I4).
func (l *Log) append(r Record, now time.Time) error {
	if l.broken != nil {
		return l.failed(fmt.Errorf("audit: log is broken: %w", l.broken))
	}
	r.TS = now.Truncate(time.Millisecond)
	// Clamp the timestamp to not go earlier than the last record: a clock step
	// backward across midnight must not fork the chain (task review I4).
	if !l.lastTS.IsZero() && r.TS.Before(l.lastTS) {
		r.TS = l.lastTS
	}
	r.Seq, r.Prev = l.seq+1, l.prev
	r.Detail = safeDetail(r.Detail, l.o.Logger, r.Action)
	line, err := json.Marshal(r)
	if err != nil {
		return l.failed(fmt.Errorf("audit: %w", err))
	}
	if err := l.openDay(r.TS.Format(dayLayout)); err != nil {
		return l.failed(err)
	}
	n, err := l.f.Write(append(line, '\n'))
	if err == nil {
		err = l.f.Sync()
	}
	if err != nil {
		if n > 0 {
			// The chain must not hold half a line: the next record would be
			// chained to bytes nobody can read. If the truncate fails, mark
			// the log broken so further writes are refused (task review I4).
			if terr := l.f.Truncate(l.size); terr != nil {
				l.broken = terr
				l.o.Logger.Error("truncate failed; the log is broken", "err", terr)
			}
		}
		return l.failed(fmt.Errorf("audit: %w", err))
	}
	l.size += int64(n)
	l.seq, l.prev, l.lastTS = r.Seq, hashLine(line), r.TS
	l.o.Logger.LogAttrs(context.Background(), slog.LevelInfo, "audit", streamAttrs(r)...)
	if l.o.OnWrite != nil {
		l.o.OnWrite()
	}
	return nil
}

func (l *Log) failed(err error) error {
	if l.o.OnWriteError != nil {
		l.o.OnWriteError()
	}
	l.o.Logger.Error("an audit record could not be written", "err", err)
	return err
}

// Unrecorded says, on the log stream at error level and with every field of
// the record, that a change was applied although Write could not record it
// (auth spec §8.4 as amended, I7): a change that only takes access away is
// kept rather than undone, and the stream is then the one place it is
// written. The SIEM's copy has it; the file does not, and `audit verify`
// cannot miss what the chain never held. Write has already counted the
// failure. Secret detail keys are dropped so they never reach the log stream
// (task review I4).
func (l *Log) Unrecorded(r Record, err error) {
	r.TS = l.o.Now().UTC().Truncate(time.Millisecond)
	r.Detail = safeDetail(r.Detail, l.o.Logger, r.Action)
	// No seq and no prev: the record has no place in the chain.
	attrs := slices.DeleteFunc(streamAttrs(r), func(a slog.Attr) bool { return a.Key == "seq" || a.Key == "prev" })
	attrs = append(attrs, slog.String("err", err.Error()))
	l.o.Logger.LogAttrs(context.Background(), slog.LevelError, "audit record not written; the change is applied", attrs...)
	if l.o.OnUnrecorded != nil {
		l.o.OnUnrecorded(r)
	}
}

// streamAttrs are the fields of the log stream's line: the record's own.
func streamAttrs(r Record) []slog.Attr {
	attrs := []slog.Attr{
		slog.Time("ts", r.TS), slog.Uint64("seq", r.Seq), slog.String("actor", r.Actor),
		slog.String("actor_kind", r.ActorKind), slog.String("via", r.Via),
	}
	if r.IP != "" {
		attrs = append(attrs, slog.String("ip", r.IP))
	}
	attrs = append(attrs, slog.String("action", r.Action))
	if r.Target != "" {
		attrs = append(attrs, slog.String("target", r.Target))
	}
	attrs = append(attrs, slog.String("result", r.Result))
	if len(r.Detail) > 0 {
		attrs = append(attrs, slog.Any("detail", r.Detail))
	}
	if r.Count > 0 {
		attrs = append(attrs, slog.Int("count", r.Count))
	}
	return append(attrs, slog.String("prev", r.Prev))
}

// openDay makes the file of day the open one. A new file's directory entry
// is synced, so that the file survives a power cut along with its first
// line.
func (l *Log) openDay(day string) error {
	if l.f != nil && l.day == day {
		return nil
	}
	path := filepath.Join(l.dir, day+fileExt)
	_, statErr := os.Stat(path)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("audit: %w", err)
	}
	fi, err := f.Stat()
	if err == nil && errors.Is(statErr, fs.ErrNotExist) {
		err = syncDir(l.dir)
	}
	if err != nil {
		f.Close()
		return fmt.Errorf("audit: %w", err)
	}
	if l.f != nil {
		l.f.Close()
	}
	l.f, l.day, l.size = f, day, fi.Size()
	return nil
}

func syncDir(d string) error {
	f, err := os.Open(d)
	if err != nil {
		return err
	}
	err = f.Sync()
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// Aggregation of failures (spec §8.3, ruling 10). The key is the address,
// the actor, the target, the action, the result and the caller's group: the
// first occurrence in a UTC minute is written at once with count 1, the
// others are counted and written as one record with their count once the
// minute has ended, by the next write or the ticker, and at Close. The keys
// of a minute are bounded; past the bound a failure is only counted, and the
// minute's overflow is one record.
type aggKey struct {
	ip, actor, group, target, action, result string
}

type aggEntry struct {
	first  Record
	minute time.Time
	count  int // after the first
}

// Failure records an auth.failed or auth.refused, aggregated and best
// effort: a record that cannot be written is dropped and counted by
// OnWriteError, so that a full disk does not also stop reads (§8.4).
//
// group is what else tells two failures of one address, actor, target and
// action apart: the caller chooses it, so that what a client invents freely
// is not in it (fix wave I3). authz gives the reason, and the token id only
// for a token that exists; the detail keeps whatever the first failure of
// the minute carried.
func (l *Log) Failure(r Record, group string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return
	}
	now := l.o.Now().UTC()
	l.flushDue(now, false)
	k := aggKey{ip: r.IP, actor: r.Actor, group: group, target: r.Target, action: r.Action, result: r.Result}
	minute := now.Truncate(time.Minute)
	if e, ok := l.agg[k]; ok && e.minute.Equal(minute) {
		e.count++
		return
	}
	if len(l.agg) >= l.o.maxKeys {
		l.overflow++
		l.overflowMinute = minute
		return
	}
	r.Count = 1
	l.agg[k] = &aggEntry{first: r, minute: minute}
	_ = l.append(r, now) // best effort: append has counted and logged a failure
}

// flushDue writes the counts of the minutes that have ended, or of every
// minute with all; the lock is held. Keys are taken in a fixed order, so that
// two runs write the same file.
func (l *Log) flushDue(now time.Time, all bool) {
	current := now.Truncate(time.Minute)
	var due []aggKey
	for k, e := range l.agg {
		if all || e.minute.Before(current) {
			due = append(due, k)
		}
	}
	slices.SortFunc(due, func(a, b aggKey) int { return cmpKey(a, b) })
	for _, k := range due {
		e := l.agg[k]
		delete(l.agg, k)
		if e.count == 0 {
			continue
		}
		r := e.first
		r.Count = e.count
		r.Detail = maps.Clone(r.Detail)
		if r.Detail == nil {
			r.Detail = map[string]any{}
		}
		r.Detail["minute"] = e.minute.Format("2006-01-02T15:04Z")
		_ = l.append(r, now)
	}
	if l.overflow > 0 && (all || l.overflowMinute.Before(current)) {
		// Every failure, auth.failed or auth.refused, that found the minute's
		// keys taken: one record says how many, since no key can.
		r := Record{Actor: "system", ActorKind: "system", Via: ViaSystem, Action: ActionAuthFailed, Result: ResultFailed,
			Count: l.overflow, Detail: map[string]any{"overflow": l.overflow, "minute": l.overflowMinute.Format("2006-01-02T15:04Z")}}
		l.overflow = 0
		_ = l.append(r, now)
	}
}

func cmpKey(a, b aggKey) int {
	for _, p := range [][2]string{{a.ip, b.ip}, {a.actor, b.actor}, {a.group, b.group}, {a.target, b.target}, {a.action, b.action}, {a.result, b.result}} {
		if p[0] != p[1] {
			if p[0] < p[1] {
				return -1
			}
			return 1
		}
	}
	return 0
}

func (l *Log) ticker() {
	defer close(l.done)
	t := time.NewTicker(l.o.tick)
	defer t.Stop()
	for {
		select {
		case <-l.stop:
			return
		case <-t.C:
			l.mu.Lock()
			if !l.closed {
				l.flushDue(l.o.Now().UTC(), false)
			}
			l.mu.Unlock()
		}
	}
}

// Close writes the counts of every pending minute and closes the file. The
// server has drained before, so nothing is refused that was in flight.
func (l *Log) Close() error {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return nil
	}
	// Every pending minute, ended or not: after Close nobody writes it.
	l.flushDue(l.o.Now().UTC(), true)
	l.closed = true
	var err error
	if l.f != nil {
		err = l.f.Close()
		l.f = nil
	}
	l.mu.Unlock()
	close(l.stop)
	<-l.done
	return err
}

// Head is the seq and the hash of the last record on disk when the log was
// opened, or since written: 0 and the hash of nothing for a new log. The
// start logs it (auth spec §19), so that a SIEM holding the stream sees a
// chain that went back to seq 1, which the files alone cannot show once
// they were all removed.
func (l *Log) Head() (seq uint64, hash string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.seq, l.prev
}

// Tightened reports whether Open found the directory open to other users
// and made it 0700, for the start to warn about, as the auth store's
// Tightened does: a sign that the data directory was copied or created by
// hand with a looser umask (final review).
func (l *Log) Tightened() bool { return l.tightened }
