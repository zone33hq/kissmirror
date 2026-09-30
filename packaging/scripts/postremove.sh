#!/bin/sh
# After removal. The data directory stays, purge included: it holds the audit
# log and the identities, which cannot be fetched again (CI spec §5.3).
set -e
case "$1" in
purge | 0)
	if [ -d /var/lib/kissmirror ]; then
		echo "KissMirror's data stays in /var/lib/kissmirror (the cache, the identities, the audit log). Delete it with rm -r when you no longer need it."
	fi
	;;
esac
if command -v systemctl >/dev/null; then
	systemctl daemon-reload >/dev/null 2>&1 || true
fi
