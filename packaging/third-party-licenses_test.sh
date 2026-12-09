#!/bin/sh
# Tests packaging/third-party-licenses.sh (run by `make scripts-test`): the
# file it writes carries the licence of Go itself and of every module linked
# into the binary, and the script refuses a module that ships no licence.
set -eu
cd "$(dirname "$0")/.."
fail() {
	echo "FAIL: $*" >&2
	exit 1
}
out=$(mktemp)
trap 'rm -f "$out"' EXIT

sh packaging/third-party-licenses.sh >"$out" || fail "the script failed"
grep -q '^== Go standard library' "$out" || fail "no section for Go itself"
grep -q '^== github.com/xi2/xz' "$out" || fail "no section for the xz code in internal/xz"
for mod in $(go list -deps -f '{{if .Module}}{{if not .Module.Main}}{{.Module.Path}}{{end}}{{end}}' ./cmd/kissmirror | sort -u); do
	grep -q "^== $mod " "$out" || fail "no section for $mod"
done
grep -q '^== github.com/zone33hq/kissmirror' "$out" && fail "the project's own module is listed"
# A module with no licence file stops the release: its terms are unknown.
THIRD_PARTY_LICENSES_EXTRA_MODULE=example.com/unlicensed@v0.0.0=$(mktemp -d) \
	sh packaging/third-party-licenses.sh >/dev/null 2>&1 && fail "a module with no licence was accepted"
echo "ok third-party-licenses"
