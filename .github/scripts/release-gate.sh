#!/bin/sh
# The release gate (CI spec §4.1, job 1): refuses a tag that is not a release
# tag, whose commit is on neither main nor a release/X.Y branch, whose commit
# ci.yml has not passed, or whose notes are missing from CHANGELOG.md. It
# writes the notes to release-notes.md and, to GITHUB_OUTPUT, version,
# prerelease, latest and move_major (§4.3).
# Needs a full clone, GITHUB_REF_NAME, GITHUB_SHA, GITHUB_REPOSITORY, GH_TOKEN.
set -eu
# shellcheck source=.github/scripts/release-lib.sh
. "$(dirname "$0")/release-lib.sh"
refuse() {
	echo "::error::$*"
	exit 1
}

tag=$GITHUB_REF_NAME
version=$(tag_version "$tag") || refuse "$tag is not a release tag: vX.Y.Z or vX.Y.Z-rc.N"

git fetch --quiet origin '+refs/heads/main:refs/remotes/origin/main' '+refs/heads/release/*:refs/remotes/origin/release/*'
git branch --remotes --contains "$GITHUB_SHA" --format '%(refname:short)' |
	grep -Eq '^origin/(main|release/[0-9]+\.[0-9]+)$' ||
	refuse "$tag points at $GITHUB_SHA, which is on neither main nor a release/X.Y branch"

passed=$(gh api "repos/$GITHUB_REPOSITORY/actions/workflows/ci.yml/runs?head_sha=$GITHUB_SHA&status=success&per_page=1" --jq .total_count)
[ "$passed" -gt 0 ] || refuse "ci.yml has not passed on $GITHUB_SHA: push the commit, wait for a green run, then tag"

# A release's notes are its own section; an -rc's are what is still under
# Unreleased, since its version is not final yet (RELEASING.md).
case "$version" in
*-rc.*) section=Unreleased ;;
*) section=$version ;;
esac
changelog_section "$section" CHANGELOG.md >release-notes.md ||
	refuse "CHANGELOG.md has no section '## [$section]' with entries"

latest=false
move_major=false
if git tag --list 'v*' | is_highest "$version"; then latest=true; fi
if git tag --list 'v*' | is_highest "$version" "${version%%.*}"; then move_major=true; fi
case "$version" in *-*) prerelease=true ;; *) prerelease=false ;; esac

{
	echo "version=$version"
	echo "prerelease=$prerelease"
	echo "latest=$latest"
	echo "move_major=$move_major"
} >>"$GITHUB_OUTPUT"
echo "Releasing $version (prerelease $prerelease, latest $latest, moves ${version%%.*}: $move_major)."
