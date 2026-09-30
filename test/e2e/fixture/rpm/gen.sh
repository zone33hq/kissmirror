#!/usr/bin/env bash
# Regenerates the signed RPM repositories of the offline client matrix (rpm
# spec §8.1). It is run by hand, and its output is committed next to it, so
# that the test suite needs no RPM or OpenPGP tool and no network: `bash
# gen.sh` here, then `git add -A .`.
#
# Everything is built in a pinned Fedora container with Fedora's own tools:
# rpmbuild for the packages (a shell script and a data file, so any target
# architecture builds on any host), rpmsign for their signatures, createrepo_c
# for the repository metadata and gpg for the key and the detached signature
# of each repomd.xml. The output is deterministic where the tools allow it
# (SOURCE_DATE_EPOCH, createrepo_c's --revision with
# --set-timestamp-to-revision, file times clamped); the signing key and the
# signatures are not: each run makes a new key, which is harmless since the
# key, the signatures and the repositories are committed together, and only
# the public half is.
#
# What it writes, beside this script:
#
#   RPM-GPG-KEY-kissmirror-test     the public key, ASCII-armored: what a row
#                                   imports with rpm --import, and what every
#                                   key path of the fixture serves
#   packages/*.rpm                  every package file of both generations:
#                                   km-hello-1.0-1 and 1.0-2 for x86_64 and
#                                   aarch64, their .src.rpm, km-data-1.0-1
#                                   (noarch), and epel-release-9-11.kissmirror,
#                                   the stand-in for the epel-release the
#                                   distributions' extras ship (EPEL 9's three
#                                   repository files, and the test key as
#                                   RPM-GPG-KEY-EPEL-9)
#   g1/, g2/                        the repodata/ of the two generations, one
#                                   directory per tree:
#     gz-<arch>/, xz-<arch>/, zst-<arch>/
#                                   one architecture's packages, the noarch
#                                   one and the source package, under
#                                   Packages/k/, primary, filelists and other
#                                   compressed with gzip, xz or zstd (the
#                                   same XML under all three), file names
#                                   prefixed with their sha256 (createrepo_c's
#                                   default, which every preset but Amazon
#                                   Linux keeps)
#     gz-multi/                     both architectures in one repository, as
#                                   packages.microsoft.com publishes them
#     amazon-<arch>/                Amazon Linux's form: simple file names
#                                   (repodata/primary.xml.gz) and packages
#                                   outside the repository, each under
#                                   ../../../../blobstore/<its sha256>/
#   empty/<gz|xz|zst>/              a repository with no package: what every
#                                   enabled section a row does not install from
#                                   (AppStream, updates) serves
#   extras/gz/                      a repository of the stand-in epel-release
#                                   alone: what Rocky Linux's and AlmaLinux's
#                                   extras serve, from which the EPEL guide
#                                   installs it
#   tampered/km-hello-1.0-1.x86_64.rpm
#                                   that package with one byte of its payload
#                                   flipped: same size, a sha256 that no longer
#                                   matches the primary.xml that lists it
#
# Each repodata/ holds repomd.xml, its detached ASCII-armored signature
# repomd.xml.asc (for repo_gpgcheck=1) and the files repomd.xml names.
#
# The packages: km-hello (arch-specific) prints
# "KM-RPM-OK <generation> <arch> data=<km-data's version-release>" and
# requires km-data (noarch), which holds its own version. g1 is km-hello
# 1.0-1 and km-data 1.0-1; g2 adds km-hello 1.0-2 and drops 1.0-1, as a push
# leaves a repository, with km-data unchanged.
set -euo pipefail

# fedora:43, the manifest-list digest taken on 2026-09-26 with
#   docker buildx imagetools inspect fedora:43 --format '{{.Manifest.Digest}}'
IMAGE="fedora@sha256:a651ddf48ea28a06ed4e1e6519f51c9f47e7a5a138722ade87369b8fbb7e5b42"

# The two generations' dates: g2 is a day after g1.
G1_EPOCH=1767225600 # 2026-01-01T00:00:00Z
G2_EPOCH=1767312000 # 2026-01-02T00:00:00Z

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

