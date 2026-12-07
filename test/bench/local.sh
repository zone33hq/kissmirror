#!/usr/bin/env bash
# `make bench`: the load generator against a loopback instance of the real
# binary. It is a smoke figure — a laptop is not the reference node of HA
# design §8, and nothing here is recorded anywhere. What it is for is seeing
# that the two phases still work and reading the table; the figure that counts
# comes from bench/scaleway (`make bench-cloud`).
#
# Tunables: DURATION (30s), CLIENTS (50), SMALL (2000), SMALL_SIZE (4KiB),
# LARGE (2), LARGE_SIZE (128MiB), MIX (90:10), MIRROR_PORT (18080),
# SEED_PORT (19080), ADMIN_PORT (18081), KEEP=1 (leave the work directory
# behind).
#
# TOKEN=1 is the benchmark of auth spec §12.1 (acceptance criterion 8): the
# anonymous group is closed with the CLI, a service account that reads every
# repo gets a token, and the load generator sends it as a Bearer token on
# every request (KISSMIRROR_TOKEN). Run it beside a run without, on the same
# machine: the figure with the token must stay within 5 % of the other.
#
# MIX is a share of the clients: 90:10 over 50 clients is 45 looping on the
# small files and 5 on the large ones, for the whole run. The small row of the
# table is then metadata service under load and the large row is the link.
#
# SCENARIO=oci (bench OCI spec §6) benches container images instead: the bench
# repo is an oci repo and the default OCI repo, its upstream the load
# generator's registry, and the phases are seed (generate and fill the warm
# set), cold (a pull storm on a round the mirror has never seen, which fails
# when a blob is fetched from the registry twice) and run (warm pulls). Its
# tunables: PROFILE (profiles/oci-small.json, about 240 MB a set), COPIES (1),
# COLD_CLIENTS (20), and CLIENTS and DURATION as above.
#
# SCENARIO=npm, pypi or apt (bench packages spec §7) benches a package
# format: the bench repo is named for the format, its entry is what
# `loadgen repo-config` prints (the format's upstream, ttl a year), and the
# phases are seed, cold (an install storm on a round the mirror has never
# seen, which fails when an upstream path is fetched twice) and two warm
# runs of DURATION each: the installs' metadata only (--metadata-only, the
# headline: metadata requests/s and their p99), then whole installs
# (installs/s and the file throughput). Its tunables: PROFILE
# (profiles/<format>-small.json), WORKING_SET (fit, or overflow: enough
# copies to make the working set at least twice the format's render cache),
# COLD_CLIENTS (20), and CLIENTS and DURATION as above. On a laptop the
# figures are partly the client's: every metadata body is hashed on the same
# cores the mirror runs on.
#
# SCENARIO=tunnel (tunnel spec §14) benches a tunnel repo against a direct
# connection: `loadgen tunnel-origin` serves an echo origin on a private
# address of this machine (a tunnel refuses loopback, §7.2) and the resolver
# that names it, and `loadgen tunnel` opens 1 and then 1,000 concurrent
# connections straight to the origin and through the tunnel, printing
# throughput and the connect latency each way. Its tunables: TUNNEL_PORT
# (13128), ORIGIN_PORT (19443), DNS_PORT (19053), TUNNEL_COUNTS (1,1000),
# TUNNEL_BYTES (256MiB echoed per leg). 1,000 tunnels hold about 4,000
# descriptors across the three processes: raise `ulimit -n` if a leg reports
# "too many open files". It prints a markdown table; bench/results/ keeps the
# one that was recorded by hand, as a local run.
#
# The full profiles (PROFILE=profiles/npm.json and the like) belong on Linux:
# in Docker, or on the cloud bench. On macOS a cold storm of multi-megabyte
# documents over loopback can exhaust the kernel's network buffers; a write
# then fails with ENOBUFS ("no buffer space available"), the connection
# drops, and clients read cut bodies ("unexpected EOF") that Linux, which
# makes the writer wait instead, never produces. The mirror logs each cut
# document ("npm: document cut", a warning). Found 2026-09-26: six Linux
# runs of the storm that cut bodies on macOS were clean. The small profiles
# are fine anywhere.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
BIN="${KISSMIRROR_BIN:-$ROOT/bin/kissmirror}"
LOADGEN="${LOADGEN:-$ROOT/bin/loadgen}"

