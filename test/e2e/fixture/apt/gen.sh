#!/usr/bin/env bash
# Regenerates the signed apt archive of the offline client matrix (apt spec
# §9.2). It is run by hand, and its output is committed next to it, so that the
# test suite needs no OpenPGP library and no network: `bash gen.sh` here, then
# `git add -A .`.
#
# Everything is built in a pinned Debian container with Debian's own tools:
# dpkg-deb for the binary packages, dpkg-source for the source package,
# dpkg-scanpackages and dpkg-scansources for the indexes, apt-ftparchive for
# Release and gpg for the signatures. The output is deterministic where the
# tools allow it (SOURCE_DATE_EPOCH, fixed mtimes, gzip -n, a frozen gpg clock);
# the signing key is not: each run makes a new one, which is harmless since the
# key, the signatures and the archive are committed together.
#
# What it writes, beside this script:
#
#   test-key.asc, test-key.gpg   the public key, armored and binary (signed-by)
#   g1/, g2/                     two generations of the archive: g1 is version
#                                1.0, g2 is 1.1 as an archive push leaves it
#                                (the 1.0 package files and every by-hash
#                                object of g1 are still there)
#   g<n>/std/                    the common layout: dists/<suite>/main/... and
#                                pool/main/k/km-hello/..., suites kmtest and
#                                nodistro (NodeSource's), with Sources
#   g<n>/docker/                 Docker's layout: component stable, packages
#                                under dists/kmtest/pool/stable/<arch>/, no
#                                Sources
#   g<n>/flat/                   a flat repository (AI spec §4.1), as NVIDIA's
#                                CUDA repositories: InRelease, Release,
#                                Release.gpg and Packages beside the package
#                                files, which it names ./<file>; SHA256, no
#                                by-hash; Origin NVIDIA, Label NVIDIA CUDA;
#                                cuda-keyring holds the test key
#   g<n>/flat512/                the same, its release files listing SHA512
#                                only, as NVIDIA's container toolkit's
#
# The packages: km-hello (amd64 and arm64) prints
# "KM-APT-OK <generation> <arch> data=<generation>" and depends on km-data
# (arch all, the same version), which holds the generation it was built for;
# the source package km-hello (3.0 native) builds both. The Release files set
# Acquire-By-Hash: yes and no Valid-Until, so the committed archive never
# expires.
set -euo pipefail

# debian:trixie, the manifest-list digest taken on 2026-09-25 with
#   docker buildx imagetools inspect debian:trixie --format '{{.Manifest.Digest}}'
# It is the digest of the matrix's Debian 13 rows.
IMAGE="debian@sha256:9cc080028c43b27d2074d63a5f9caf7166d731494965616c1a6d2827a004585c"

# The two generations' dates: g2 is a day after g1, so that a client that
# moves from one to the other sees a newer Release, and both are in the past,
# so that apt never finds a Release "not valid yet".
G1_EPOCH=1767225600 # 2026-01-01T00:00:00Z
G2_EPOCH=1767312000 # 2026-01-02T00:00:00Z

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

if [ "${1:-}" != "--inside" ]; then
  exec docker run --rm -v "$HERE:/fixture" -e HOST_UID="$(id -u)" -e HOST_GID="$(id -g)" \
    "$IMAGE" bash /fixture/gen.sh --inside
fi

# ---------------------------------------------------------------- in the container

export DEBIAN_FRONTEND=noninteractive LC_ALL=C.UTF-8 TZ=UTC
apt-get -qq update >/dev/null
apt-get -qq install -y --no-install-recommends dpkg-dev apt-utils gnupg xz-utils >/dev/null

WORK=/work
rm -rf "$WORK"
mkdir -p "$WORK"
export GNUPGHOME="$WORK/gnupg"
mkdir -m 700 "$GNUPGHOME"

# gpg runs with its clock frozen at g1's date: the key's creation time and
# every signature's are then fixed, and ed25519 signatures are deterministic
# for a given key and text.
GPG=(gpg --batch --quiet --pinentry-mode loopback --passphrase '' --faked-system-time "${G1_EPOCH}!")
"${GPG[@]}" --quick-gen-key 'KissMirror test archive' ed25519 sign never

MAINT='KissMirror test archive <nobody@invalid>'

# stamp fixes the mtime of everything under a directory.
stamp() { find "$1" -exec touch -h -d "@$SOURCE_DATE_EPOCH" {} +; }

