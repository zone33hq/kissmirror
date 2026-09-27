package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/jonhicks/kissmirror/internal/admin"
	"github.com/jonhicks/kissmirror/internal/admin/hostedapi"
	"github.com/jonhicks/kissmirror/internal/config"
)

// The `kissmirror admin` commands of spec §11.2. They are a client of the
// admin API and nothing more: everything they do, the running instance does,
// under its own locks. A command that changed the store itself would race the
// instance that is serving it.
//
// The URL comes from --admin, or from `admin_listen` in the configuration —
// the same file the instance was started with, which is why --config is
// accepted here too.

func init() {
	register("admin", "administer a running instance (status, ls, search, purge, invalidate, cleanup, blobs, reconcile)", runAdmin)
}

const adminUsage = `Usage: kissmirror admin <command> [flags]

Commands:
  status                                  print the instance's /_status document
  ls <repo> [glob] [--upstream name]      list cached objects
  search <text>                           find objects by key or package name
  purge <repo> (<glob> | --all) [--upstream name]
                                          delete objects, sidecars and rows
  invalidate <repo> [glob]                revalidate on the next request, keeping the bytes
  cleanup                                 run one cleanup pass now (proxy objects only;
                                          retention is kissmirror retention run)
  blobs [--after digest]                  list the shared image layers and how many references each has
  reconcile [--accept-missing repo]       walk the store against the index now; with --accept-missing,
                                          remove what reconcile reported lost in that hosted repo

Flags:
  --admin URL     the instance's admin listener (default: admin_listen from the configuration)
  --config file   the configuration file to read admin_listen from
  --walk          walk the store instead of the index, for use while the index is rebuilding
                  (ls, search, purge, invalidate, blobs; cleanup ignores it)
  --limit n       at most n rows (ls, search, blobs); 0 lists every row (default 1000)
  --upstream name only this upstream (ls, purge, invalidate)
  --all           the whole repo (purge)
  --after digest  start after this digest, the last one of the previous page (blobs)
  --accept-missing repo
                  accept the loss of the hosted objects and pointers reconcile reported
                  missing in that repo: their sidecars, rows and pointers go, audited (reconcile)`

// defaultRows is what `ls` and `search` list without --limit: enough to read,
// bounded enough not to print a repo of a million objects by accident.
const defaultRows = 1000

