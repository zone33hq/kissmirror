#!/bin/sh
# Before install or upgrade: the account the service runs as (CI spec §5.3).
set -e
if ! getent group kissmirror >/dev/null; then
	groupadd --system kissmirror
fi
if ! getent passwd kissmirror >/dev/null; then
	useradd --system --gid kissmirror --home-dir /var/lib/kissmirror --no-create-home \
		--shell /usr/sbin/nologin --comment "KissMirror" kissmirror
fi
