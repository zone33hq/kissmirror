# shellcheck shell=sh
# Functions of the release gate (CI spec §4.1), sourced by release-gate.sh and
# by release-lib_test.sh. POSIX sh plus GNU sort -V, which the runners have.

# tag_version prints X.Y.Z or X.Y.Z-rc.N for a release tag, and fails for any
# other name.
tag_version() {
	echo "$1" | grep -Eq '^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-rc\.[1-9][0-9]*)?$' || return 1
	echo "${1#v}"
}

# changelog_section prints the body of CHANGELOG.md's `## [<version>]` section
# (file $2), up to the next `## [` heading, and fails when it is missing or
# empty.
changelog_section() {
	body=$(awk -v head="## [$1]" '
		/^## \[/ { if (found) exit; if (index($0, head) == 1) { found = 1; next } }
		found' "$2")
	[ -n "$(echo "$body" | tr -d '[:space:]')" ] || return 1
	echo "$body"
}

# is_highest succeeds when version $1 is at least every stable version among
# the tags on stdin, and is stable itself. With a major $2, only that major's
# tags count. An -rc is never the highest.
is_highest() {
	case "$1" in *-*) return 1 ;; esac
	top=$(grep -E '^v[0-9]+\.[0-9]+\.[0-9]+$' | sed 's/^v//' |
		{ if [ -n "${2:-}" ]; then grep -E "^$2\." || true; else cat; fi; } |
		{ cat; echo "$1"; } | sort -V | tail -n 1)
	[ "$top" = "$1" ]
}