# binary <out dir> <package> <version> <arch> <gen>: one .deb.
binary() {
  local out=$1 pkg=$2 ver=$3 arch=$4 gen=$5 root
  root="$WORK/build/${pkg}_${ver}_${arch}"
  rm -rf "$root"
  mkdir -p "$root/DEBIAN"
  if [ "$pkg" = km-hello ]; then
    mkdir -p "$root/usr/bin"
    cat >"$root/usr/bin/km-hello" <<EOF
#!/bin/sh
echo "KM-APT-OK $gen $arch data=\$(cat /usr/share/km-data/generation)"
EOF
    chmod 755 "$root/usr/bin/km-hello"
    local depends="Depends: km-data (= $ver)"
    local desc="prints KM-APT-OK and the archive generation it came from"
  else
    mkdir -p "$root/usr/share/km-data"
    echo "$gen" >"$root/usr/share/km-data/generation"
    local depends=""
    local desc="the architecture-independent data km-hello reads"
  fi
  {
    echo "Package: $pkg"
    echo "Source: km-hello"
    echo "Version: $ver"
    echo "Architecture: $arch"
    echo "Maintainer: $MAINT"
    [ -n "$depends" ] && echo "$depends"
    echo "Section: misc"
    echo "Priority: optional"
    echo "Description: KissMirror apt fixture: $desc"
    echo " A package of the KissMirror offline client matrix. It is a few bytes"
    echo " of shell and data, signed by a test key that nothing else trusts."
  } >"$root/DEBIAN/control"
  chmod -R go-w "$root"
  stamp "$root"
  mkdir -p "$out"
  dpkg-deb --root-owner-group -Zxz --build "$root" "$out/${pkg}_${ver}_${arch}.deb" >/dev/null
}

# source <out dir> <version> <gen>: the km-hello source package, .dsc and
# .tar.xz.
source_pkg() {
  local out=$1 ver=$2 gen=$3 dir
  dir="$WORK/src/km-hello-$ver"
  rm -rf "$dir"
  mkdir -p "$dir/debian/source"
  echo "3.0 (native)" >"$dir/debian/source/format"
  cat >"$dir/debian/control" <<EOF
Source: km-hello
Section: misc
Priority: optional
Maintainer: $MAINT
Standards-Version: 4.7.0

Package: km-hello
Architecture: amd64 arm64
Depends: km-data (= \${binary:Version})
Description: KissMirror apt fixture: prints KM-APT-OK
 A package of the KissMirror offline client matrix.

Package: km-data
Architecture: all
Description: KissMirror apt fixture: the data km-hello reads
 A package of the KissMirror offline client matrix.
EOF
  cat >"$dir/debian/changelog" <<EOF
km-hello ($ver) kmtest; urgency=medium

  * Generation $gen of the KissMirror test archive.

 -- $MAINT  $(date -u -R -d "@$SOURCE_DATE_EPOCH")
EOF
  printf '#!/usr/bin/make -f\n%%:\n\tdh $@\n' >"$dir/debian/rules"
  chmod 755 "$dir/debian/rules"
  echo "KM-APT-OK $gen" >"$dir/README"
  stamp "$dir"
  (cd "$WORK/src" && dpkg-source --build "km-hello-$ver" >/dev/null)
  mkdir -p "$out"
  mv "$WORK/src/km-hello_$ver.dsc" "$WORK/src/km-hello_$ver.tar.xz" "$out/"
}

# compress <file>: the .gz and .xz variants beside the plain one, as an
# archive publishes them.
compress() {
  gzip -9nkf "$1"
  xz -9kf "$1"
}

