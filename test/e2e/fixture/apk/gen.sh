#!/usr/bin/env bash
# Regenerates the signed apk repositories of the offline client matrix (apk
# spec §8.1). It is run by hand, and its output is committed next to it, so
# that the test suite needs no crypto library and no network: `bash gen.sh`
# here, then `git add -A .`.
#
# Everything is built in a pinned Alpine container with Alpine's own tools.
# The packages are made the way abuild's create_apks makes them (GNU tar in
# POSIX format, abuild-tar --hash for the data part and --cut for the
# control part, gzip -n -9, the datahash of the data part appended to
# .PKGINFO, abuild-sign on the control part, then the two concatenated);
# the Wolfi form's packages are left unsigned, as melange leaves Wolfi's
# and Chainguard's: two gzip members, control then data (apk spec §4.5);
# APKBUILD's own machinery is left out, since it builds for the machine's
# architecture only and these packages are two shell scripts and a data
# file. The indexes are `apk index` (apk-tools 2, which writes the v2 index
# both upstreams publish) signed by abuild-sign: RSA (SHA-1) for the Alpine
# form, RSA256 for the Wolfi form. The output is deterministic where the
# tools allow it (SOURCE_DATE_EPOCH, gzip -n); the signing key is not: each
# run makes a new one, which is harmless since the key, the signatures and
# the repositories are committed together, and only the public half is.
#
# What it writes, beside this script:
#
#   kissmirror-test.rsa.pub        the public key, the name apk looks for in
#                                  /etc/apk/keys/ (every signature names it)
#   packages/<form>/<arch>/*.apk   every package file of both generations,
#                                  arch x86_64 and aarch64: form alpine
#                                  signed, form wolfi unsigned
#   g1/, g2/                       the indexes of the two generations:
#     alpine/<arch>/APKINDEX.tar.gz  the Alpine form, .SIGN.RSA.
#     wolfi/<arch>/APKINDEX.tar.gz   the Wolfi form, .SIGN.RSA256.
#   empty/APKINDEX.tar.gz          an index with no package, the Alpine
#                                  form: what a section with nothing for the
#                                  matrix (community) serves
#   tampered/<form>/x86_64/km-hello-1.0-r0.apk
#                                  that package with one byte of its data
#                                  part flipped: same size, same control
#                                  part (so the index's Q1 still matches), a
#                                  datahash that no longer does
#
# The packages: km-hello (arch-specific) prints
# "KM-APK-OK <generation> <arch> data=<km-data's version>" and depends on
# km-data (noarch), which holds its own version. g1 is km-hello 1.0-r0 and
# km-data 1.0-r0; g2 adds km-hello 1.0-r1 and drops 1.0-r0, as a push to an
# Alpine or Wolfi repository does, with km-data unchanged.
set -euo pipefail

# alpine:3.22, the manifest-list digest taken on 2026-09-25 with
#   docker buildx imagetools inspect alpine:3.22 --format '{{.Manifest.Digest}}'
# It is the digest of the matrix's Alpine 3.22 rows, and its apk-tools 2 is
# what writes a v2 index: apk-tools 3 (Alpine 3.23 and later) writes v3.
IMAGE="alpine@sha256:5291449c3df73caf6ed85e649dec1b9e818b39a5d8c871e97afc13e9cd5e8fa8"

# The two generations' dates: g2 is a day after g1.
G1_EPOCH=1767225600 # 2026-01-01T00:00:00Z
G2_EPOCH=1767312000 # 2026-01-02T00:00:00Z

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

if [ "${1:-}" != "--inside" ]; then
  exec docker run --rm -v "$HERE:/fixture" -e HOST_UID="$(id -u)" -e HOST_GID="$(id -g)" \
    "$IMAGE" sh -c 'apk add -q bash >/dev/null && exec bash /fixture/gen.sh --inside'
fi

# ---------------------------------------------------------------- in the container

apk add -q abuild tar openssl >/dev/null
export LC_ALL=C TZ=UTC

WORK=/work
OUT="$WORK/out"
rm -rf "$WORK"
mkdir -p "$OUT"

