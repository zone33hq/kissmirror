#!/usr/bin/env bash
# The KissMirror demo (demo spec §7.1): real builds through KissMirror three
# times — cold, warm, and with the mirror cut off from the internet — and a
# scoreboard.
#
#   ./demo/run.sh            full run
#   ./demo/run.sh --quick    small workloads (CI, slow connections)
#   ./demo/run.sh --keep     leave KissMirror running afterwards, reconnected to the internet
#   ./demo/run.sh down       remove the stack, its networks and its volumes
#
# In a terminal, the stack stays up after the scoreboard, so that the
# dashboard can still be read, until Enter (or Ctrl-C) removes it. Without a
# terminal it is removed at once.
#
# KISSMIRROR_DEMO_PORT (default 8080) is where the dashboard is published, on
# 127.0.0.1 only; it stays reachable through Act 3. The exit code is the
# runner's: 0 all good, 1 a build failed (in Act 2 or 3 that is a KissMirror
# defect), 2 the preflight failed (or, from this script, the port is taken),
# 130/143 interrupted.
#
# Needs docker with the compose v2 plugin, and the internet. Written for the
# bash 3.2 that macOS ships.
set -eu

here=$(cd "$(dirname "$0")" && pwd)
cd "$here"

export KISSMIRROR_DEMO_PORT="${KISSMIRROR_DEMO_PORT:-8080}"
# What `kissmirror version`, the dashboard and summary.json report: the
# checkout, as the Makefile names it.
KISSMIRROR_DEMO_VERSION=$(git -C "$here/.." describe --tags --always --dirty 2>/dev/null || echo dev)
export KISSMIRROR_DEMO_VERSION

usage() {
	# The comment at the top of this file, down to `set -eu`.
	sed -n '2,/^set -eu$/p' "$here/run.sh" | sed '$d' | sed 's/^# \{0,1\}//'
}

die() {
	echo "run.sh: $*" >&2
	exit 2
}

command -v docker >/dev/null 2>&1 || die "docker is not on PATH"
docker compose version >/dev/null 2>&1 || die "the docker compose v2 plugin is missing (docker compose version fails)"

compose() {
	docker compose --project-directory "$here" -f "$here/compose.yaml" --profile runner "$@"
}

# Everything the stack is made of has a name starting with kissmirror-demo
# (compose.yaml, and the runner's kissmirror-demo-reset). `compose down`
# removes what compose made, when it can; the sweep after it removes the rest,
# whatever state a killed run left: a runner container of a killed
# `compose run`, the reset container the runner empties BuildKit's volume
# with (which holds that volume while it exists). Containers go first, since
# a volume or a network in use cannot be removed; each step goes on when one
# removal fails, and the check at the end says what is left, if anything.
#
# docker's name filter is a regular expression matched anywhere in the name:
# `name=kissmirror-demo` would also take someone's my-kissmirror-demo-backup
# volume. Anchored, it takes only what starts with the stack's prefix
# (docker strips a container name's leading slash before matching).
prefix='^kissmirror-demo'
down() {
	compose down --volumes --remove-orphans --timeout 10 >/dev/null 2>&1 || true
	ids=$(docker ps -aq --filter "name=$prefix")
	# shellcheck disable=SC2086 # word lists on purpose
	[ -z "$ids" ] || docker rm -f $ids >/dev/null 2>&1 || true
	vols=$(docker volume ls -q --filter "name=$prefix")
	# shellcheck disable=SC2086
	[ -z "$vols" ] || docker volume rm $vols >/dev/null 2>&1 || true
	nets=$(docker network ls -q --filter "name=$prefix")
	# shellcheck disable=SC2086
	[ -z "$nets" ] || docker network rm $nets >/dev/null 2>&1 || true
	left="$(docker ps -aq --filter "name=$prefix")$(docker volume ls -q --filter "name=$prefix")$(docker network ls -q --filter "name=$prefix")"
	if [ -n "$left" ]; then
		echo "run.sh: could not remove everything named kissmirror-demo*; docker ps -a, docker volume ls and docker network ls, filtered on that name, show what is left" >&2
		return 1
	fi
}

quick=""
keep=""
for arg in "$@"; do
	case "$arg" in
	--quick) quick=1 ;;
	--keep) keep=1 ;;
	down)
		[ $# -eq 1 ] || die "down takes no other argument"
		down || exit 2
		echo "the demo's containers, networks and volumes are removed"
		exit 0
		;;
	-h | --help)
		usage
		exit 0
		;;
	*) die "unknown argument: $arg (see ./demo/run.sh --help)" ;;
	esac
done

# --quiet, since a build's own output would bury the scoreboard's; but the
# first build compiles KissMirror and the runner from scratch and pulls their
# base images, which takes minutes with nothing on the screen, so this says
# so. Later builds are cached, down to the compile (the ignore files next to
# the two Dockerfiles keep demo/out and the like out of the build context).
echo "building the images (KissMirror from this checkout, the runner; the first build takes a few minutes)…"
compose build --quiet kissmirror demo

# A cold Act 1 needs an empty store: the previous run's stack and volumes go,
# whatever state they were left in.
down || die "the previous run's stack is still there, so Act 1 would not be cold"

# Created here, as the person running this script, so that what the runner
# (root in its container) writes into them stays deletable on a Linux host.
mkdir -p "$here/out/logs"

# The dashboard's port must be free. Docker would say so too, but in the
# middle of starting the stack and in its own words; this says which variable
# to change. A connection that succeeds means something already listens.
if (exec 3<>"/dev/tcp/127.0.0.1/$KISSMIRROR_DEMO_PORT") 2>/dev/null; then
	die "127.0.0.1:$KISSMIRROR_DEMO_PORT is taken; choose another port: KISSMIRROR_DEMO_PORT=18080 ./demo/run.sh"