# byhash <dir>: a by-hash copy of every index file of one directory.
byhash() {
  local dir=$1 f hex
  mkdir -p "$dir/by-hash/SHA256"
  for f in "$dir"/*; do
    [ -f "$f" ] || continue
    hex=$(sha256sum "$f" | cut -d' ' -f1)
    cp "$f" "$dir/by-hash/SHA256/$hex"
  done
}

# release <archive root> <suite> <component>: Release, InRelease and
# Release.gpg of one suite, then the by-hash copies of its indexes. Release is
# written before the by-hash directories exist, so that it lists each index
# once, by its path.
release() {
  local root=$1 suite=$2 comp=$3 dists
  dists="$root/dists/$suite"
  apt-ftparchive \
    -o APT::FTPArchive::Release::Origin=KissMirror \
    -o "APT::FTPArchive::Release::Label=KissMirror test archive" \
    -o "APT::FTPArchive::Release::Suite=$suite" \
    -o "APT::FTPArchive::Release::Codename=$suite" \
    -o "APT::FTPArchive::Release::Date=$(date -u -R -d "@$SOURCE_DATE_EPOCH" | sed 's/+0000$/UTC/')" \
    -o "APT::FTPArchive::Release::Architectures=amd64 arm64" \
    -o "APT::FTPArchive::Release::Components=$comp" \
    -o "APT::FTPArchive::Release::Description=KissMirror offline client matrix, generation $GEN" \
    -o APT::FTPArchive::Release::Acquire-By-Hash=yes \
    -o APT::FTPArchive::Release::SHA1=false \
    -o APT::FTPArchive::Release::SHA512=false \
    release "$dists" >"$WORK/Release"
  mv "$WORK/Release" "$dists/Release"
  "${GPG[@]}" --faked-system-time "${SOURCE_DATE_EPOCH}!" --digest-algo SHA512 \
    --clearsign -o "$dists/InRelease" "$dists/Release"
  "${GPG[@]}" --faked-system-time "${SOURCE_DATE_EPOCH}!" --digest-algo SHA512 \
    --armor --detach-sign -o "$dists/Release.gpg" "$dists/Release"
  local d
  for d in "$dists/$comp"/*/; do
    byhash "${d%/}"
  done
}

# cuda_keyring <out dir>: NVIDIA's cuda-keyring as the CUDA guide reads it,
# the archive key, binary, at /usr/share/keyrings/cuda-archive-keyring.gpg.
# It is built with g1's date in both generations, so that its bytes never
# change under its name.
cuda_keyring() {
  local root="$WORK/build/cuda-keyring"
  rm -rf "$root"
  mkdir -p "$root/DEBIAN" "$root/usr/share/keyrings"
  "${GPG[@]}" --export 'KissMirror test archive' >"$root/usr/share/keyrings/cuda-archive-keyring.gpg"
  {
    echo "Package: cuda-keyring"
    echo "Version: 1.1-1"
    echo "Architecture: all"
    echo "Maintainer: $MAINT"
    echo "Section: misc"
    echo "Priority: optional"
    echo "Description: KissMirror apt fixture: the test archive key, as cuda-keyring"
    echo " The key of the KissMirror offline client matrix's archive."
  } >"$root/DEBIAN/control"
  chmod -R go-w "$root"
  find "$root" -exec touch -h -d "@$G1_EPOCH" {} +
  SOURCE_DATE_EPOCH=$G1_EPOCH dpkg-deb --root-owner-group -Zxz --build "$root" "$1/cuda-keyring_1.1-1_all.deb" >/dev/null
}

