#!/usr/bin/env bash
# KissMirror Scaleway benchmark: one server, one load-generating client.
#
#   bench/scaleway/run.sh build      cross-compile kissmirror and loadgen for linux/amd64
#   bench/scaleway/run.sh up         terraform apply (asks; YES=1 skips the prompt)
#   bench/scaleway/run.sh provision  mount the volume, push the binaries, write the config and the
#                                    self-signed certificate, start the service, wait for /_health
#   bench/scaleway/run.sh seed       generate the tree on the client and fill the mirror's cache through it
#   bench/scaleway/run.sh bench      the measurement: plain HTTP, then HTTPS (HTTPS=0 skips the second leg)
#   bench/scaleway/run.sh report     out/run-<ts>/results.md from the captured data (RECORD=1 also
#                                    writes bench/results/<version>-<date>.md)
#   bench/scaleway/run.sh all        build up provision seed bench report
#   bench/scaleway/run.sh down       terraform destroy (asks; YES=1 skips the prompt)
#
# Tunables (environment): YES=1 (no terraform prompt), HTTPS=0 (skip the TLS leg),
# RECORD=1 (write bench/results/<version>-<date>.md), CLIENTS (200), DURATION (60s),
# SMALL (10000), SMALL_SIZE (4KiB), LARGE (8), LARGE_SIZE (512MiB), MIX (90:10),
# SEED (1), CONCURRENCY (32, the fill's parallelism).
#
# MIX is a share of the CLIENTS, not of the requests: 90:10 with 200 clients is
# 180 clients looping on 4 KiB files and 20 on 512 MiB files, for the whole run.
# The small figure is then metadata service under load (requests/s and latency)
# and the large one is the link.
#
# Nothing is destroyed unless `down` is run: `all` leaves both machines up, which is
# what the README's "keep the VMs" section is about.
#
# Credentials: SCW_ACCESS_KEY / SCW_SECRET_KEY / SCW_DEFAULT_PROJECT_ID are read from
# the repository's .env (only the SCW_ lines are sourced) and never printed.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"
OUT="$HERE/out"
mkdir -p "$OUT"

# Tunables.
CLIENTS="${CLIENTS:-200}"
DURATION="${DURATION:-60s}"
SMALL="${SMALL:-10000}"
SMALL_SIZE="${SMALL_SIZE:-4KiB}"
LARGE="${LARGE:-8}"
LARGE_SIZE="${LARGE_SIZE:-512MiB}"
MIX="${MIX:-90:10}"
SEED="${SEED:-1}"
CONCURRENCY="${CONCURRENCY:-32}"
HTTPS="${HTTPS:-1}"
RECORD="${RECORD:-0}"

# Ports: the same defaults as variables.tf. Change them there and here together.
HTTP_PORT="${HTTP_PORT:-8080}"
HTTPS_PORT="${HTTPS_PORT:-8443}"
SEED_PORT="${SEED_PORT:-9080}"

SSH_OPTS=(-o StrictHostKeyChecking=accept-new -o "UserKnownHostsFile=$OUT/known_hosts" -o ConnectTimeout=10 -o ServerAliveInterval=30)

log() { printf '\033[1;34m[%s]\033[0m %s\n' "$(date +%H:%M:%S)" "$*" >&2; }
die() { printf '\033[1;31merror:\033[0m %s\n' "$*" >&2; exit 1; }

load_env() {
  [ -f "$ROOT/.env" ] || die "no $ROOT/.env with SCW_ACCESS_KEY / SCW_SECRET_KEY / SCW_DEFAULT_PROJECT_ID"
  # Only the SCW_ lines: the file holds other things, and none of them belong
  # in this process's environment.
  #
  # The value is taken verbatim, quotes included: SCW_SECRET_KEY="abc" exports
  # the four characters "abc" with the quotes, and the API then refuses the
  # credential with a message about the key, not about the quoting. Write the
  # .env lines unquoted (as KISS3's does).
  while IFS='=' read -r k v; do export "$k=$v"; done < <(grep -E '^SCW_(ACCESS_KEY|SECRET_KEY|DEFAULT_ORGANIZATION_ID|DEFAULT_PROJECT_ID)=' "$ROOT/.env")
  : "${SCW_ACCESS_KEY:?}" "${SCW_SECRET_KEY:?}" "${SCW_DEFAULT_PROJECT_ID:?}"
}