if [ "${1:-}" != "--inside" ]; then
  exec docker run --rm -v "$HERE:/fixture" -e HOST_UID="$(id -u)" -e HOST_GID="$(id -g)" \
    "$IMAGE" bash /fixture/gen.sh --inside
fi

# ---------------------------------------------------------------- in the container

dnf -q -y install rpm-build rpm-sign createrepo_c gnupg2 >/dev/null 2>&1
export LC_ALL=C TZ=UTC

WORK=/work
OUT="$WORK/out"
rm -rf "$WORK"
mkdir -p "$OUT/packages" "$WORK/src"

KEYNAME=RPM-GPG-KEY-kissmirror-test
UID_NAME="KissMirror test repository <nobody@invalid>"
export GNUPGHOME="$WORK/gnupg"
mkdir -p -m 700 "$GNUPGHOME"
gpg -q --batch --pinentry-mode loopback --passphrase '' \
  --quick-generate-key "$UID_NAME" rsa3072 sign never
gpg -q --batch --armor --export "$UID_NAME" >"$OUT/$KEYNAME"

# rpmbuild and rpmsign: v4 packages with a gzip payload, which every rpm of
# the matrix reads (4.16 on EL9 and Amazon Linux, 6.0 on Fedora 43 and 44),
# built and signed without a passphrase.
cat >"$HOME/.rpmmacros" <<EOF
%_topdir $WORK/rpmbuild
%_rpmformat 4
%_binary_payload w9.gzdio
%_source_payload w9.gzdio
%_buildhost kissmirror-fixture
%use_source_date_epoch_as_buildtime 1
%clamp_mtime_to_source_date_epoch 1
%debug_package %{nil}
%_gpg_name $UID_NAME
%_gpg_sign_cmd_extra_args --pinentry-mode loopback --passphrase ''
EOF

cat >"$WORK/src/km-hello.spec" <<'EOF'
Name:      km-hello
Version:   1.0
Release:   %{rel}
Summary:   KissMirror rpm fixture: prints KM-RPM-OK and its generation
License:   MIT
URL:       https://github.com/zone33hq/kissmirror
Requires:  km-data

%description
A package of KissMirror's offline client matrix (rpm spec §8.1): its command
prints KM-RPM-OK, the repository generation it came from, its architecture
and the version of km-data it found.

%install
mkdir -p %{buildroot}/usr/bin
cat > %{buildroot}/usr/bin/km-hello <<SCRIPT
#!/bin/sh
echo "KM-RPM-OK %{gen} %{_target_cpu} data=\$(cat /usr/share/km-data/version)"
SCRIPT
chmod 755 %{buildroot}/usr/bin/km-hello

%files
/usr/bin/km-hello
EOF

cat >"$WORK/src/km-data.spec" <<'EOF'
Name:      km-data
Version:   1.0
Release:   1
Summary:   KissMirror rpm fixture: the data km-hello reads
License:   MIT
URL:       https://github.com/zone33hq/kissmirror
BuildArch: noarch

%description
The data km-hello of KissMirror's offline client matrix reads.

%install
mkdir -p %{buildroot}/usr/share/km-data
echo %{version}-%{release} > %{buildroot}/usr/share/km-data/version

%files
/usr/share/km-data/version
EOF

# The stand-in for EPEL's epel-release: EPEL 9's three repository files,
# exactly as epel-release-9-11.el9 installs them (checked on 2026-09-26),
# and the test key where epel.repo's gpgkey= points.
mkdir -p "$WORK/src/epel"
cp "$OUT/$KEYNAME" "$WORK/src/epel/RPM-GPG-KEY-EPEL-9"
cat >"$WORK/src/epel/epel.repo" <<'EOF'
[epel]
name=Extra Packages for Enterprise Linux 9 - $basearch
# It is much more secure to use the metalink, but if you wish to use a local mirror
# place its address here.
#baseurl=https://download.example/pub/epel/9/Everything/$basearch/
metalink=https://mirrors.fedoraproject.org/metalink?repo=epel-9&arch=$basearch&infra=$infra&content=$contentdir
enabled=1
gpgcheck=1
countme=1
gpgkey=file:///etc/pki/rpm-gpg/RPM-GPG-KEY-EPEL-9