func runAdmin(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, adminUsage)
		return 2
	}
	fs := flag.NewFlagSet("admin", flag.ContinueOnError)
	fs.SetOutput(stderr)
	adminURL := fs.String("admin", "", "the instance's admin listener, such as http://127.0.0.1:8081")
	cfgPath := fs.String("config", "", "configuration file to read admin_listen from")
	upstream := fs.String("upstream", "", "only this upstream")
	all := fs.Bool("all", false, "the whole repo (purge)")
	walk := fs.Bool("walk", false, "walk the store instead of the index (while the index is rebuilding)")
	// A default of "every row" turns `admin ls pypi` on a million-object repo
	// into a table nobody asked for; 0 is still there for a script that wants
	// all of them.
	limit := fs.Int("limit", defaultRows, "at most this many rows; 0 means every row")
	after := fs.String("after", "", "list the blobs after this digest (blobs)")
	acceptMissing := fs.String("accept-missing", "", "accept the losses reconcile reported in this hosted repo (reconcile)")
	// flag stops at the first argument that is not a flag, so the set is
	// parsed again after each one: a command a person types puts its flags
	// where it likes — `admin --admin URL ls tools`, `admin ls tools --limit
	// 20`, `admin purge tools --all` — and all three must work.
	var pos []string
	for rest := args; ; {
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		if fs.NArg() == 0 {
			break
		}
		pos = append(pos, fs.Arg(0))
		rest = fs.Args()[1:]
	}
	if len(pos) == 0 {
		fmt.Fprintln(stderr, adminUsage)
		return 2
	}
	sub, args := pos[0], pos[1:]

	base, err := adminBase(*adminURL, *cfgPath)
	if err != nil {
		fmt.Fprintln(stderr, "kissmirror:", err)
		return 1
	}
	client := &admin.Client{Base: base}
	ctx := context.Background()

	var runErr error
	switch sub {
	case "status":
		if len(args) != 0 {
			return adminUsageError(stderr)
		}
		runErr = adminStatus(ctx, client, stdout)
	case "ls":
		if len(args) < 1 || len(args) > 2 {
			return adminUsageError(stderr)
		}
		glob := ""
		if len(args) == 2 {
			glob = args[1]
		}
		runErr = adminLs(ctx, client, stdout, admin.ObjectsQuery{
			Repo: args[0], Glob: glob, Upstream: *upstream, Limit: *limit, Walk: *walk,
		})
	case "search":
		if len(args) != 1 {
			return adminUsageError(stderr)
		}
		runErr = adminSearch(ctx, client, stdout, args[0], *limit, *walk)
	case "purge":
		req := admin.PurgeRequest{Upstream: *upstream, All: *all}
		switch {
		case len(args) == 1 && *all:
			req.Repo = args[0]
		case len(args) == 2 && !*all:
			req.Repo, req.Glob = args[0], args[1]
		default:
			return adminUsageError(stderr)
		}
		runErr = adminPurge(ctx, client, stdout, req, *walk)
	case "invalidate":
		if len(args) < 1 || len(args) > 2 {
			return adminUsageError(stderr)
		}
		req := admin.InvalidateRequest{Repo: args[0], Upstream: *upstream}
		if len(args) == 2 {
			req.Glob = args[1]
		}
		runErr = adminInvalidate(ctx, client, stdout, req, *walk)
	case "cleanup":
		if len(args) != 0 {
			return adminUsageError(stderr)
		}
		runErr = adminCleanup(ctx, client, stdout)
	case "blobs":
		if len(args) != 0 {
			return adminUsageError(stderr)
		}
		runErr = adminBlobs(ctx, client, stdout, *after, *limit, *walk)
	case "reconcile":
		if len(args) != 0 {
			return adminUsageError(stderr)
		}
		runErr = adminReconcile(ctx, client, stdout, *acceptMissing)
	default:
		fmt.Fprintf(stderr, "kissmirror: unknown admin command %q\n\n%s\n", sub, adminUsage)
		return 2
	}
	if runErr != nil {
		fmt.Fprintln(stderr, "kissmirror:", runErr)
		// The instance says "pass walk=1", which is its own query parameter.
		// Here the operator has a flag, and it is the flag they must be told
		// about: a message that names an HTTP parameter sends them to the API.
		var apiErr *admin.Error
		if errors.As(runErr, &apiErr) && apiErr.NotReady() {
			fmt.Fprintln(stderr, "kissmirror: retry in a moment, or pass --walk to walk the store instead")
		}
		return 1
	}
	return 0
}

func adminUsageError(stderr io.Writer) int {
	fmt.Fprintln(stderr, adminUsage)
	return 2
}

// adminBase is the URL of the admin listener. --admin wins; otherwise the
// configuration is read, which is how the command works with no flags on the
// machine that runs the instance. The configuration is loaded with
// DataOptional, because an operator on that machine may not be the user that
// owns the data directory and this command never opens it.
func adminBase(flagURL, cfgPath string) (string, error) {
	if flagURL != "" {
		return admin.URLFor(flagURL), nil
	}
	cfg, err := config.Load(config.Options{Path: cfgPath, DataOptional: true})
	if err != nil {
		return "", err
	}
	if cfg.AdminListen == "" {
		return "", fmt.Errorf("no admin listener is configured; pass --admin")
	}
	return admin.URLFor(cfg.AdminListen), nil
}

// adminStatus prints the document as the instance sent it, indented. It is
// the same JSON as /_status, so a field a later version adds reaches the
// operator without a change here.
func adminStatus(ctx context.Context, c *admin.Client, out io.Writer) error {
	raw, err := c.Status(ctx)
	if err != nil {
		return err
	}
	return printJSON(out, raw)
}