tf() { terraform -chdir="$HERE" "$@"; }

hosts() {
  [ -f "$OUT/hosts.env" ] || die "no $OUT/hosts.env: run '$0 up' first"
  # shellcheck disable=SC1091
  . "$OUT/hosts.env"
  : "${SERVER_IP:?}" "${CLIENT_IP:?}"
}

# rssh runs a command on a machine. The command is expanded by the remote
# shell, not this one (shellcheck's SC2029): that is what every caller wants —
# $(cat /root/sar.pid) below must be read on the instance.
# shellcheck disable=SC2029
rssh() { # rssh <ip> <command...>
  local ip="$1"; shift
  ssh "${SSH_OPTS[@]}" "root@$ip" "$@"
}

rscp() { scp "${SSH_OPTS[@]}" "$@"; }

wait_ssh() { # wait_ssh <ip>
  local ip="$1"
  for _ in $(seq 1 60); do
    if rssh "$ip" true 2>/dev/null; then return 0; fi
    sleep 5
  done
  die "ssh to $ip never came up"
}

wait_cloud_init() { # wait_cloud_init <ip>
  rssh "$1" 'cloud-init status --wait >/dev/null 2>&1 || true; cloud-init status || true'
}

# mount_volume <ip> <mountpoint> <label>: format the first blank disk and mount
# it, or find the one an earlier provision labelled and mount that. Idempotent,
# so that a re-provision of a live bench keeps the store it already filled.
mount_volume() {
  local ip="$1" mp="$2" label="$3"
  rssh "$ip" bash -s -- "$mp" "$label" <<'REMOTE'
set -euo pipefail
mp="$1"; label="$2"
if mountpoint -q "$mp"; then echo "$mp already mounted"; df -h "$mp"; exit 0; fi
if dev=$(blkid -L "$label" 2>/dev/null) && [ -n "$dev" ]; then
  mkdir -p "$mp"
  grep -q "LABEL=$label" /etc/fstab || echo "LABEL=$label $mp ext4 defaults,noatime 0 2" >> /etc/fstab
  mount "$mp"; df -h "$mp"; exit 0
fi
dev=""
for d in $(lsblk -dn -o NAME,TYPE | awk '$2=="disk"{print $1}'); do
  if [ "$(lsblk -n "/dev/$d" | wc -l)" = 1 ] && [ -z "$(lsblk -dn -o FSTYPE "/dev/$d")" ]; then dev="/dev/$d"; break; fi
done
[ -n "$dev" ] || { lsblk; echo "no blank disk found for $mp" >&2; exit 1; }
mkfs.ext4 -q -L "$label" "$dev"
mkdir -p "$mp"
grep -q "LABEL=$label" /etc/fstab || echo "LABEL=$label $mp ext4 defaults,noatime 0 2" >> /etc/fstab
mount "$mp"
df -h "$mp"
REMOTE
}

version() { (cd "$ROOT" && git describe --tags --always --dirty 2>/dev/null || echo dev); }

cmd_build() {
  log "cross-compiling kissmirror and loadgen for linux/amd64"
  (cd "$ROOT" && GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build \
    -ldflags "-X github.com/jonhicks/kissmirror/internal/buildinfo.Version=$(version)" \
    -o "$OUT/kissmirror-linux-amd64" ./cmd/kissmirror)
  (cd "$ROOT" && GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -o "$OUT/loadgen-linux-amd64" ./test/bench/loadgen)
  ls -la "$OUT/kissmirror-linux-amd64" "$OUT/loadgen-linux-amd64"
}

cmd_up() {
  load_env
  local key="${TF_VAR_ssh_public_key_path:-$HOME/.ssh/id_ed25519.pub}"
  [ -f "$key" ] || die "no SSH public key at $key (set TF_VAR_ssh_public_key_path)"
  # init's output is kept rather than dropped: a failure here is usually a
  # provider that could not be downloaded or a lock file that does not match,
  # and "terraform init failed" with no reason is a bad half-hour.
  if ! tf init -input=false > "$OUT/init.log" 2>&1; then
    cat "$OUT/init.log" >&2
    die "terraform init failed (the output above is also in $OUT/init.log)"
  fi
  if [ "${YES:-0}" = 1 ]; then tf apply -input=false -auto-approve; else tf apply -input=false; fi
  {
    echo "SERVER_IP=$(tf output -raw server_ip)"
    echo "CLIENT_IP=$(tf output -raw client_ip)"
    echo "MIRROR_URL=$(tf output -raw mirror_url)"
    echo "SERVER_TYPE=$(tf output -json instance_types | python3 -c 'import sys,json; print(json.load(sys.stdin)["server"])')"
    echo "CLIENT_TYPE=$(tf output -json instance_types | python3 -c 'import sys,json; print(json.load(sys.stdin)["client"])')"
  } > "$OUT/hosts.env"
  cat "$OUT/hosts.env"
}