[epel-debuginfo]
name=Extra Packages for Enterprise Linux 9 - $basearch - Debug
# It is much more secure to use the metalink, but if you wish to use a local mirror
# place its address here.
#baseurl=https://download.example/pub/epel/9/Everything/$basearch/debug/
metalink=https://mirrors.fedoraproject.org/metalink?repo=epel-debug-9&arch=$basearch&infra=$infra&content=$contentdir
enabled=0
gpgkey=file:///etc/pki/rpm-gpg/RPM-GPG-KEY-EPEL-9
gpgcheck=1

[epel-source]
name=Extra Packages for Enterprise Linux 9 - $basearch - Source
# It is much more secure to use the metalink, but if you wish to use a local mirror
# place its address here.
#baseurl=https://download.example/pub/epel/9/Everything/source/tree/
metalink=https://mirrors.fedoraproject.org/metalink?repo=epel-source-9&arch=$basearch&infra=$infra&content=$contentdir
enabled=0
gpgkey=file:///etc/pki/rpm-gpg/RPM-GPG-KEY-EPEL-9
gpgcheck=1
EOF
cat >"$WORK/src/epel/epel-testing.repo" <<'EOF'
[epel-testing]
name=Extra Packages for Enterprise Linux 9 - Testing - $basearch
# It is much more secure to use the metalink, but if you wish to use a local mirror
# place its address here.
#baseurl=https://download.example/pub/epel/testing/9/Everything/$basearch/
metalink=https://mirrors.fedoraproject.org/metalink?repo=testing-epel9&arch=$basearch&infra=$infra&content=$contentdir
enabled=0
gpgcheck=1
countme=1
gpgkey=file:///etc/pki/rpm-gpg/RPM-GPG-KEY-EPEL-9

[epel-testing-debuginfo]
name=Extra Packages for Enterprise Linux 9 - Testing - $basearch - Debug
# It is much more secure to use the metalink, but if you wish to use a local mirror
# place its address here.
#baseurl=https://download.example/pub/epel/testing/9/Everything/$basearch/debug/
metalink=https://mirrors.fedoraproject.org/metalink?repo=testing-debug-epel9&arch=$basearch&infra=$infra&content=$contentdir
enabled=0
gpgkey=file:///etc/pki/rpm-gpg/RPM-GPG-KEY-EPEL-9
gpgcheck=1

[epel-testing-source]
name=Extra Packages for Enterprise Linux 9 - Testing - $basearch - Source
# It is much more secure to use the metalink, but if you wish to use a local mirror
# place its address here.
#baseurl=https://download.example/pub/epel/testing/9/Everything/source/tree/
metalink=https://mirrors.fedoraproject.org/metalink?repo=testing-source-epel9&arch=$basearch&infra=$infra&content=$contentdir
enabled=0
gpgkey=file:///etc/pki/rpm-gpg/RPM-GPG-KEY-EPEL-9
gpgcheck=1
EOF
cat >"$WORK/src/epel/epel-cisco-openh264.repo" <<'EOF'
[epel-cisco-openh264]
name=Extra Packages for Enterprise Linux 9 openh264 (From Cisco) - $basearch
metalink=https://mirrors.fedoraproject.org/metalink?repo=epel-cisco-openh264-9&arch=$basearch
type=rpm
enabled=1
metadata_expire=14d
repo_gpgcheck=0
gpgcheck=1
gpgkey=file:///etc/pki/rpm-gpg/RPM-GPG-KEY-EPEL-9
skip_if_unavailable=True

[epel-cisco-openh264-debuginfo]
name=Extra Packages for Enterprise Linux 9 openh264 (From Cisco) - $basearch - Debug
metalink=https://mirrors.fedoraproject.org/metalink?repo=epel-cisco-openh264-debug-9&arch=$basearch
type=rpm
enabled=0
metadata_expire=14d
repo_gpgcheck=0
gpgcheck=1
gpgkey=file:///etc/pki/rpm-gpg/RPM-GPG-KEY-EPEL-9
skip_if_unavailable=True