func adminLs(ctx context.Context, c *admin.Client, out io.Writer, q admin.ObjectsQuery) error {
	res, err := c.Objects(ctx, q)
	if err != nil {
		return err
	}
	return printObjects(out, res)
}

func adminSearch(ctx context.Context, c *admin.Client, out io.Writer, text string, limit int, walk bool) error {
	res, err := c.Search(ctx, text, limit, walk)
	if err != nil {
		return err
	}
	return printObjects(out, res)
}

func adminPurge(ctx context.Context, c *admin.Client, out io.Writer, req admin.PurgeRequest, walk bool) error {
	res, err := c.Purge(ctx, req, walk)
	if err != nil {
		// A purge that stopped half way still deleted what it deleted, and
		// running it again is safe: the operator is told how much is gone
		// rather than only that one object could not go.
		var apiErr *admin.Error
		if errors.As(err, &apiErr) && apiErr.Deleted > 0 {
			fmt.Fprintf(out, "%d objects were deleted before the failure, %s freed\n",
				apiErr.Deleted, humanBytes(apiErr.Bytes))
		}
		return err
	}
	what := "deleted"
	if !res.Configured {
		what = "deleted from a repo that is no longer configured"
	}
	fmt.Fprintf(out, "%d objects %s, %s freed\n", res.Deleted, what, humanBytes(res.Bytes))
	return nil
}

func adminInvalidate(ctx context.Context, c *admin.Client, out io.Writer, req admin.InvalidateRequest, walk bool) error {
	res, err := c.Invalidate(ctx, req, walk)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "%d objects will be revalidated on their next request; their bytes are kept\n", res.Invalidated)
	return nil
}

func adminCleanup(ctx context.Context, c *admin.Client, out io.Writer) error {
	raw, err := c.Cleanup(ctx)
	if err != nil {
		return err
	}
	return printJSON(out, raw)
}

// adminBlobs prints the blobs of the shared tree, one line per blob with its
// size and its reference count (OCI spec §9), then what the page adds up to:
// the bytes held once, the references, and what dedup saved on this page.
// The API pages by digest, so a full page ends with the command that lists
// the next one.
func adminBlobs(ctx context.Context, c *admin.Client, out io.Writer, after string, limit int, walk bool) error {
	res, err := c.Blobs(ctx, after, limit, walk)
	if err != nil {
		return err
	}
	if res.Count == 0 {
		fmt.Fprintln(out, "no blob is held")
		return nil
	}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "HEX\tSIZE\tREFS\tLAST ACCESS")
	var bytes, refs, saved int64
	for _, b := range res.Blobs {
		last := "-"
		if b.LastAccess != nil {
			last = b.LastAccess.Format(time.RFC3339)
		}
		fmt.Fprintf(tw, "%s\t%s\t%d\t%s\n", b.Hex, humanBytes(b.Size), b.References, last)
		bytes += b.Size
		refs += b.References
		saved += (b.References - 1) * b.Size
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	fmt.Fprintf(out, "\n%d blobs, %s held once, referenced %d times, %s saved\n",
		res.Count, humanBytes(bytes), refs, humanBytes(saved))
	if res.Source == "store" {
		fmt.Fprintln(out, "walked from the store (the index was not used: last access is unknown)")
	}
	if limit > 0 && res.Count == limit {
		fmt.Fprintf(out, "more may follow: kissmirror admin blobs --after %s\n", res.Blobs[len(res.Blobs)-1].Hex)
	}
	return nil
}

