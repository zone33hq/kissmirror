package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/index"
	"github.com/zone33hq/kissmirror/internal/store"
)

func init() {
	register("index", "rebuild, verify or restamp the index and the store offline", runIndex)
}

const indexUsage = `Usage: kissmirror index rebuild  --data dir [--allow-case-insensitive-fs]
       kissmirror index verify   --data dir [--allow-case-insensitive-fs]
       kissmirror index restamp  --data dir [--allow-case-insensitive-fs]

rebuild  empties the index and fills it again from the store.
verify   reports the objects whose modification time is not the one their
         sidecar records, and the sidecars whose object is missing; and the
         identities and the audit log, which are not a cache, with their counts.
restamp  sets the modification time of those objects from their sidecar.
         A hosted repo's object is hashed first: bytes that are not the
         ones its sidecar describes are reported and left as they are.

An object is only served while it carries its sidecar's fetched_at as its
modification time (the stamp of spec §4.5), which is what makes a half-copied
file impossible to serve. A backup tool that rounds timestamps breaks that
stamp on every file it restores, and the whole cache then looks absent: every
object is fetched again. Nothing deletes it — a running instance counts such
pairs and says so — but until restamp runs, the copies take room and serve
nobody. Copy a data directory with a tool that keeps nanoseconds:
tar --format=posix, rsync -a, cp -a. When one did not, restamp repairs it.

All three take the data directory's lock, so none of them runs while a
kissmirror serve holds it.`

func runIndex(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, indexUsage)
		return 2
	}
	var run func(*store.FS, io.Writer, io.Writer) (int, error)
	switch args[0] {
	case "rebuild":
		run = rebuildIndex
	case "verify":
		run = func(st *store.FS, stdout, stderr io.Writer) (int, error) {
			code, err := stampCheck(st, false, stdout)
			if err == nil {
				reportKept(st.Root(), stdout)
			}
			return code, err
		}
	case "restamp":
		run = func(st *store.FS, stdout, stderr io.Writer) (int, error) { return stampCheck(st, true, stdout) }
	default:
		fmt.Fprintln(stderr, indexUsage)
		return 2
	}
	fs := flag.NewFlagSet("index "+args[0], flag.ContinueOnError)
	fs.SetOutput(stderr)
	data := fs.String("data", "", "data directory")
	allow := fs.Bool("allow-case-insensitive-fs", false, "accept a case-insensitive filesystem (development only)")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if *data == "" || fs.NArg() != 0 {
		fmt.Fprintln(stderr, indexUsage)
		return 2
	}
	code, err := withStore(*data, *allow, stdout, stderr, run)
	if err != nil {
		fmt.Fprintln(stderr, "kissmirror:", err)
		return 1
	}
	return code
}

// withStore opens the data directory, which takes its lock: a serve that
// holds it makes every one of these commands refuse, because all three read
// or write files the running instance owns.
func withStore(dir string, allowCaseInsensitive bool, stdout, stderr io.Writer,
	run func(*store.FS, io.Writer, io.Writer) (int, error)) (int, error) {
	if _, err := os.Stat(filepath.Join(dir, "kissmirror.json")); err != nil {
		return 1, fmt.Errorf("%s is not a KissMirror data directory (no kissmirror.json)", dir)
	}
	st, err := store.OpenFS(dir, store.FSOptions{AllowCaseInsensitive: allowCaseInsensitive})
	if err != nil {
		return 1, err
	}
	defer st.Close()
	return run(st, stdout, stderr)
}

// rebuildIndex empties the objects table and fills it again from the store.
// The statistics are kept.
func rebuildIndex(st *store.FS, stdout, stderr io.Writer) (int, error) {
	ix, err := index.Open(filepath.Join(st.Root(), index.FileName))
	if err != nil {
		return 1, err
	}
	defer ix.Close()
	if err := ix.Replaced(); err != nil {
		fmt.Fprintf(stderr, "kissmirror: the index file could not be read and was replaced; its statistics are lost: %v\n", err)
	}
	if err := ix.Reset(); err != nil {
		return 1, err
	}
	n, err := ix.Rebuild(context.Background(), st, time.Now())
	recordRebuild(st.Root(), n, err, stderr)
	if err != nil {
		return 1, err
	}
	fmt.Fprintf(stdout, "indexed %d objects\n", n)
	return 0, nil
}

