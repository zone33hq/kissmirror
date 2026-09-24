// Command loadgen is the KissMirror load generator of spec §13.1: cache hits
// from many concurrent clients, with a mix of small metadata files and large
// files, over plain HTTP and over HTTPS.
//
// It is a separate program rather than a sub-command of the product binary
// (plan D, ruling 8): a benchmark client has no business in the binary users
// install, and keeping it out means it can grow flags without growing
// `kissmirror --help`. `make bench` builds it to bin/loadgen and runs it
// against a loopback instance; bench/scaleway/run.sh cross-compiles the same
// program and runs it from the client VM against the server VM.
//
// Two phases:
//
//	loadgen seed --tree DIR --listen :9080 --mirror http://host:8080/bench/
//	loadgen run  --manifest DIR/manifest.json --mirror http://host:8080/bench/ \
//	    --clients 200 --duration 60s --out results.json
//
// seed writes a deterministic tree, serves it over HTTP as the raw upstream
// the mirror's bench repo points at, and pulls every file once through the
// mirror so that the run phase measures hits and nothing else. run replays
// that manifest from N clients for D seconds and reports requests/s, bytes/s
// and latency percentiles per class, plus the deltas of the mirror's own
// counters over the same window.
//
// The two phases are separate commands because they run at different times on
// the cloud bench (seed once, bench per configuration) and because a seed that
// stayed alive would let a revalidation reach the upstream in the middle of a
// measurement. The bench repo's ttl is a year for the same reason.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
)

// errFlags says that the flag package has already printed what was wrong with
// the command line, and its usage with it: main exits 2 and says nothing more.
var errFlags = errors.New("loadgen: bad flags")

const usage = `loadgen — the KissMirror benchmark client (spec §13.1)

Usage:
  loadgen seed [flags]   generate the tree, serve it as a raw upstream, fill the cache
  loadgen run  [flags]   N clients for D seconds against the filled cache

Run "loadgen seed -h" or "loadgen run -h" for the flags of a phase.`

func main() {
	err := dispatch(os.Args[1:], os.Stdout, os.Stderr)
	switch {
	case err == nil:
	case errors.Is(err, errFlags):
		os.Exit(2)
	default:
		// Every error the program makes carries its own "loadgen:" prefix.
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func dispatch(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		fmt.Fprintln(stderr, usage)
		return fmt.Errorf("loadgen: no phase named")
	}
	switch args[0] {
	case "seed":
		return seedCmd(args[1:], stdout, stderr)
	case "run":
		return runCmd(args[1:], stdout, stderr)
	case "-h", "--help", "help":
		fmt.Fprintln(stdout, usage)
		return nil
	}
	fmt.Fprintln(stderr, usage)
	return fmt.Errorf("loadgen: %q is not a phase (seed, run)", args[0])
}
