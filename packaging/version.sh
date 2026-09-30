#!/bin/sh
# The version of a build that is not a release (CI spec §4.5): `git describe`
# without its v, such as 0.1.0-12-g84a4642, or 0.0.0-<short commit> before the
# first tag. Packages need a version that starts with a digit.
set -eu
if v=$(git describe --tags --match 'v[0-9]*' 2>/dev/null); then
	echo "${v#v}"
else
	echo "0.0.0-$(git rev-parse --short HEAD)"
fi