// recordRebuild writes index.rebuild in the data directory's audit log, as
// root with via cli (auth spec §8.2, fix wave M3): the command runs on the
// host, with the data directory's lock, which no serve then holds, so the
// log is this process's alone. The record comes after the rebuild, with what
// it did, and is best effort: the index is a cache the store can always
// refill, the rebuild is how a broken one is repaired, and a data directory
// whose audit log cannot be written is told so rather than left unrepaired.
//
// The log is given a JSON logger on stderr, serve's default: every record
// also goes to the log stream (§8.4), and a copy of that stream kept
// elsewhere would otherwise find a gap in seq where this command wrote.
func recordRebuild(data string, objects int, rebuildErr error, stderr io.Writer) {
	r := audit.Record{Actor: auth.RootName, ActorKind: string(auth.KindRoot), Via: audit.ViaCLI,
		Action: audit.ActionIndexRebuild, Result: audit.ResultOK, Detail: map[string]any{"objects": objects}}
	if rebuildErr != nil {
		r.Result, r.Detail["error"] = audit.ResultFailed, rebuildErr.Error()
	}
	l, err := audit.Open(filepath.Join(data, "audit"), audit.Options{Logger: slog.New(slog.NewJSONHandler(stderr, nil))})
	if err == nil {
		err = l.Write(context.Background(), r)
		if cerr := l.Close(); err == nil {
			err = cerr
		}
	}
	if err != nil {
		fmt.Fprintf(stderr, "kissmirror: the rebuild could not be recorded in the audit log: %v\n", err)
	}
}

// fault is one thing wrong with a pair of files.
type fault struct {
	id    store.ID
	kind  string // "stamp", "size", "hash" or "missing"
	fixed bool
	err   error
	// got is what a hosted object's bytes hash to, want what its sidecar
	// says, for a "hash" fault.
	got, want string
}

// stampCheck walks meta/ and compares every sidecar with its object. It does
// not go through store.Walk or store.Orphans: Walk skips a pair whose object
// does not carry the stamp, and Orphans leaves such a pair alone and only
// counts it. The whole point here is to name each such object, tell it apart
// from one that is really gone, and repair it.
//
// With repair set it also sets the modification times. It returns the exit
// code: 1 when anything is still wrong at the end.
func stampCheck(st *store.FS, repair bool, stdout io.Writer) (int, error) {
	root := st.MetaRoot()
	var faults []fault
	checked := 0
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".json") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		m, err := store.DecodeMeta(b)
		if err != nil {
			// An unreadable sidecar, or one from a later version: neither is
			// a stamp fault, and neither is this command's business.
			return nil
		}
		checked++
		if f, ok := checkStamp(st, m, repair); ok {
			faults = append(faults, f)
		}
		return nil
	})
	if err != nil {
		return 1, fmt.Errorf("%s: %w", root, err)
	}
	return reportFaults(stdout, faults, checked, repair), nil
}

// checkStamp compares one object with its sidecar, and repairs the stamp
// when it is asked to. A size that does not match is never repaired: the
// bytes are not the ones the sidecar describes, and only a fresh download
// can fix that.
//
// A blob reference is checked against the shared blob (OCI spec §6.1), and by
// its size alone: the blob carries one modification time and each of its
// references its own fetched_at, so a time that differs is no fault and
// restamp leaves the blob's alone.
func checkStamp(st *store.FS, m *store.Meta, repair bool) (fault, bool) {
	path := st.DataPath(m)
	fi, err := os.Lstat(path)
	switch {
	case err != nil && os.IsNotExist(err):
		return fault{id: m.ID(), kind: "missing"}, true
	case err != nil:
		return fault{id: m.ID(), kind: "missing", err: err}, true
	case !fi.Mode().IsRegular():
		return fault{id: m.ID(), kind: "missing"}, true
	case fi.Size() != m.Size:
		return fault{id: m.ID(), kind: "size"}, true
	case m.Kind == store.KindBlob || fi.ModTime().Equal(m.FetchedAt):
		return fault{}, false
	}
	// A hosted object is an original (hosted spec §2): a stamp that does not
	// match can be an overwrite cut between its two renames, new bytes of the
	// same size under the old sidecar (Plan P ruling R24). They are hashed
	// before anything is stamped, and bytes that are not the ones the sidecar
	// describes are left undescribed and reported, never blessed (Plan P
	// ruling R26). A proxy object keeps the size check: the worst a wrong
	// one does is serve what a fresh download would replace.
	if m.ID().Hosted() {
		sum, err := fileSHA256(path)
		if err != nil {
			return fault{id: m.ID(), kind: "hash", err: err}, true
		}
		if sum != m.SHA256 {
			return fault{id: m.ID(), kind: "hash", got: sum, want: m.SHA256}, true
		}
	}
	f := fault{id: m.ID(), kind: "stamp"}
	if repair {
		if err := os.Chtimes(path, m.FetchedAt, m.FetchedAt); err != nil {
			f.err = err
		} else {
			f.fixed = true
		}
	}
	return f, true
}

