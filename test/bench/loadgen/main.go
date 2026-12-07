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
//
// With --format oci (bench OCI spec) the same phases drive container images:
// seed generates images shaped by a profile of real ones, serves them as a
// registry and pulls every one through the mirror; run pulls the warm images
// as a runtime does; and a third phase, cold, serves the registry again and
// pull-storms a round of images the mirror has never seen, failing when any
// blob was fetched from the registry more than once:
//
//	loadgen seed --format oci --tree DIR --listen :9080 --mirror http://host:8080
//	loadgen cold --tree DIR --listen :9080 --mirror http://host:8080 --clients 20
//	loadgen run  --format oci --tree DIR --mirror http://host:8080 --clients 50 --duration 60s
//
// Each phase owns its upstream's lifetime: nothing serves while run measures.
//
// With --format npm (bench packages spec; pypi and apt the same way) the
// three phases drive packages: generated from a profile of real ones, served
// by an upstream of the format's own shape, and installed as the format's
// client installs — metadata, then files. The figure is metadata service,
// which a hit renders or reads rather than sends with sendfile:
//
//	loadgen seed --format npm --tree DIR --listen :9080 --mirror http://host:8080
//	loadgen cold --format npm --tree DIR --listen :9080 --mirror http://host:8080 --clients 20
//	loadgen run  --format npm --tree DIR --mirror http://host:8080 --clients 50 --duration 60s
//	loadgen repo-config --format npm --upstream http://seed:9080/
//
// With KISSMIRROR_TOKEN set, every request of every phase carries it as a
// Bearer token, /_metrics included: the benchmark of auth spec §12.1 against
// an instance whose anonymous group reads nothing.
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
                         (--format oci: generate images, serve them as a registry, pull them all)
  loadgen cold [flags]   oci: serve the registry, pull-storm a round of images the mirror never saw
                         (--format <package format>: install-storm a round of packages)
  loadgen run  [flags]   N clients for D seconds against the filled cache (--format oci: image pulls,
                         --format <package format>: installs)
  loadgen repo-config --format <package format> --upstream URL
                         the bench repo's entry of the mirror's configuration, for the scripts
  loadgen tunnel-origin [flags]
                         the tunnel scenario's echo origin and the resolver that names it (tunnel spec §14)
  loadgen tunnel [flags] 1 and 1,000 concurrent tunnels against a direct connection to that origin:
                         throughput and the connect latency a tunnel adds (needs KISSMIRROR_TOKEN)

The package formats are generated packages behind an upstream of their own, installed the
way their clients install (bench packages spec); "loadgen seed -h" lists the ones built in.

Run "loadgen seed -h", "loadgen cold -h" or "loadgen run -h" for the flags of a phase.

Environment:
  KISSMIRROR_TOKEN       a token every request of every phase sends as a Bearer token
                         (a closed instance; auth spec §12.1)`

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
	setAuthorization()
	if len(args) == 0 {
		fmt.Fprintln(stderr, usage)
		return fmt.Errorf("loadgen: no phase named")
	}
	switch args[0] {
	case "seed":
		return seedCmd(args[1:], stdout, stderr)
	case "run":
		return runCmd(args[1:], stdout, stderr)
	case "cold":
		return coldCmd(args[1:], stdout, stderr)
	case "repo-config":
		return repoConfigCmd(args[1:], stdout, stderr)
	case "tunnel":
		return tunnelCmd(args[1:], stdout, stderr)
	case "tunnel-origin":
		return tunnelOriginCmd(args[1:], stdout, stderr)
	case "-h", "--help", "help":
		fmt.Fprintln(stdout, usage)
		return nil
	}
	fmt.Fprintln(stderr, usage)
	return fmt.Errorf("loadgen: %q is not a phase (seed, cold, run, tunnel, tunnel-origin) or repo-config", args[0])
}