# flat <dir> <algo> <origin> <label> [keyring]: a flat repository of this
# generation's binary packages, its release files listing <algo> (SHA256 or
# SHA512) only beside MD5Sum, as NVIDIA's do, under the Origin and Label
# given (CUDA's say NVIDIA and NVIDIA CUDA, which the CUDA guide's pin
# matches), with cuda-keyring when asked. apt-ftparchive hashes the index
# files of the directory, not its package files.
flat() {
  local dir=$1 algo=$2 origin=$3 label=$4
  mkdir -p "$dir"
  cp "$pool"/*.deb "$dir/"
  if [ "${5:-}" = keyring ]; then cuda_keyring "$dir"; fi
  (cd "$dir" && dpkg-scanpackages --multiversion . 2>/dev/null) >"$WORK/Packages"
  mv "$WORK/Packages" "$dir/Packages"
  compress "$dir/Packages"
  local sha256=false sha512=false
  if [ "$algo" = SHA256 ]; then sha256=true; else sha512=true; fi
  apt-ftparchive \
    -o "APT::FTPArchive::Release::Origin=$origin" \
    -o "APT::FTPArchive::Release::Label=$label" \
    -o "APT::FTPArchive::Release::Date=$(date -u -R -d "@$SOURCE_DATE_EPOCH" | sed 's/+0000$/UTC/')" \
    -o "APT::FTPArchive::Release::Description=KissMirror offline client matrix, generation $GEN" \
    -o APT::FTPArchive::Release::Acquire-By-Hash=no \
    -o APT::FTPArchive::Release::SHA1=false \
    -o "APT::FTPArchive::Release::SHA256=$sha256" \
    -o "APT::FTPArchive::Release::SHA512=$sha512" \
    release "$dir" >"$WORK/Release"
  mv "$WORK/Release" "$dir/Release"
  "${GPG[@]}" --faked-system-time "${SOURCE_DATE_EPOCH}!" --digest-algo SHA512 \
    --clearsign -o "$dir/InRelease" "$dir/Release"
  "${GPG[@]}" --faked-system-time "${SOURCE_DATE_EPOCH}!" --digest-algo SHA512 \
    --armor --detach-sign -o "$dir/Release.gpg" "$dir/Release"
}

# generation <gen> <version>: g<n>/std, g<n>/docker, g<n>/flat and
# g<n>/flat512, indexes listing this generation's packages only.
generation() {
  GEN=$1
  local ver=$2 out="$WORK/out/$1" std docker arch suite
  std="$out/std"
  docker="$out/docker"

  local pool="$std/pool/main/k/km-hello"
  for arch in amd64 arm64; do
    binary "$pool" km-hello "$ver" "$arch" "$GEN"
  done
  binary "$pool" km-data "$ver" all "$GEN"
  source_pkg "$pool" "$ver" "$GEN"

  local dpool="$docker/dists/kmtest/pool/stable"
  for arch in amd64 arm64; do
    mkdir -p "$dpool/$arch"
    cp "$pool/km-hello_${ver}_$arch.deb" "$dpool/$arch/"
  done
  mkdir -p "$dpool/all"
  cp "$pool/km-data_${ver}_all.deb" "$dpool/all/"

  # The std layout: two suites over one pool, as NodeSource's nodistro and a
  # distribution's codename would be.
  for suite in kmtest nodistro; do
    for arch in amd64 arm64; do
      mkdir -p "$std/dists/$suite/main/binary-$arch"
      (cd "$std" && dpkg-scanpackages -a "$arch" pool 2>/dev/null) >"$std/dists/$suite/main/binary-$arch/Packages"
      compress "$std/dists/$suite/main/binary-$arch/Packages"
    done
    mkdir -p "$std/dists/$suite/main/source"
    (cd "$std" && dpkg-scansources pool 2>/dev/null) >"$std/dists/$suite/main/source/Sources"
    compress "$std/dists/$suite/main/source/Sources"
    release "$std" "$suite" main
  done

  # Docker's layout: the Filename fields name dists/kmtest/pool/stable/...
  for arch in amd64 arm64; do
    mkdir -p "$docker/dists/kmtest/stable/binary-$arch"
    (cd "$docker" && dpkg-scanpackages -a "$arch" dists/kmtest/pool/stable 2>/dev/null) \
      >"$docker/dists/kmtest/stable/binary-$arch/Packages"
    compress "$docker/dists/kmtest/stable/binary-$arch/Packages"
  done
  release "$docker" kmtest stable

  # The flat layouts: every architecture's binary packages in one directory.
  flat "$out/flat" SHA256 NVIDIA "NVIDIA CUDA" keyring
  flat "$out/flat512" SHA512 KissMirror "KissMirror flat test repository"
}

export SOURCE_DATE_EPOCH=$G1_EPOCH
generation g1 1.0
export SOURCE_DATE_EPOCH=$G2_EPOCH
generation g2 1.1

# g2 as a push leaves it: the old package files are still in the pool and the
# old indexes are still reachable by hash, while the Release files and the
# indexes by path are g2's.
(cd "$WORK/out/g1" && find . -path '*/pool/*' -type f -o -path '*/by-hash/*' -type f -o -path './flat*/*.deb' -type f) | while read -r f; do
  mkdir -p "$(dirname "$WORK/out/g2/$f")"
  cp -n "$WORK/out/g1/$f" "$WORK/out/g2/$f"
done

"${GPG[@]}" --armor --export 'KissMirror test archive' >"$WORK/out/test-key.asc"
"${GPG[@]}" --export 'KissMirror test archive' >"$WORK/out/test-key.gpg"

find "$WORK/out" -exec touch -h -d "@$G1_EPOCH" {} +
rm -rf /fixture/g1 /fixture/g2 /fixture/test-key.asc /fixture/test-key.gpg
cp -a "$WORK/out/." /fixture/
chown -R "$HOST_UID:$HOST_GID" /fixture/g1 /fixture/g2 /fixture/test-key.asc /fixture/test-key.gpg
echo "gen.sh: wrote $(find /fixture/g1 /fixture/g2 -type f | wc -l) files, $(du -sk /fixture/g1 /fixture/g2 | awk '{s+=$1} END {print s}') KiB"
