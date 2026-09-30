#!/bin/sh
# After install or upgrade (CI spec §5.3). A first install starts nothing: a
# network service should start once an administrator has read its
# configuration. An upgrade restarts the service only if it was running.
set -e
command -v systemctl >/dev/null || exit 0
systemctl daemon-reload >/dev/null 2>&1 || true
# deb passes "configure" and the old version on upgrade; rpm passes the count
# of installed copies, 2 or more on upgrade.
case "$1" in
configure) upgrade=${2:+yes} ;;
[0-9]*) [ "$1" -ge 2 ] && upgrade=yes ;;
esac
if [ "$upgrade" = yes ]; then
	systemctl try-restart kissmirror.service >/dev/null 2>&1 || true
else
	echo "KissMirror is installed. Review /etc/kissmirror/kissmirror.yaml, then:"
	echo "  systemctl enable --now kissmirror"
fi
