#!/bin/sh
# Before removal, not before an upgrade: stop and disable the service.
set -e
command -v systemctl >/dev/null || exit 0
# deb passes "remove"; rpm passes 0 when no copy stays installed.
case "$1" in
remove | 0) systemctl disable --now kissmirror.service >/dev/null 2>&1 || true ;;
esac