KEYNAME=kissmirror-test.rsa.pub
PRIV="$WORK/kissmirror-test.rsa"
openssl genrsa -out "$PRIV" 2048 2>/dev/null
openssl rsa -in "$PRIV" -pubout -out "$OUT/$KEYNAME" 2>/dev/null
# apk index reads the packages' signatures: it trusts the key like apk add
# would.
cp "$OUT/$KEYNAME" /etc/apk/keys/

ARCHES="x86_64 aarch64"

# abuild-tar exits 1 at the end of its input whatever it wrote, and abuild's
# pipelines ignore it (they run without pipefail): so do these, and the
# parts are read back with tar below instead.

# tarball: abuild's apk_tar, the files named on stdin, NUL-separated.
tarball() {
  tar --format=posix \
    --pax-option=exthdr.name=%d/PaxHeaders/%f,atime:=0,ctime:=0 \
    --mtime="@$SOURCE_DATE_EPOCH" --owner=0 --group=0 --numeric-owner \
    --no-recursion --null -f - -c -T -
}

# package <form> <name> <version> <arch> <gen> <out dir>: one .apk, as
# abuild's create_apks makes it; the wolfi form is not signed.
package() {
  local form=$1 name=$2 ver=$3 arch=$4 gen=$5 out=$6 dir root size
  dir="$WORK/build/$form/$name-$ver-$arch"
  root="$dir/root"
  rm -rf "$dir"
  mkdir -p "$root"
  if [ "$name" = km-hello ]; then
    mkdir -p "$root/usr/bin"
    cat >"$root/usr/bin/km-hello" <<EOF
#!/bin/sh
echo "KM-APK-OK $gen $arch data=\$(cat /usr/share/km-data/version)"
EOF
    chmod 755 "$root/usr/bin/km-hello"
  else
    mkdir -p "$root/usr/share/km-data"
    echo "$ver" >"$root/usr/share/km-data/version"
  fi
  find "$root" -exec touch -h -d "@$SOURCE_DATE_EPOCH" {} +
  size=$(find "$root" -type f -exec cat {} + | wc -c)

  (set +o pipefail && cd "$root" && find usr -print0 | sort -z | tarball | abuild-tar --hash | gzip -n -9 >"$dir/data.tar.gz")
  tar -tzf "$dir/data.tar.gz" >/dev/null
  {
    echo "# Generated by KissMirror's test/e2e/fixture/apk/gen.sh"
    echo "pkgname = $name"
    echo "pkgver = $ver"
    if [ "$name" = km-hello ]; then
      echo "pkgdesc = KissMirror apk fixture: prints KM-APK-OK and the repository generation it came from"
    else
      echo "pkgdesc = KissMirror apk fixture: the data km-hello reads"
    fi
    echo "url = https://github.com/zone33hq/kissmirror"
    echo "builddate = $SOURCE_DATE_EPOCH"
    echo "packager = KissMirror test repository <nobody@invalid>"
    echo "size = $size"
    echo "arch = $arch"
    echo "origin = $name"
    echo "license = MIT"
    [ "$name" = km-hello ] && echo "depend = km-data"
    echo "datahash = $(sha256sum "$dir/data.tar.gz" | cut -d' ' -f1)"
  } >"$dir/.PKGINFO"
  touch -h -d "@$SOURCE_DATE_EPOCH" "$dir/.PKGINFO"
  (set +o pipefail && cd "$dir" && printf '.PKGINFO\0' | tarball | abuild-tar --cut | gzip -n -9 >control.tar.gz)
  tar -tzf "$dir/control.tar.gz" .PKGINFO >/dev/null
  [ "$form" = wolfi ] || abuild-sign -q -k "$PRIV" -p "$KEYNAME" "$dir/control.tar.gz"
  mkdir -p "$out"
  cat "$dir/control.tar.gz" "$dir/data.tar.gz" >"$out/$name-$ver.apk"
  # Where the data part starts, for the tampered copy.
  stat -c %s "$dir/control.tar.gz" >"$dir/data.offset"
}

