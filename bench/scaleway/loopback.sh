#!/usr/bin/env bash
# KissMirror loopback bench: one machine runs the mirror and the load
# generator together (test/bench/local.sh), pinned to separate cores, so that
# no link caps the figure. What it measures is the software's ceiling on the
# mirror's cores — CPU, render caches, TLS — and not a network: the records of
# the two-machine bench (run.sh) stay the 10 GbE figures.
#
#   bench/scaleway/loopback.sh up       terraform apply in loopback/ (asks; YES=1 skips the prompt)
#   bench/scaleway/loopback.sh run      cross-compile, push, run every scenario of SCENARIOS, fetch
#                                       the results into out/loopback-<ts>/ and write its results.md
#   bench/scaleway/loopback.sh report [dir]  results.md again (RECORD=1 also writes
#                                       bench/results/<version>-<date>-loopback.md)
#   bench/scaleway/loopback.sh down     terraform destroy (asks; YES=1 skips the prompt)
#
# Tunables (environment): SCENARIOS (raw oci npm npm:overflow pypi
# pypi:overflow apt; a name, or name:overflow for WORKING_SET=overflow),
# MIRROR_CPUS (0-15: the reference node's 16 cores), CLIENT_CPUS (16-47),
# DURATION (120s per measured run), CLIENTS (200 for raw, 50 otherwise),
# COLD_CLIENTS (20), RECORD=1, YES=1. Every scenario uses its full profile
# (profiles/<format>.json); raw uses local.sh's tree with LARGE_SIZE 512MiB.
#
# The machine is billed until `down`: about EUR 1.27 an hour.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"
TFDIR="$HERE/loopback"
OUT="$HERE/out"
mkdir -p "$OUT"

SCENARIOS="${SCENARIOS:-raw oci npm npm:overflow pypi pypi:overflow apt}"
MIRROR_CPUS="${MIRROR_CPUS:-0-15}"
CLIENT_CPUS="${CLIENT_CPUS:-16-47}"
DURATION="${DURATION:-120s}"
COLD_CLIENTS="${COLD_CLIENTS:-20}"

SSH_OPTS=(-o StrictHostKeyChecking=accept-new -o "UserKnownHostsFile=$OUT/known_hosts" -o ConnectTimeout=10 -o ServerAliveInterval=30)

log() { printf '\033[1;34m[%s]\033[0m %s\n' "$(date +%H:%M:%S)" "$*" >&2; }
die() { printf '\033[1;31merror:\033[0m %s\n' "$*" >&2; exit 1; }

# The SCW_ lines of the repository's .env, verbatim, never printed (as run.sh).
load_env() {
  [ -f "$ROOT/.env" ] || die "no $ROOT/.env with SCW_ACCESS_KEY / SCW_SECRET_KEY / SCW_DEFAULT_PROJECT_ID"
  while IFS='=' read -r k v; do export "$k=$v"; done < <(grep -E '^SCW_(ACCESS_KEY|SECRET_KEY|DEFAULT_ORGANIZATION_ID|DEFAULT_PROJECT_ID)=' "$ROOT/.env")
  : "${SCW_ACCESS_KEY:?}" "${SCW_SECRET_KEY:?}" "${SCW_DEFAULT_PROJECT_ID:?}"
}

tf() { terraform -chdir="$TFDIR" "$@"; }
tf_init() {
  if ! tf init -input=false > "$OUT/loopback-init.log" 2>&1; then
    cat "$OUT/loopback-init.log" >&2
    die "terraform init failed (also in $OUT/loopback-init.log)"
  fi
}

host() {
  [ -f "$OUT/loopback.env" ] || die "no $OUT/loopback.env: run '$0 up' first"
  # shellcheck disable=SC1091
  . "$OUT/loopback.env"
  : "${LOOPBACK_IP:?}"
}

# rssh runs a command on the machine; it is expanded by the remote shell.
# shellcheck disable=SC2029
rssh() { ssh "${SSH_OPTS[@]}" "root@$LOOPBACK_IP" "$@"; }
rscp() { scp "${SSH_OPTS[@]}" "$@"; }

version() { (cd "$ROOT" && git describe --tags --always --dirty 2>/dev/null || echo dev); }

cmd_up() {
  load_env
  local key="${TF_VAR_ssh_public_key_path:-$HOME/.ssh/id_ed25519.pub}"
  [ -f "$key" ] || die "no SSH public key at $key (set TF_VAR_ssh_public_key_path)"
  tf_init
  if [ "${YES:-0}" = 1 ]; then tf apply -input=false -auto-approve; else tf apply -input=false; fi
  {
    echo "LOOPBACK_IP=$(tf output -raw ip)"
    echo "LOOPBACK_TYPE=$(tf output -raw machine_type)"
  } > "$OUT/loopback.env"
  cat "$OUT/loopback.env"
}

cmd_down() {
  load_env
  tf_init
  if [ "${YES:-0}" = 1 ]; then tf destroy -input=false -auto-approve; else tf destroy -input=false; fi
  rm -f "$OUT/loopback.env"
}

# scenario_env <name[:overflow]>: the local.sh environment of one scenario.
scenario_env() {
  local name="${1%%:*}" ws=fit clients=50
  case "$1" in *:overflow) ws=overflow ;; esac
  case "$name" in
    raw) echo "SCENARIO=raw CLIENTS=${CLIENTS:-200} LARGE_SIZE=512MiB LARGE=8 SMALL=10000" ;;
    oci) echo "SCENARIO=oci CLIENTS=${CLIENTS:-$clients} PROFILE=profiles/oci.json" ;;
    npm | pypi | apt) echo "SCENARIO=$name CLIENTS=${CLIENTS:-$clients} PROFILE=profiles/$name.json WORKING_SET=$ws" ;;
    *) die "unknown scenario $1 (raw, oci, npm, pypi, apt, and name:overflow for npm and pypi)" ;;
  esac
}