DURATION="${DURATION:-30s}"
CLIENTS="${CLIENTS:-50}"
SMALL="${SMALL:-2000}"
SMALL_SIZE="${SMALL_SIZE:-4KiB}"
LARGE="${LARGE:-2}"
LARGE_SIZE="${LARGE_SIZE:-128MiB}"
MIX="${MIX:-90:10}"
MIRROR_PORT="${MIRROR_PORT:-18080}"
SEED_PORT="${SEED_PORT:-19080}"
ADMIN_PORT="${ADMIN_PORT:-18081}"
TOKEN="${TOKEN:-0}"
SCENARIO="${SCENARIO:-raw}"
COPIES="${COPIES:-1}"
COLD_CLIENTS="${COLD_CLIENTS:-20}"
WORKING_SET="${WORKING_SET:-fit}"
TUNNEL_PORT="${TUNNEL_PORT:-13128}"
ORIGIN_PORT="${ORIGIN_PORT:-19443}"
DNS_PORT="${DNS_PORT:-19053}"
TUNNEL_COUNTS="${TUNNEL_COUNTS:-1,1000}"
TUNNEL_BYTES="${TUNNEL_BYTES:-256MiB}"
# MIRROR_CPUS and CLIENT_CPUS pin the mirror and the load generator to CPU
# lists (taskset -c syntax, e.g. 0-15 and 16-47), so that on one big machine
# the two do not share cores and the mirror's figure is its own
# (bench/scaleway/loopback.sh). Unset, nothing is pinned; where taskset is
# missing (macOS), the run says so and goes on unpinned.
MIRROR_CPUS="${MIRROR_CPUS:-}"
CLIENT_CPUS="${CLIENT_CPUS:-}"

die() { printf '\033[1;31merror:\033[0m %s\n' "$*" >&2; exit 1; }
log() { printf '\033[1;34m[bench]\033[0m %s\n' "$*" >&2; }

# PKG is set for the package formats, whose phases and configuration are
# the same for every format: loadgen knows the difference.
PKG=""
case "$SCENARIO" in
  raw) ;;
  oci) PROFILE="${PROFILE:-profiles/oci-small.json}" ;;
  npm | pypi | apt) PKG="$SCENARIO"; PROFILE="${PROFILE:-profiles/$SCENARIO-small.json}" ;;
  tunnel) ;;
  *) die "SCENARIO=$SCENARIO: the scenarios are raw, oci, npm, pypi, apt and tunnel" ;;
esac
[ "$SCENARIO$TOKEN" != tunnel1 ] || die "TOKEN=1 does not apply to SCENARIO=tunnel: a tunnel always carries the token of its own service account"
[ -x "$BIN" ] || die "$BIN is missing: run 'make build' first"
[ -x "$LOADGEN" ] || die "$LOADGEN is missing: run 'make bench' (it builds it)"

# The prefixes that pin each process, empty when nothing is pinned. They are
# expanded as ${A[@]+"${A[@]}"}: bash 3.2, macOS's, calls an empty array
# unbound under set -u.
MIRROR_RUN=()
CLIENT_RUN=()
if [ -n "$MIRROR_CPUS$CLIENT_CPUS" ]; then
  if command -v taskset >/dev/null 2>&1; then
    [ -n "$MIRROR_CPUS" ] && MIRROR_RUN=(taskset -c "$MIRROR_CPUS")
    [ -n "$CLIENT_CPUS" ] && CLIENT_RUN=(taskset -c "$CLIENT_CPUS")
  else
    log "MIRROR_CPUS/CLIENT_CPUS given but taskset is missing here: running unpinned"
  fi
fi

WORK="$(mktemp -d "${TMPDIR:-/tmp}/kissmirror-bench.XXXXXX")"
PID=""
ORIGIN_PID=""
cleanup() {
  [ -n "$ORIGIN_PID" ] && kill "$ORIGIN_PID" 2>/dev/null || true
  [ -n "$ORIGIN_PID" ] && wait "$ORIGIN_PID" 2>/dev/null || true
  [ -n "$PID" ] && kill "$PID" 2>/dev/null || true
  [ -n "$PID" ] && wait "$PID" 2>/dev/null || true
  if [ "${KEEP:-0}" = 1 ]; then
    log "work directory kept at $WORK"
  else
    rm -rf "$WORK"
  fi
}
trap cleanup EXIT