# server_config <leg>: the configuration the server runs with. The bench repo's
# upstream is the load generator's seed tree on the client, with a ttl of a
# year: the seed server is gone by the time the measurement starts, and a
# revalidation in the middle of a run would measure the upstream. builtin_repos
# stays on, so the default pypi repo is configured too — the bench instance is
# the instance users would run, not a stripped one.
server_config() {
  local leg="$1" listen tls=""
  if [ "$leg" = https ]; then
    listen="0.0.0.0:$HTTPS_PORT"
    tls=$'tls:\n  cert: "/etc/kissmirror/tls.crt"\n  key: "/etc/kissmirror/tls.key"'
  else
    listen="0.0.0.0:$HTTP_PORT"
  fi
  cat <<CFG
# Generated by bench/scaleway/run.sh ($leg leg). Do not edit on the instance:
# the next provision overwrites it.
listen: "$listen"
data: "/var/lib/kissmirror"
admin_listen: "127.0.0.1:8081"
dashboard: true
shutdown_drain: 0s
log: { level: info, format: json }
$tls
repos:
  bench:
    format: raw
    upstreams:
      - name: seed
        url: "http://$CLIENT_IP:$SEED_PORT/"
        ttl: 8760h
CFG
}

cmd_provision() {
  hosts
  [ -x "$OUT/kissmirror-linux-amd64" ] || cmd_build

  log "server $SERVER_IP: waiting for ssh and cloud-init"
  wait_ssh "$SERVER_IP"; wait_cloud_init "$SERVER_IP"
  mount_volume "$SERVER_IP" /var/lib/kissmirror kissmirrordata

  log "server: installing the binary, the configurations and a self-signed certificate"
  rscp "$OUT/kissmirror-linux-amd64" "root@$SERVER_IP:/usr/local/bin/kissmirror.new"
  server_config http  | rssh "$SERVER_IP" "cat > /etc/kissmirror/http.yaml"
  server_config https | rssh "$SERVER_IP" "cat > /etc/kissmirror/https.yaml"
  rssh "$SERVER_IP" bash -s -- "$SERVER_IP" <<'REMOTE'
set -euo pipefail
ip="$1"
mv /usr/local/bin/kissmirror.new /usr/local/bin/kissmirror && chmod 755 /usr/local/bin/kissmirror
chown -R kissmirror:kissmirror /var/lib/kissmirror
# A self-signed ECDSA certificate for the TLS leg. P-256 keeps the handshake
# cheap, so that what the HTTPS figure shows is the cost of encrypting the
# bytes (AES-GCM in user space, HA design §8) and not of the key exchange.
if [ ! -s /etc/kissmirror/tls.crt ]; then
  openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 30 \
    -subj "/CN=$ip" -addext "subjectAltName=IP:$ip" \
    -keyout /etc/kissmirror/tls.key -out /etc/kissmirror/tls.crt >/dev/null 2>&1
fi
chown kissmirror:kissmirror /etc/kissmirror/tls.key /etc/kissmirror/tls.crt
chmod 600 /etc/kissmirror/tls.key
cp /etc/kissmirror/http.yaml /etc/kissmirror/kissmirror.yaml
systemctl daemon-reload
systemctl enable --now kissmirror
kissmirror version || true
REMOTE
  wait_health http
  log "server: healthy on port $HTTP_PORT"

  log "client $CLIENT_IP: waiting for ssh and cloud-init"
  wait_ssh "$CLIENT_IP"; wait_cloud_init "$CLIENT_IP"
  rscp "$OUT/loadgen-linux-amd64" "root@$CLIENT_IP:/usr/local/bin/loadgen"
  # `| head` would leave the pipeline on a SIGPIPE under `set -o pipefail`, so
  # the check is an exit status, not a few lines of usage.
  rssh "$CLIENT_IP" 'chmod 755 /usr/local/bin/loadgen; mkdir -p /root/bench; loadgen help >/dev/null && echo "loadgen installed"'
  log "provisioned: mirror http://$SERVER_IP:$HTTP_PORT/bench/, seed tree will be served on $CLIENT_IP:$SEED_PORT"
}