cmd_run() {
  host
  local ts dir
  ts=$(date +%Y%m%d-%H%M%S); dir="$OUT/loopback-$ts"; mkdir -p "$dir"
  for s in $SCENARIOS; do scenario_env "$s" > /dev/null; done # refuse a bad list before building
  log "cross-compiling kissmirror and loadgen for linux/amd64"
  (cd "$ROOT" && GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build \
    -ldflags "-X github.com/zone33hq/kissmirror/internal/buildinfo.Version=$(version)" \
    -o "$OUT/kissmirror-linux-amd64" ./cmd/kissmirror)
  (cd "$ROOT" && GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -o "$OUT/loadgen-linux-amd64" ./test/bench/loadgen)
  log "waiting for cloud-init on $LOOPBACK_IP"
  for _ in $(seq 1 60); do rssh true 2>/dev/null && break; sleep 5; done
  rssh "cloud-init status --wait >/dev/null; mountpoint -q /data" || die "the machine is not ready (cloud-init, or /data not mounted)"
  rssh "mkdir -p /data/bench/bin /data/bench/test/bench"
  rscp "$OUT/kissmirror-linux-amd64" "root@$LOOPBACK_IP:/data/bench/bin/kissmirror"
  rscp "$OUT/loadgen-linux-amd64" "root@$LOOPBACK_IP:/data/bench/bin/loadgen"
  rscp "$ROOT/test/bench/local.sh" "root@$LOOPBACK_IP:/data/bench/test/bench/local.sh"
  rssh "chmod 0755 /data/bench/bin/* /data/bench/test/bench/local.sh"
  {
    echo "version=$(version)"
    echo "date=$(date +%Y-%m-%d)"
    echo "machine_type=${LOOPBACK_TYPE:-unknown}"
    echo "cores=$(rssh nproc)"
    echo "kernel=$(rssh uname -r)"
    echo "mirror_cpus=$MIRROR_CPUS"
    echo "client_cpus=$CLIENT_CPUS"
    echo "duration=$DURATION"
    echo "scenarios=$SCENARIOS"
  } > "$dir/run.env"
  for s in $SCENARIOS; do
    local tag="${s/:/-}" env
    env=$(scenario_env "$s")
    log "scenario $s ($env), mirror on CPUs $MIRROR_CPUS, clients on $CLIENT_CPUS"
    mkdir -p "$dir/$tag"
    # pidstat samples the mirror's and the load generator's own CPU every 5 s
    # for the whole scenario; `sar -u` the machine's.
    rssh "cd /data/bench && rm -rf /data/tmp/* && (pidstat -u -h -C 'kissmirror|loadgen' 5 > /data/bench/pidstat.log 2>&1 & echo \$! > /data/bench/pidstat.pid) && (sar -u 5 > /data/bench/sar-u.log 2>&1 & echo \$! > /data/bench/sar.pid)"
    set +e
    rssh "cd /data/bench && ulimit -n 1000000 && TMPDIR=/data/tmp KISSMIRROR_BIN=/data/bench/bin/kissmirror LOADGEN=/data/bench/bin/loadgen \
      MIRROR_CPUS=$MIRROR_CPUS CLIENT_CPUS=$CLIENT_CPUS DURATION=$DURATION COLD_CLIENTS=$COLD_CLIENTS $env \
      test/bench/local.sh" > "$dir/$tag/local.log" 2>&1
    echo "$?" > "$dir/$tag/exit"
    set -e
    rssh "kill \$(cat /data/bench/pidstat.pid) \$(cat /data/bench/sar.pid) 2>/dev/null; sleep 1; true"
    rscp "root@$LOOPBACK_IP:/data/bench/pidstat.log" "$dir/$tag/pidstat.log" || true
    rscp "root@$LOOPBACK_IP:/data/bench/sar-u.log" "$dir/$tag/sar-u.log" || true
    log "scenario $s: exit $(cat "$dir/$tag/exit")"
  done
  log "captured into $dir"
  cmd_report "$dir"
}

cmd_report() {
  local dir="${1:-}"
  if [ -z "$dir" ]; then dir=$(ls -d "$OUT"/loopback-2*/ 2>/dev/null | sort | tail -1); dir="${dir%/}"; fi # run directories only, not loopback-init.log
  [ -n "$dir" ] && [ -d "$dir" ] || die "no loopback run directory"
  python3 "$HERE/loopback_report.py" "$dir" > "$dir/results.md"
  log "report: $dir/results.md"
  if [ "${RECORD:-0}" = 1 ]; then
    local v d rec n=1
    v=$(awk -F= '$1=="version"{print $2}' "$dir/run.env"); d=$(awk -F= '$1=="date"{print $2}' "$dir/run.env")
    rec="$ROOT/bench/results/$v-$d-loopback.md"
    while [ -e "$rec" ]; do n=$((n + 1)); rec="$ROOT/bench/results/$v-$d-loopback-$n.md"; done
    cp "$dir/results.md" "$rec"
    log "recorded as $rec"
  fi
}

cmd="${1:-}"; shift || true
case "$cmd" in
  up) cmd_up ;;
  run) cmd_run ;;
  report) cmd_report "${1:-}" ;;
  down) cmd_down ;;
  *) sed -n '2,24p' "$0" >&2; exit 2 ;;
esac
