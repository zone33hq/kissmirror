#!/bin/sh
# The package tests (CI spec §5.4), run as root inside a distribution's image:
#   packaging/test.sh <kissmirror .deb or .rpm>
# `make package-test` runs it in each supported image against dist/. It
# installs systemd's tools for `systemd-analyze verify`, so it needs the
# distribution's repositories.
set -eu

pkg=$1
fail() {
	echo "FAIL: $*" >&2
	exit 1
}
step() { echo "--- $*"; }
# Any command that fails stops the script (set -e); say which package failed.
report() {
	status=$?
	[ "$status" -eq 0 ] || echo "FAIL: $pkg (exit $status)" >&2
}
trap report EXIT

case "$pkg" in
*.deb)
	export DEBIAN_FRONTEND=noninteractive
	apt-get update -qq >/dev/null
	apt-get install -y -qq systemd >/dev/null
	install() { dpkg -i "$1" >/dev/null; }
	remove() { dpkg --purge kissmirror >/dev/null; }
	;;
*.rpm)
	dnf install -y -q systemd >/dev/null
	install() { rpm -U --replacepkgs "$1" >/dev/null; }
	remove() { rpm -e kissmirror >/dev/null; }
	;;
*) fail "$pkg is neither a .deb nor an .rpm" ;;
esac

step "install $pkg"
install "$pkg"

step "the account"
getent group kissmirror >/dev/null || fail "no kissmirror group"
entry=$(getent passwd kissmirror) || fail "no kissmirror user"
[ "$(echo "$entry" | cut -d: -f6)" = /var/lib/kissmirror ] || fail "home is not /var/lib/kissmirror: $entry"
case "$(echo "$entry" | cut -d: -f7)" in
*/nologin) ;;
*) fail "the kissmirror user has a login shell: $entry" ;;
esac

step "files, owners and modes"
check() { # path mode owner
	[ -f "$1" ] || fail "$1 is missing"
	got=$(stat -c '%a %U:%G' "$1")
	[ "$got" = "$2 $3" ] || fail "$1 is $got, want $2 $3"
}
check /usr/bin/kissmirror 755 root:root
check /usr/lib/systemd/system/kissmirror.service 644 root:root
check /etc/kissmirror/kissmirror.yaml 644 root:root

step "the binary and the shipped configuration"
kissmirror version
kissmirror config check /etc/kissmirror/kissmirror.yaml >/dev/null || fail "the shipped configuration does not check"

step "the unit"
systemd-analyze verify /usr/lib/systemd/system/kissmirror.service

step "an upgrade keeps an edited configuration"
echo "# edited by packaging/test.sh" >>/etc/kissmirror/kissmirror.yaml
install "$pkg"
grep -q 'edited by packaging/test.sh' /etc/kissmirror/kissmirror.yaml || fail "the upgrade replaced the edited configuration"

step "removal keeps the data directory"
mkdir -p /var/lib/kissmirror/audit
touch /var/lib/kissmirror/audit/marker
remove
[ ! -e /usr/bin/kissmirror ] || fail "the binary is still there after removal"
[ -e /var/lib/kissmirror/audit/marker ] || fail "removal deleted the data directory"

echo "PASS: $pkg"