# leg_url <leg>: the mirror's base URL for a leg, as the client reaches it.
leg_url() {
  if [ "$1" = https ]; then echo "https://$SERVER_IP:$HTTPS_PORT"; else echo "http://$SERVER_IP:$HTTP_PORT"; fi
}

# local_url <leg>: the same listener as seen from the server itself, which is
# how /_metrics and /_health are read without going through the public port.
local_url() {
  if [ "$1" = https ]; then echo "https://127.0.0.1:$HTTPS_PORT"; else echo "http://127.0.0.1:$HTTP_PORT"; fi
}

wait_health() { # wait_health <leg>
  local leg="$1" url
  url="$(local_url "$leg")/_health"
  for _ in $(seq 1 60); do
    if rssh "$SERVER_IP" "curl -fsSk '$url' >/dev/null 2>&1"; then return 0; fi
    sleep 1
  done
  die "the server's $url never answered 200"
}

# switch_leg <leg>: point the service at that leg's configuration and wait for
# it. The store is the same directory, so the cache the seed filled survives the
# restart and the TLS leg measures the same hits as the plain one.
switch_leg() {
  local leg="$1"
  log "server: switching to the $leg listener"
  rssh "$SERVER_IP" "cp /etc/kissmirror/$leg.yaml /etc/kissmirror/kissmirror.yaml && systemctl restart kissmirror"
  wait_health "$leg"
}

cmd_seed() {
  hosts
  log "client: generating $SMALL x $SMALL_SIZE and $LARGE x $LARGE_SIZE, then filling the mirror's cache"
  rssh "$CLIENT_IP" bash -s -- "$SEED_PORT" "$SERVER_IP" "$HTTP_PORT" "$SMALL" "$SMALL_SIZE" "$LARGE" "$LARGE_SIZE" "$SEED" "$CONCURRENCY" <<'REMOTE'
set -euo pipefail
cd /root/bench
loadgen seed \
  --tree /root/bench/tree \
  --listen ":$1" \
  --mirror "http://$2:$3/bench/" \
  --small "$4" --small-size "$5" --large "$6" --large-size "$7" \
  --seed "$8" --concurrency "$9" \
  --out /root/bench/seed.json
df -h /
REMOTE
  log "seeded"
}

# capture_start <leg>: sar (network) and iostat (the store's volume) on the
# server for the whole leg, so that a figure that fell short can be read
# against the link and the disk.
capture_start() {
  local leg="$1"
  rssh "$SERVER_IP" "nohup sar -n DEV 5 > /root/sar-$leg.log 2>&1 & echo \$! > /root/sar.pid; nohup iostat -dxm 10 > /root/iostat-$leg.log 2>&1 & echo \$! > /root/iostat.pid" >/dev/null
}

capture_stop() { # capture_stop <dir> <leg>
  local dir="$1" leg="$2"
  # Single quotes on purpose: the pid files are read on the instance.
  # shellcheck disable=SC2016
  rssh "$SERVER_IP" 'kill "$(cat /root/sar.pid)" 2>/dev/null || true; kill "$(cat /root/iostat.pid)" 2>/dev/null || true' || true
  rscp "root@$SERVER_IP:/root/sar-$leg.log" "$dir/sar-$leg.log" 2>/dev/null || true
  rscp "root@$SERVER_IP:/root/iostat-$leg.log" "$dir/iostat-$leg.log" 2>/dev/null || true
}

snapshot_metrics() { # snapshot_metrics <dir> <leg> <before|after>
  local dir="$1" leg="$2" when="$3" url
  url="$(local_url "$leg")/_metrics"
  rssh "$SERVER_IP" "curl -sSk '$url'" > "$dir/metrics-$leg-$when.prom" || true
}