fi

echo "starting KissMirror, BuildKit and the dashboard's port…"
if ! compose up --detach --quiet-pull kissmirror buildkit front >/dev/null; then
	down || true
	die "the stack did not start (docker compose up failed; its message is above)"
fi

runner_args=""
[ -z "$quick" ] || runner_args="$runner_args --quick"
[ -z "$keep" ] || runner_args="$runner_args --keep"

# The runner handles SIGINT and SIGTERM itself: it stops the builds,
# reconnects KissMirror, writes summary.json and prints the partial
# scoreboard. The signal must reach it, and `docker compose run` must not act
# on it first. So compose runs in the background and this script, waiting for
# it, passes INT and TERM on to the runner's container, by its fixed name.
#
# compose takes a second or three to create that container, and a signal can
# come before it exists: forward tries again every half second for as long
# as compose runs (up to 15 s), and as a last resort interrupts compose
# itself, which ends the run at once, without the partial scoreboard. A
# signal that comes before compose is even started is kept, and forwarded
# once it is.
runner_name=kissmirror-demo-runner
pid=""
pending=""
forward() {
	if [ -z "$pid" ]; then
		pending=$1
		return
	fi
	tries=0
	while [ "$tries" -lt 30 ]; do
		docker kill --signal "$1" "$runner_name" >/dev/null 2>&1 && return
		kill -0 "$pid" 2>/dev/null || return
		sleep 0.5
		tries=$((tries + 1))
	done
	# compose's process group when it has one of its own (below), else compose.
	kill -INT -- "-$pid" 2>/dev/null || kill -INT "$pid" 2>/dev/null || true
}
# again: wait returned because a trapped signal came, not because compose
# exited, so it must be waited for again (the runner is on its way out).
# The traps are set before compose starts: a signal in between would
# otherwise kill this script with compose left running and no `down`.
again=""
trap 'forward INT; again=1' INT
trap 'forward TERM; again=1' TERM
set +e
# docker compose is spelled out, not called through compose(): a function in
# the background is a subshell, and $! would be that subshell's pid, which a
# signal does not stop, rather than compose's.
# shellcheck disable=SC2086 # runner_args is a word list on purpose
if [ -t 0 ] && [ -t 1 ]; then
	# A terminal: compose puts it in raw mode, so Ctrl-C is a keystroke that
	# reaches the runner through its own terminal, and no one gets a signal.
	# The runner redraws its job lines in place. compose stays in this
	# script's process group, the terminal's foreground one, and is given the
	# terminal as its stdin (a background job's would be /dev/null); running
	# it in the background only lets a SIGTERM to this script (a timeout
	# wrapper, a service manager) be forwarded while it runs.
	docker compose --project-directory "$here" -f "$here/compose.yaml" --profile runner \
		run --rm --name "$runner_name" demo $runner_args <&0 &
	pid=$!
else
	# No terminal (CI, a pipe, the live test): the runner prints one plain
	# line per event. A Ctrl-C, or a supervisor's SIGINT, goes to this
	# script's whole process group, and compose, under -T, answers it by
	# exiting at once and removing the container, output and all (a Go
	# program takes back a SIGINT a script's background job would ignore).
	# So compose runs in a process group of its own (set -m), which such a
	# signal does not reach, with no stdin (the runner reads none, and a
	# background group reading a terminal would be stopped).
	set -m
	docker compose --project-directory "$here" -f "$here/compose.yaml" --profile runner \
		run --rm --name "$runner_name" -T demo $runner_args </dev/null &
	pid=$!
	set +m
fi
[ -z "$pending" ] || forward "$pending"
again=1
while [ -n "$again" ]; do
	again=""
	wait "$pid"
	code=$?
done
trap - INT TERM
set -e

if [ -n "$keep" ]; then
	# The runner reconnects KissMirror on every way out; this covers the one it
	# cannot, being killed outright. Connecting a connected container fails,
	# harmlessly.
	docker network connect kissmirror-demo-egress kissmirror-demo >/dev/null 2>&1 || true
	echo "KissMirror is still running: http://localhost:$KISSMIRROR_DEMO_PORT/ (./demo/run.sh down removes it)"
	echo "summary: $here/out/summary.json"
	exit "$code"
fi
echo "summary: $here/out/summary.json"

# In a terminal, the stack stays up until the person says so: the dashboard
# still shows the run's figures, and a demo that tears itself down the moment
# the scoreboard appears leaves nothing to look at. Enter, or Ctrl-C, ends it;
# both remove everything. Without a terminal (CI, a pipe, the live test)
# nobody could answer, so the stack goes at once, as with no prompt at all.
if [ -t 0 ] && [ -t 1 ]; then
	# The runner reconnected KissMirror on its way out; this covers the one way
	# out it cannot see, being killed outright. Connecting a connected
	# container fails, harmlessly.
	docker network connect kissmirror-demo-egress kissmirror-demo >/dev/null 2>&1 || true
	trap 'echo; echo "stopping the demo…"; down || true; exit "$code"' INT TERM
	printf '\nThe dashboard is still up: http://localhost:%s/\nPress Enter to stop the demo and remove everything. ' "$KISSMIRROR_DEMO_PORT"
	read -r _ || true
	trap - INT TERM
	echo "stopping the demo…"
fi
# The run's exit code is the runner's; a stack that would not go away is
# said, not turned into another code.
down || true
exit "$code"