# index <out file> <arch> <sigtype> <description> <package files...>:
# APKINDEX.tar.gz, signed. A noarch package is listed under the directory's
# architecture (--rewrite-arch, as abuild's own index step does): apk looks
# for a package file under <repository>/<A>/, so an entry that kept A:noarch
# would send it to a noarch/ directory no repository has.
index() {
  local out=$1 arch=$2 sigtype=$3 desc=$4
  shift 4
  mkdir -p "$(dirname "$out")"
  apk index -q --allow-untrusted --rewrite-arch "$arch" -o "$out" -d "$desc" "$@"
  abuild-sign -q -k "$PRIV" -p "$KEYNAME" -t "$sigtype" "$out"
}

# The packages, both generations and both forms: km-data 1.0-r0 is built
# once per form, for g1's date, and g2 keeps it.
FORMS="alpine wolfi"
for form in $FORMS; do
  export SOURCE_DATE_EPOCH=$G1_EPOCH
  for arch in $ARCHES; do
    package "$form" km-hello 1.0-r0 "$arch" g1 "$OUT/packages/$form/$arch"
  done
  package "$form" km-data 1.0-r0 noarch g1 "$WORK/noarch/$form"
  export SOURCE_DATE_EPOCH=$G2_EPOCH
  for arch in $ARCHES; do
    package "$form" km-hello 1.0-r1 "$arch" g2 "$OUT/packages/$form/$arch"
    # A noarch package sits in every architecture's directory, as Alpine's do.
    cp "$WORK/noarch/$form/km-data-1.0-r0.apk" "$OUT/packages/$form/$arch/"
  done
done

# The indexes: g1 lists 1.0-r0 of km-hello, g2 1.0-r1 alone.
for gen in g1 g2; do
  case $gen in
    g1) export SOURCE_DATE_EPOCH=$G1_EPOCH rel=1.0-r0 ;;
    g2) export SOURCE_DATE_EPOCH=$G2_EPOCH rel=1.0-r1 ;;
  esac
  for arch in $ARCHES; do
    files=("$OUT/packages/alpine/$arch/km-hello-$rel.apk" "$OUT/packages/alpine/$arch/km-data-1.0-r0.apk")
    index "$OUT/$gen/alpine/$arch/APKINDEX.tar.gz" "$arch" RSA "KissMirror apk fixture $gen (Alpine form)" "${files[@]}"
    files=("$OUT/packages/wolfi/$arch/km-hello-$rel.apk" "$OUT/packages/wolfi/$arch/km-data-1.0-r0.apk")
    index "$OUT/$gen/wolfi/$arch/APKINDEX.tar.gz" "$arch" RSA256 "KissMirror apk fixture $gen (Wolfi form)" "${files[@]}"
  done
done
export SOURCE_DATE_EPOCH=$G1_EPOCH
index "$OUT/empty/APKINDEX.tar.gz" x86_64 RSA "KissMirror apk fixture: no package"

# The tampered copies: one byte in the middle of the data part flipped.
for form in $FORMS; do
  mkdir -p "$OUT/tampered/$form/x86_64"
  bad="$OUT/tampered/$form/x86_64/km-hello-1.0-r0.apk"
  cp "$OUT/packages/$form/x86_64/km-hello-1.0-r0.apk" "$bad"
  start=$(cat "$WORK/build/$form/km-hello-1.0-r0-x86_64/data.offset")
  len=$(stat -c %s "$WORK/build/$form/km-hello-1.0-r0-x86_64/data.tar.gz")
  off=$((start + len / 2))
  byte=$(od -An -tu1 -j "$off" -N1 "$bad" | tr -d ' ')
  printf "$(printf '\\%03o' $((byte ^ 255)))" | dd of="$bad" bs=1 seek="$off" conv=notrunc 2>/dev/null
done

find "$OUT" -exec touch -h -d "@$G1_EPOCH" {} +
rm -rf /fixture/packages /fixture/g1 /fixture/g2 /fixture/empty /fixture/tampered /fixture/"$KEYNAME"
cp -a "$OUT/." /fixture/
chown -R "$HOST_UID:$HOST_GID" /fixture/packages /fixture/g1 /fixture/g2 /fixture/empty /fixture/tampered /fixture/"$KEYNAME"
echo "gen.sh: wrote $(find "$OUT" -type f | wc -l) files, $(du -sk "$OUT" | cut -f1) KiB"
