#!/bin/sh
# Tests of release-lib.sh: `make scripts-test`.
set -u
# shellcheck source=.github/scripts/release-lib.sh
. "$(dirname "$0")/release-lib.sh"
fails=0
ok() { # description, then the command that must succeed
	d=$1; shift
	if ! "$@" >/dev/null 2>&1; then echo "FAIL: $d"; fails=$((fails + 1)); fi
}
no() { # description, then the command that must fail
	d=$1; shift
	if "$@" >/dev/null 2>&1; then echo "FAIL: $d"; fails=$((fails + 1)); fi
}
eq() { # description, got, want
	[ "$2" = "$3" ] || { echo "FAIL: $1: got '$2', want '$3'"; fails=$((fails + 1)); }
}

eq "a stable tag" "$(tag_version v0.1.0)" 0.1.0
eq "an rc tag" "$(tag_version v1.2.3-rc.4)" 1.2.3-rc.4
no "a tag without v" tag_version 0.1.0
no "a leading zero" tag_version v0.01.0
no "an rc without a number" tag_version v0.1.0-rc
no "an rc.0" tag_version v0.1.0-rc.0
no "another suffix" tag_version v0.1.0-beta.1
no "a fourth part" tag_version v0.1.0.1

log=$(mktemp)
cat >"$log" <<'CL'
# Changelog

## [Unreleased]

### Added

- next thing

## [0.2.0] - 2026-11-01

### Fixed

- a fix

## [0.1.0] - 2026-10-01

## [0.0.9] - 2026-09-30

- old
CL
eq "a section's body" "$(changelog_section 0.2.0 "$log" | grep -c 'a fix')" 1
no "the next section is not included" sh -c ". $(dirname "$0")/release-lib.sh; changelog_section 0.2.0 $log | grep -q old"
no "an empty section" changelog_section 0.1.0 "$log"
no "a missing section" changelog_section 0.3.0 "$log"
no "a prefix of another version" changelog_section 0.2 "$log"
rm -f "$log"

tags='v0.1.0
v0.2.0
v0.2.1
v1.0.0
v1.1.0-rc.1'
ok "a new highest" sh -c "printf '%s\n' '$tags' | { . $(dirname "$0")/release-lib.sh; is_highest 1.0.1; }"
no "a patch of an older minor" sh -c "printf '%s\n' '$tags' | { . $(dirname "$0")/release-lib.sh; is_highest 0.2.2; }"
ok "the highest of its major" sh -c "printf '%s\n' '$tags' | { . $(dirname "$0")/release-lib.sh; is_highest 0.2.2 0; }"
no "an older patch of its major" sh -c "printf '%s\n' '$tags' | { . $(dirname "$0")/release-lib.sh; is_highest 0.1.1 0; }"
no "an rc" sh -c "printf '%s\n' '$tags' | { . $(dirname "$0")/release-lib.sh; is_highest 1.1.0-rc.2; }"
ok "the tag itself already listed" sh -c "printf '%s\n' '$tags' | { . $(dirname "$0")/release-lib.sh; is_highest 1.0.0; }"
ok "no tags at all" sh -c "printf '' | { . $(dirname "$0")/release-lib.sh; is_highest 0.1.0; }"
ok "10 sorts after 9" sh -c "printf 'v0.9.0\n' | { . $(dirname "$0")/release-lib.sh; is_highest 0.10.0; }"

[ "$fails" -eq 0 ] && echo "release-lib: all passed"
exit "$fails"