cat > "$WORK/kissmirror.yaml" <<CFG
# Generated by test/bench/local.sh. The bench repo's upstream is the load
# generator's own seed server; its ttl is a year so that no revalidation ever
# lands in the middle of a measurement.
listen: "127.0.0.1:$MIRROR_PORT"
# The admin listener's default is 127.0.0.1:8081; a port of its own keeps this
# run from colliding with an instance already running on the machine, and the
# token's CLI commands (TOKEN=1) need to know where it is.
admin_listen: "127.0.0.1:$ADMIN_PORT"
data: "$WORK/data"
dashboard: false
shutdown_drain: 0s
log: { level: warn, format: json }
CFG
if [ "$SCENARIO" = tunnel ]; then
  # The origin first: the configuration names its name and its resolver.
  "$LOADGEN" tunnel-origin --port "$ORIGIN_PORT" --dns "127.0.0.1:$DNS_PORT" > "$WORK/origin.out" 2> "$WORK/origin.log" &
  ORIGIN_PID=$!
  for _ in $(seq 1 50); do [ -s "$WORK/origin.out" ] && break; kill -0 "$ORIGIN_PID" 2>/dev/null || { cat "$WORK/origin.log" >&2; die "the origin exited"; }; sleep 0.1; done
  ORIGIN="$(sed -n 's/^origin //p' "$WORK/origin.out")"
  [ -n "$ORIGIN" ] || die "the origin printed no address"
  log "echo origin on $ORIGIN, named origin.bench.test by the resolver on 127.0.0.1:$DNS_PORT"
  # No mirror repo: the one repo is the tunnel's, allow_private because the
  # origin is on a private address. The bounds are above the largest count.
  cat >> "$WORK/kissmirror.yaml" <<CFG
tunnel:
  listen: "127.0.0.1:$TUNNEL_PORT"
  resolver: "127.0.0.1:$DNS_PORT"
  max_tunnels: 20000
  max_tunnels_per_client: 20000
repos:
  bench:
    format: tunnel
    allow_private: true
    hosts:
      - origin.bench.test:$ORIGIN_PORT
CFG
elif [ "$SCENARIO" = oci ]; then
  # The bench repo is the default OCI repo, so the pulls are /v2/warm/...,
  # which is what dockerd's registry-mirrors sends. Its ttl is a year for the
  # same reason as raw's: no tag revalidates while run measures.
  cat >> "$WORK/kissmirror.yaml" <<CFG
oci: { default_repo: bench }
repos:
  bench:
    format: oci
    upstreams:
      - name: seed
        url: "http://127.0.0.1:$SEED_PORT"
        ttl: 8760h
CFG
elif [ -n "$PKG" ]; then
  # The format's own bench repo, as loadgen writes it: the repo is named for
  # the format, which is also the prefix the phases use by default.
  "$LOADGEN" repo-config --format "$PKG" --upstream "http://127.0.0.1:$SEED_PORT/" >> "$WORK/kissmirror.yaml"
else
  cat >> "$WORK/kissmirror.yaml" <<CFG
repos:
  bench:
    format: raw
    upstreams:
      - name: seed
        url: "http://127.0.0.1:$SEED_PORT/"
        ttl: 8760h
CFG
fi

log "starting the mirror on 127.0.0.1:$MIRROR_PORT (data in $WORK/data)"
# --allow-case-insensitive-fs: the work directory is under /tmp, which on macOS
# is case-insensitive. A development machine is exactly what this target is for.
${MIRROR_RUN[@]+"${MIRROR_RUN[@]}"} "$BIN" serve --config "$WORK/kissmirror.yaml" --allow-case-insensitive-fs > "$WORK/kissmirror.log" 2>&1 &
PID=$!

for _ in $(seq 1 100); do
  if curl -fsS "http://127.0.0.1:$MIRROR_PORT/_health" >/dev/null 2>&1; then break; fi
  kill -0 "$PID" 2>/dev/null || { cat "$WORK/kissmirror.log" >&2; die "the mirror exited before it was healthy"; }
  sleep 0.1
done
curl -fsS "http://127.0.0.1:$MIRROR_PORT/_health" >/dev/null || { cat "$WORK/kissmirror.log" >&2; die "/_health never answered"; }

if [ "$TOKEN" = 1 ]; then
  km() { "$BIN" "$@" --admin "http://127.0.0.1:$ADMIN_PORT"; }
  log "closing anonymous: every request of the load generator carries a service account's token"
  km group revoke anonymous '*' >/dev/null
  km group create bench-readers >/dev/null
  km group grant bench-readers '*' read >/dev/null
  km sa create bench --description "the load generator" >/dev/null
  km sa groups bench bench-readers >/dev/null
  KISSMIRROR_TOKEN="$(km token create bench --name "make bench")"
  export KISSMIRROR_TOKEN
fi

if [ "$SCENARIO" = tunnel ]; then
  km() { "$BIN" "$@" --admin "http://127.0.0.1:$ADMIN_PORT"; }
  km group create bench-tunnel >/dev/null
  km group grant bench-tunnel bench read >/dev/null
  km sa create bench --description "the load generator" >/dev/null
  km sa groups bench bench-tunnel >/dev/null
  KISSMIRROR_TOKEN="$(km token create bench --name "make bench")"
  export KISSMIRROR_TOKEN
  log "tunnels: counts $TUNNEL_COUNTS, $TUNNEL_BYTES echoed per leg, direct and through the tunnel"
  ${CLIENT_RUN[@]+"${CLIENT_RUN[@]}"} "$LOADGEN" tunnel \
    --proxy "127.0.0.1:$TUNNEL_PORT" --target "origin.bench.test:$ORIGIN_PORT" --direct "$ORIGIN" \
    --counts "$TUNNEL_COUNTS" --bytes "$TUNNEL_BYTES" --label loopback