// printObjects writes the table of `ls` and `search`: one line per object,
// columns aligned, so that it can be read and also cut with awk.
func printObjects(out io.Writer, res admin.ObjectsResult) error {
	if res.Count == 0 {
		fmt.Fprintln(out, "no object matches")
		return nil
	}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "REPO\tUPSTREAM\tKEY\tKIND\tNAME\tSIZE\tHITS\tLAST ACCESS")
	for _, o := range res.Objects {
		last := "-"
		if o.LastAccess != nil {
			last = o.LastAccess.Format(time.RFC3339)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%d\t%s\n",
			o.Repo, o.Upstream, o.Key, o.Kind, dash(o.Name), humanBytes(o.Size), o.Hits, last)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if res.Source == "store" {
		// A walk knows nothing about accesses, and the operator asked for it:
		// say so, rather than let the dashes read as "never used".
		fmt.Fprintf(out, "\n%d objects, walked from the store (the index was not used: hits and last access are unknown)\n", res.Count)
		return nil
	}
	fmt.Fprintf(out, "\n%d objects\n", res.Count)
	return nil
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// printJSON indents a document the instance sent. It is printed as it
// arrived, only re-indented: nothing here interprets it.
func printJSON(out io.Writer, raw []byte) error {
	var buf bytes.Buffer
	if err := json.Indent(&buf, raw, "", "  "); err != nil {
		// Not JSON after all: print what came, so that the operator sees it
		// instead of an error about it.
		_, err := out.Write(append(bytes.TrimRight(raw, "\n"), '\n'))
		return err
	}
	_, err := fmt.Fprintln(out, strings.TrimRight(buf.String(), "\n"))
	return err
}

// humanBytes prints a size the way an operator reads it, in the binary units
// `max_size` is written in.
func humanBytes(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	units := []string{"KiB", "MiB", "GiB", "TiB", "PiB"}
	v, i := float64(n), -1
	for v >= 1024 && i < len(units)-1 {
		v /= 1024
		i++
	}
	if v >= 100 {
		return fmt.Sprintf("%.0f %s", v, units[i])
	}
	return fmt.Sprintf("%.1f %s", v, units[i])
}

// adminReconcile runs a reconcile pass, or accepts a hosted repo's losses
// (hosted spec §11), and prints what it did.
func adminReconcile(ctx context.Context, c *admin.Client, out io.Writer, acceptMissing string) error {
	var res hostedapi.ReconcileResult
	err := c.Do(ctx, http.MethodPost, hostedapi.PathReconcile, nil, hostedapi.ReconcileRequest{AcceptMissing: acceptMissing}, &res)
	if err != nil {
		return err
	}
	if a := res.Accepted; a != nil {
		fmt.Fprintf(out, "accepted the loss in %s: %d objects and %d pointers removed\n", a.Repo, a.Objects, a.Pointers)
		for _, key := range a.Keys {
			fmt.Fprintln(out, "  "+key)
		}
		if a.Truncated {
			fmt.Fprintln(out, "  ...")
		}
		return nil
	}
	r := res.Reconcile
	if r == nil {
		return fmt.Errorf("the instance answered no report")
	}
	fmt.Fprintf(out, "walked %d sidecars, added %d rows, removed %d rows and %d orphan files (%d unreadable, %d undescribed, %d errors)\n",
		r.Walked, r.Added, r.Removed, r.Orphans, r.Unreadable, r.Undescribed, r.Errors)
	if r.FinishedDeletes > 0 {
		fmt.Fprintf(out, "finished %d hosted deletes a crash had cut short (their tombstones name the bytes that went)\n", r.FinishedDeletes)
	}
	if r.HostedNoSidecar > 0 {
		// Not a loss: the bytes are there, kept and not served, and only
		// their sidecar brings them back (Plan P final review I1).
		fmt.Fprintf(out, "kept %d hosted objects that lost their sidecar, not served: the log names them; "+
			"restore their sidecars from a backup, then run kissmirror index restamp if the copy lost its times\n", r.HostedNoSidecar)
	}
	if r.Missing+r.HostedUnreadable+r.Dangling == 0 {
		return nil
	}
	fmt.Fprintf(out, "hosted data loss: %d objects missing, %d unreadable sidecars, %d pointers to nothing; kept, not removed\n",
		r.Missing, r.HostedUnreadable, r.Dangling)
	repos := make([]string, 0, len(r.MissingByRepo))
	for repo := range r.MissingByRepo {
		repos = append(repos, repo)
	}
	sort.Strings(repos)
	for _, repo := range repos {
		fmt.Fprintf(out, "  %s: %d missing; restore them from a backup, or run kissmirror admin reconcile --accept-missing %s\n",
			repo, r.MissingByRepo[repo], repo)
	}
	return nil
}