# leg <dir> <leg>: one measurement. The load generator scrapes /_metrics itself
# around the run and puts the deltas in its JSON; the .prom files captured here
# are the whole documents, which is what the store and upstream figures of the
# report come from.
leg() {
  local dir="$1" name="$2" insecure="" url
  url="$(leg_url "$name")/bench/"
  if [ "$name" = https ]; then insecure="--insecure"; fi
  snapshot_metrics "$dir" "$name" before
  capture_start "$name"
  # A failing loadgen (or a broken ssh) ends the script under `set -e` and
  # `pipefail`, and sar and iostat would then keep running on the server for
  # the rest of the day. The trap stops them whatever happens; the normal path
  # clears it and stops them itself.
  # shellcheck disable=SC2064  # expanded now on purpose: the trap names this leg
  trap "capture_stop '$dir' '$name'" EXIT
  log "leg $name: $CLIENTS clients, $DURATION, mix $MIX (by client) against $url"
  # shellcheck disable=SC2086
  rssh "$CLIENT_IP" "cd /root/bench && loadgen run --tree /root/bench/tree --mirror '$url' \
    --clients $CLIENTS --duration $DURATION --mix '$MIX' --label $name $insecure \
    --out /root/bench/results-$name.json" | tee "$dir/$name.log"
  trap - EXIT
  capture_stop "$dir" "$name"
  snapshot_metrics "$dir" "$name" after
  rscp "root@$CLIENT_IP:/root/bench/results-$name.json" "$dir/results-$name.json"
}

cmd_bench() {
  hosts
  local ts dir
  ts=$(date +%Y%m%d-%H%M%S); dir="$OUT/run-$ts"; mkdir -p "$dir"
  log "run directory $dir"
  rscp "root@$CLIENT_IP:/root/bench/seed.json" "$dir/seed.json" 2>/dev/null || die "no seed on the client: run '$0 seed' first"
  {
    echo "version=$(version)"
    echo "server_type=${SERVER_TYPE:-unknown}"
    echo "client_type=${CLIENT_TYPE:-unknown}"
    echo "server_cores=$(rssh "$SERVER_IP" nproc)"
    echo "server_kernel=$(rssh "$SERVER_IP" uname -r)"
    echo "kissmirror_version=$(rssh "$SERVER_IP" 'kissmirror version 2>/dev/null | head -1' || true)"
    echo "clients=$CLIENTS"
    echo "duration=$DURATION"
    echo "mix=$MIX"
    echo "small=$SMALL"
    echo "small_size=$SMALL_SIZE"
    echo "large=$LARGE"
    echo "large_size=$LARGE_SIZE"
    echo "https=$HTTPS"
  } > "$dir/run.env"

  # The service is on the HTTP listener after provision; a re-run of `bench`
  # may find it on the TLS one, so the leg is always switched explicitly.
  switch_leg http
  leg "$dir" http
  if [ "$HTTPS" != 0 ]; then
    switch_leg https
    leg "$dir" https
    switch_leg http
  else
    log "HTTPS=0: the TLS leg is skipped (spec §13.2 item 10 wants it measured and published)"
  fi

  rssh "$SERVER_IP" 'curl -sS http://127.0.0.1:8081/status 2>/dev/null || true' > "$dir/status-after.json" || true
  log "captured into $dir"
  cmd_report "$dir"
}

cmd_report() {
  local dir="${1:-}"
  if [ -z "$dir" ]; then dir=$(find "$OUT" -maxdepth 1 -type d -name 'run-*' | sort | tail -1); fi
  [ -d "$dir" ] || die "no run directory"
  python3 "$HERE/report.py" "$dir" > "$dir/results.md"
  log "report: $dir/results.md"
  cat "$dir/results.md"
  if [ "$RECORD" = 1 ]; then
    local record
    record="$ROOT/bench/results/$(version)-$(date +%Y-%m-%d).md"
    mkdir -p "$ROOT/bench/results"
    cp "$dir/results.md" "$record"
    log "recorded as $record (spec §13.1: the figure is recorded per release)"
  fi
}

cmd_down() {
  load_env
  if [ "${YES:-0}" = 1 ]; then tf destroy -input=false -auto-approve; else tf destroy -input=false; fi
  rm -f "$OUT/hosts.env" "$OUT/known_hosts"
}

case "${1:-}" in
  build) cmd_build ;;
  up) cmd_up ;;
  provision) cmd_provision ;;
  seed) cmd_seed ;;
  bench) cmd_bench ;;
  report) cmd_report "${2:-}" ;;
  down) cmd_down ;;
  all) cmd_build; cmd_up; cmd_provision; cmd_seed; cmd_bench ;;
  *) sed -n '2,29p' "$0"; exit 2 ;;
esac