elif [ "$SCENARIO" = oci ]; then
  MIRROR="http://127.0.0.1:$MIRROR_PORT"
  log "seeding $COPIES cop(ies) of $PROFILE, then filling the cache"
  ${CLIENT_RUN[@]+"${CLIENT_RUN[@]}"} "$LOADGEN" seed --format oci \
    --tree "$WORK/tree" --listen "127.0.0.1:$SEED_PORT" --mirror "$MIRROR" \
    --profile "$PROFILE" --copies "$COPIES" --concurrency 8

  log "cold: $COLD_CLIENTS clients pull-storm round 1, image after image"
  ${CLIENT_RUN[@]+"${CLIENT_RUN[@]}"} "$LOADGEN" cold \
    --tree "$WORK/tree" --listen "127.0.0.1:$SEED_PORT" --mirror "$MIRROR" \
    --profile "$PROFILE" --clients "$COLD_CLIENTS" --shape storm --label loopback \
    --out "$WORK/cold.json"

  log "running $CLIENTS clients for $DURATION (warm pulls, nothing upstream)"
  ${CLIENT_RUN[@]+"${CLIENT_RUN[@]}"} "$LOADGEN" run --format oci \
    --tree "$WORK/tree" --mirror "$MIRROR" \
    --clients "$CLIENTS" --duration "$DURATION" --label loopback \
    --out "$WORK/results.json"
elif [ -n "$PKG" ]; then
  MIRROR="http://127.0.0.1:$MIRROR_PORT"
  log "seeding the $WORKING_SET working set of $PROFILE, then installing every package through the mirror"
  ${CLIENT_RUN[@]+"${CLIENT_RUN[@]}"} "$LOADGEN" seed --format "$PKG" \
    --tree "$WORK/tree" --listen "127.0.0.1:$SEED_PORT" --mirror "$MIRROR" \
    --profile "$PROFILE" --working-set "$WORKING_SET" --concurrency 8 \
    --out "$WORK/seed.json"

  log "cold: $COLD_CLIENTS clients install-storm round 1, package after package"
  ${CLIENT_RUN[@]+"${CLIENT_RUN[@]}"} "$LOADGEN" cold --format "$PKG" \
    --tree "$WORK/tree" --listen "127.0.0.1:$SEED_PORT" --mirror "$MIRROR" \
    --profile "$PROFILE" --clients "$COLD_CLIENTS" --shape storm --label loopback \
    --out "$WORK/cold.json"

  log "running $CLIENTS clients for $DURATION (the installs' metadata only, nothing upstream)"
  ${CLIENT_RUN[@]+"${CLIENT_RUN[@]}"} "$LOADGEN" run --format "$PKG" --metadata-only \
    --tree "$WORK/tree" --mirror "$MIRROR" \
    --clients "$CLIENTS" --duration "$DURATION" --label "loopback, $WORKING_SET" \
    --out "$WORK/results-metadata.json"

  log "running $CLIENTS clients for $DURATION (whole installs, nothing upstream)"
  ${CLIENT_RUN[@]+"${CLIENT_RUN[@]}"} "$LOADGEN" run --format "$PKG" \
    --tree "$WORK/tree" --mirror "$MIRROR" \
    --clients "$CLIENTS" --duration "$DURATION" --label "loopback, $WORKING_SET" \
    --out "$WORK/results.json"
else
  log "seeding $SMALL x $SMALL_SIZE and $LARGE x $LARGE_SIZE, then filling the cache"
  ${CLIENT_RUN[@]+"${CLIENT_RUN[@]}"} "$LOADGEN" seed \
    --tree "$WORK/tree" --listen "127.0.0.1:$SEED_PORT" \
    --mirror "http://127.0.0.1:$MIRROR_PORT/bench/" \
    --small "$SMALL" --small-size "$SMALL_SIZE" --large "$LARGE" --large-size "$LARGE_SIZE" \
    --concurrency 8

  log "running $CLIENTS clients for $DURATION"
  ${CLIENT_RUN[@]+"${CLIENT_RUN[@]}"} "$LOADGEN" run \
    --tree "$WORK/tree" --mirror "http://127.0.0.1:$MIRROR_PORT/bench/" \
    --clients "$CLIENTS" --duration "$DURATION" --mix "$MIX" --label loopback \
    --out "$WORK/results.json"
fi

log "this is a smoke figure on this machine, not the published one (bench/results/ holds those)"
