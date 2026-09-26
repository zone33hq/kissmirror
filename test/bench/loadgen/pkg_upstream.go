package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// The upstream's side of the package formats: the counting server every
// format's handler is wrapped in, and the bench repo's configuration.

// pkgUpstream is the seed's server for every package format: the format's
// handler, with every request counted by method and path and every body
// byte counted, and the counts published at /_seed/counts, as the oci
// registry does. cold reads them to prove that the mirror fetched each
// path of a round once.
type pkgUpstream struct {
	h      http.Handler
	mu     sync.Mutex
	counts map[string]int
	sent   atomic.Int64
}

func newPkgUpstream(h http.Handler) *pkgUpstream {
	return &pkgUpstream{h: h, counts: map[string]int{}}
}

// ServeHTTP counts the request under its decoded path — the form a format's
// manifest names as an object's Upstream — and hands it to the format.
func (u *pkgUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == countsPath {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(u.snapshot())
		return
	}
	u.mu.Lock()
	u.counts[countKey(r.Method, r.URL.Path)]++
	u.mu.Unlock()
	u.h.ServeHTTP(countingWriter{ResponseWriter: w, n: &u.sent}, r)
}

func (u *pkgUpstream) snapshot() map[string]int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return maps.Clone(u.counts)
}

func (u *pkgUpstream) bytesSent() int64 { return u.sent.Load() }

// serveObject answers one object of the tree from its file with
// http.ServeContent, so that HEAD and Range behave as a file host's do and
// on Linux the bytes leave through sendfile.
func serveObject(w http.ResponseWriter, r *http.Request, tree string, o pkgObject, contentType string) {
	f, err := os.Open(filepath.Join(tree, filepath.FromSlash(o.File)))
	if err != nil {
		// The manifest names it and the file is not there: the tree is
		// damaged, and a 404 would pass for a routing mistake.
		http.Error(w, "the tree is missing "+o.File, http.StatusInternalServerError)
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", contentType)
	http.ServeContent(w, r, "", time.Time{}, f)
}

// repoConfigCmd is `loadgen repo-config`: the bench repo's entry of the
// mirror's configuration for a package format, which test/bench/local.sh
// and bench/scaleway/run.sh append to the configuration they write, so that
// a new format needs nothing in either script. With --entry it prints the
// entry alone, indented for a repos: map the caller writes itself — the
// cloud's, which lists the demo set beside the bench repo.
func repoConfigCmd(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("repo-config", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		format   = fs.String("format", "", "the package format: "+strings.Join(pkgFormatNames(), ", "))
		upstream = fs.String("upstream", "", "the seed's URL the bench repo points at, e.g. http://127.0.0.1:19080/")
		prefix   = fs.String("prefix", "", "the repo's name and prefix (default: the format's name)")
		entry    = fs.Bool("entry", false, "print the repo's entry only, indented for a repos: map, without the repos: line")
	)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return errFlags
	}
	f, ok := lookupPkgFormat(*format)
	if !ok {
		return fmt.Errorf("loadgen: repo-config: --format %q is not a package format (%s); raw and oci repos are written by the scripts themselves",
			*format, strings.Join(pkgFormatNames(), ", "))
	}
	if *upstream == "" {
		return fmt.Errorf("loadgen: repo-config: --upstream is required")
	}
	name := *prefix
	if name == "" {
		name = f.name()
	}
	if !*entry {
		fmt.Fprintln(stdout, "repos:")
	}
	fmt.Fprintf(stdout, "  %s:\n", name)
	for _, line := range strings.Split(strings.TrimRight(f.repoYAML(*upstream), "\n"), "\n") {
		fmt.Fprintf(stdout, "    %s\n", line)
	}
	return nil
}
