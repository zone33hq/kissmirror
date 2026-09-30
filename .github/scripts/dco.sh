#!/bin/sh
# Every commit of a pull request carries a Signed-off-by trailer (CONTRIBUTING.md,
# CI spec §3.1): dco.sh <base commit> <head commit>. Merge commits are exempt.
set -eu
missing=$(git log --no-merges --format='%h%x09%(trailers:key=Signed-off-by,valueonly,separator=%x2C)%x09%s' "$1..$2" |
	awk -F '\t' '$2 == "" { print "  " $1 " " $3 }')
if [ -n "$missing" ]; then
	echo "These commits have no Signed-off-by line (git commit -s; see CONTRIBUTING.md):"
	echo "$missing"
	exit 1
fi
echo "Every commit is signed off."
