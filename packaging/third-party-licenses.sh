#!/bin/sh
# Prints THIRD_PARTY_LICENSES: the licence texts of Go's standard library and
# of every module linked into ./cmd/kissmirror, which their BSD, MIT and
# Apache terms ask a binary distribution to carry. GoReleaser runs it before
# a build (.goreleaser.yaml); the archives, the packages and the image ship
# its output beside LICENSE and NOTICE. A linked module with no licence file
# stops the release: its terms would be unknown.
#
# THIRD_PARTY_LICENSES_EXTRA_MODULE=path@version=dir adds one module, for the
# script's own test.
set -eu
cd "$(dirname "$0")/.."

section() {
	printf '\n== %s\n\n' "$1"
}

modules=$(go list -deps -f '{{if .Module}}{{if not .Module.Main}}{{with .Module.Replace}}{{.Path}} {{.Version}} {{.Dir}}{{else}}{{.Module.Path}} {{.Module.Version}} {{.Module.Dir}}{{end}}{{end}}{{end}}' ./cmd/kissmirror | sort -u)
if [ -n "${THIRD_PARTY_LICENSES_EXTRA_MODULE:-}" ]; then
	extra=$THIRD_PARTY_LICENSES_EXTRA_MODULE
	modules="$modules
${extra%%@*} $(echo "${extra#*@}" | cut -d= -f1) ${extra#*=}"
fi

echo "Third-party software in KissMirror's binary, with its licences."
echo "KissMirror itself: see LICENSE and NOTICE."
section "Go standard library $(go env GOVERSION)"
# Go's own distribution has LICENSE in GOROOT; Homebrew's keeps it one level up.
goroot=$(go env GOROOT)
for f in "$goroot/LICENSE" "$goroot/../LICENSE"; do
	if [ -f "$f" ]; then
		cat "$f"
		golicense=$f
		break
	fi
done
[ -n "${golicense:-}" ] || {
	echo "third-party-licenses: no LICENSE for Go in $goroot" >&2
	exit 1
}

# Code kept in this repository under its own licence.
section "github.com/xi2/xz, modified, in internal/xz"
cat internal/xz/LICENSE

echo "$modules" | while read -r path version dir; do
	[ -n "$path" ] || continue
	files=$(find "$dir" -maxdepth 1 -type f \( -iname 'LICENSE*' -o -iname 'LICENCE*' -o -iname 'COPYING*' -o -iname 'NOTICE*' -o -iname 'UNLICENSE*' \) | sort)
	if [ -z "$files" ]; then
		echo "third-party-licenses: $path $version has no licence file in $dir" >&2
		exit 1
	fi
	section "$path $version"
	for f in $files; do
		cat "$f"
		echo
	done
done