// fileSHA256 hashes a file.
func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// reportFaults prints one line per fault, then a summary, and returns the
// exit code. The lines are sorted, so that two runs over the same directory
// can be compared.
func reportFaults(stdout io.Writer, faults []fault, checked int, repair bool) int {
	sort.Slice(faults, func(i, j int) bool { return faults[i].id.String() < faults[j].id.String() })
	stamps, sizes, hashes, missing, fixed, failed := 0, 0, 0, 0, 0, 0
	for _, f := range faults {
		switch {
		case f.err != nil:
			failed++
			fmt.Fprintf(stdout, "%s: %s: %v\n", f.id, f.kind, f.err)
		case f.kind == "stamp" && f.fixed:
			stamps, fixed = stamps+1, fixed+1
			fmt.Fprintf(stdout, "%s: modification time set from the sidecar\n", f.id)
		case f.kind == "stamp":
			stamps++
			fmt.Fprintf(stdout, "%s: the object does not carry its sidecar's modification time\n", f.id)
		case f.kind == "size":
			sizes++
			fmt.Fprintf(stdout, "%s: the object has another size than its sidecar says\n", f.id)
		case f.kind == "hash":
			hashes++
			fmt.Fprintf(stdout, "%s: the hosted object's bytes are not the ones its sidecar describes (sha256 %s, the sidecar says %s): "+
				"left undescribed; restore it from a backup, publish it again, or delete it\n", f.id, f.got, f.want)
		default:
			missing++
			fmt.Fprintf(stdout, "%s: the sidecar has no object\n", f.id)
		}
	}
	fmt.Fprintf(stdout, "checked %d sidecars: %d with a wrong modification time, %d of another size, %d without an object\n",
		checked, stamps, sizes, missing)
	if hashes > 0 {
		fmt.Fprintf(stdout, "%d hosted objects whose bytes are not the ones their sidecar describes were left as they are\n", hashes)
	}
	if repair {
		fmt.Fprintf(stdout, "repaired %d\n", fixed)
	}
	// Nothing is left to do only when every fault was a stamp and every
	// stamp was repaired.
	if failed > 0 || sizes > 0 || hashes > 0 || missing > 0 || stamps > fixed {
		if stamps > fixed && !repair {
			fmt.Fprintln(stdout, "run `kissmirror index restamp --data <dir>` to set the modification times from the sidecars")
			fmt.Fprintln(stdout, "and copy a data directory with tar --format=posix, rsync -a or cp -a, which keep them")
		}
		return 1
	}
	return 0
}

// reportKept is the end of `index verify` (auth spec §5.4): auth/ and audit/
// are the parts of the data directory that cannot be fetched again, so the
// command that looks at the directory says whether they are there and how
// much they hold, and that a backup must hold them. It counts files and
// lines and parses nothing: `kissmirror auth check` and `kissmirror audit
// verify` are the commands that read them.
func reportKept(dir string, w io.Writer) {
	count := func(sub string) int {
		entries, _ := os.ReadDir(filepath.Join(dir, "auth", sub))
		n := 0
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") {
				n++
			}
		}
		return n
	}
	if _, err := os.Stat(filepath.Join(dir, "auth")); err != nil {
		fmt.Fprintln(w, "auth/: absent, no identity has been created here")
	} else {
		fmt.Fprintf(w, "auth/: %d users, %d service accounts, %d groups, %d tokens; back it up, it is not a cache\n",
			count("users"), count("service-accounts"), count("groups"), count("tokens"))
	}
	files, _ := filepath.Glob(filepath.Join(dir, "audit", "*.jsonl"))
	if len(files) == 0 {
		fmt.Fprintln(w, "audit/: absent")
		return
	}
	sort.Strings(files)
	records := 0
	for _, f := range files {
		if b, err := os.ReadFile(f); err == nil {
			records += strings.Count(string(b), "\n")
		}
	}
	day := func(f string) string { return strings.TrimSuffix(filepath.Base(f), ".jsonl") }
	fmt.Fprintf(w, "audit/: %d records in %d daily files, %s to %s; back it up, it is not a cache\n",
		records, len(files), day(files[0]), day(files[len(files)-1]))
}