[epel-cisco-openh264-source]
name=Extra Packages for Enterprise Linux 9 openh264 (From Cisco) - $basearch - Source
metalink=https://mirrors.fedoraproject.org/metalink?repo=epel-cisco-openh264-source-9&arch=$basearch
type=rpm
enabled=0
metadata_expire=14d
repo_gpgcheck=0
gpgcheck=1
gpgkey=file:///etc/pki/rpm-gpg/RPM-GPG-KEY-EPEL-9
skip_if_unavailable=True
EOF
cat >"$WORK/src/epel-release.spec" <<EOF
Name:      epel-release
Version:   9
Release:   11.kissmirror
Summary:   KissMirror rpm fixture: EPEL 9's repository files, signed by the test key
License:   GPL-2.0-only
URL:       https://github.com/zone33hq/kissmirror
BuildArch: noarch

%description
The stand-in for EPEL's epel-release in KissMirror's offline client matrix:
the repository files EPEL 9 ships, the test key as RPM-GPG-KEY-EPEL-9.

%install
mkdir -p %{buildroot}/etc/yum.repos.d %{buildroot}/etc/pki/rpm-gpg
install -m 644 $WORK/src/epel/*.repo %{buildroot}/etc/yum.repos.d/
install -m 644 $WORK/src/epel/RPM-GPG-KEY-EPEL-9 %{buildroot}/etc/pki/rpm-gpg/

%files
%config(noreplace) /etc/yum.repos.d/epel.repo
%config(noreplace) /etc/yum.repos.d/epel-testing.repo
%config(noreplace) /etc/yum.repos.d/epel-cisco-openh264.repo
/etc/pki/rpm-gpg/RPM-GPG-KEY-EPEL-9
EOF

ARCHES="x86_64 aarch64"
RPMS="$WORK/rpmbuild/RPMS"
SRPMS="$WORK/rpmbuild/SRPMS"

# build <spec> [rpmbuild args...]: the binary package(s), and the source
# package where asked for with -ba.
build() {
  local spec=$1
  shift
  rpmbuild --quiet "$@" "$WORK/src/$spec" >/dev/null
}

export SOURCE_DATE_EPOCH=$G1_EPOCH
build km-data.spec -bb
build epel-release.spec -bb
for arch in $ARCHES; do
  build km-hello.spec -bb --target "$arch" --define "rel 1" --define "gen g1"
done
build km-hello.spec -bs --define "rel 1" --define "gen g1"
export SOURCE_DATE_EPOCH=$G2_EPOCH
for arch in $ARCHES; do
  build km-hello.spec -bb --target "$arch" --define "rel 2" --define "gen g2"
done
build km-hello.spec -bs --define "rel 2" --define "gen g2"

cp "$RPMS"/*/*.rpm "$SRPMS"/*.rpm "$OUT/packages/"
# rpmsign warns that it cannot set GPG_TTY with no terminal: harmless here.
rpmsign --addsign "$OUT"/packages/*.rpm > /dev/null 2> >(grep -v GPG_TTY >&2)
# Every signature must verify against the key a row imports.
rpm --import "$OUT/$KEYNAME"
rpm -K "$OUT"/packages/*.rpm | grep -v 'digests signatures OK$' && { echo "gen.sh: a signature does not verify" >&2; exit 1; }
touch -h -d "@$G1_EPOCH" "$OUT"/packages/*.rpm

# repo <out dir> <compression> <form> <packages...>: a repository of the
# given package files, of which only repodata/ is kept. Form std puts the
# files under Packages/k/; form amazon puts each under blobstore/<sha256>/
# and prefixes every location with ../../../../, which is Amazon Linux's
# guids/<guid>/<arch>/ climbing to al2023/, with simple metadata file names.
repo() {
  local out=$1 comp=$2 form=$3 dir sum
  shift 3
  dir="$WORK/repo/$(basename "$(dirname "$out")")-$(basename "$out")"
  rm -rf "$dir"
  mkdir -p "$dir"
  local extra=()
  for f in "$@"; do
    if [ "$form" = amazon ]; then
      sum=$(sha256sum "$OUT/packages/$f" | cut -d' ' -f1)
      mkdir -p "$dir/blobstore/$sum"
      cp -p "$OUT/packages/$f" "$dir/blobstore/$sum/"
    else
      mkdir -p "$dir/Packages/k"
      cp -p "$OUT/packages/$f" "$dir/Packages/k/"
    fi
  done
  if [ "$form" = amazon ]; then
    extra=(--simple-md-filenames --location-prefix ../../../../)
  fi
  createrepo_c --quiet --no-database --general-compress-type "$comp" \
    --revision "$SOURCE_DATE_EPOCH" --set-timestamp-to-revision "${extra[@]}" "$dir" >/dev/null
  gpg -q --batch --pinentry-mode loopback --passphrase '' --local-user "$UID_NAME" \
    --armor --detach-sign -o "$dir/repodata/repomd.xml.asc" "$dir/repodata/repomd.xml"
  gpg -q --batch --verify "$dir/repodata/repomd.xml.asc" "$dir/repodata/repomd.xml" 2>/dev/null
  mkdir -p "$out"
  cp -a "$dir/repodata" "$out/"
}

for gen in g1 g2; do
  case $gen in
    g1) export SOURCE_DATE_EPOCH=$G1_EPOCH rel=1.0-1 ;;
    g2) export SOURCE_DATE_EPOCH=$G2_EPOCH rel=1.0-2 ;;
  esac
  for arch in $ARCHES; do
    files=("km-data-1.0-1.noarch.rpm" "km-hello-$rel.$arch.rpm" "km-hello-$rel.src.rpm")
    repo "$OUT/$gen/gz-$arch" gz std "${files[@]}"
    repo "$OUT/$gen/xz-$arch" xz std "${files[@]}"
    repo "$OUT/$gen/zst-$arch" zstd std "${files[@]}"
    repo "$OUT/$gen/amazon-$arch" gz amazon "km-data-1.0-1.noarch.rpm" "km-hello-$rel.$arch.rpm"
  done
  repo "$OUT/$gen/gz-multi" gz std "km-data-1.0-1.noarch.rpm" "km-hello-$rel.x86_64.rpm" \
    "km-hello-$rel.aarch64.rpm" "km-hello-$rel.src.rpm"
done
export SOURCE_DATE_EPOCH=$G1_EPOCH
repo "$OUT/empty/gz" gz std
repo "$OUT/empty/xz" xz std
repo "$OUT/empty/zst" zstd std
repo "$OUT/extras/gz" gz std "epel-release-9-11.kissmirror.noarch.rpm"

# The tampered copy: one byte of the payload flipped, the size kept. The
# payload is the gzip stream at the end of the file; 16 bytes from the end
# is in its compressed data, before the 8-byte trailer.
mkdir -p "$OUT/tampered"
bad="$OUT/tampered/km-hello-1.0-1.x86_64.rpm"
cp "$OUT/packages/km-hello-1.0-1.x86_64.rpm" "$bad"
off=$(($(stat -c %s "$bad") - 16))
byte=$(od -An -tu1 -j "$off" -N1 "$bad" | tr -d ' ')
printf "$(printf '\\%03o' $((byte ^ 255)))" | dd of="$bad" bs=1 seek="$off" conv=notrunc 2>/dev/null
cmp -s "$bad" "$OUT/packages/km-hello-1.0-1.x86_64.rpm" && { echo "gen.sh: the tampered copy is unchanged" >&2; exit 1; }

find "$OUT" -exec touch -h -d "@$G1_EPOCH" {} +
rm -rf /fixture/packages /fixture/g1 /fixture/g2 /fixture/empty /fixture/extras /fixture/tampered /fixture/"$KEYNAME"
cp -a "$OUT/." /fixture/
chown -R "$HOST_UID:$HOST_GID" /fixture/packages /fixture/g1 /fixture/g2 /fixture/empty /fixture/extras /fixture/tampered /fixture/"$KEYNAME"
echo "gen.sh: wrote $(find "$OUT" -type f | wc -l) files, $(du -sk "$OUT" | cut -f1) KiB"
