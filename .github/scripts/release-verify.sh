#!/bin/sh
# Checks a published release the way a user would (CI spec §4.1, job 5), on
# this runner's architecture: release-verify.sh <X.Y.Z[-rc.N]> <signed: true|false>.
# Downloads the release's files into dist/, checks the checksums and, once the
# repository is public, the signatures and attestations with the commands of
# SECURITY.md; runs `kissmirror version` from the archive and from the image;
# runs the package tests (make package-test). Needs gh, cosign, docker, make.
set -eu
version=$1
signed=$2
repo=zone33hq/kissmirror
image=ghcr.io/$repo:$version
id='^https://github.com/zone33hq/kissmirror/.github/workflows/release.yml@refs/tags/v'
issuer=https://token.actions.githubusercontent.com
arch=$(go env GOARCH)
fail() {
	echo "::error::$*"
	exit 1
}

rm -rf dist && mkdir dist
gh release download "v$version" --repo "$repo" --dir dist
cd dist
sha256sum --ignore-missing -c checksums.txt
archive=kissmirror_${version}_linux_$arch.tar.gz
if [ "$signed" = true ]; then
	cosign verify-blob checksums.txt --bundle checksums.txt.sigstore.json \
		--certificate-identity-regexp "$id" --certificate-oidc-issuer "$issuer"
	for f in *.tar.gz *.deb *.rpm; do
		gh attestation verify "$f" --repo "$repo"
	done
	cosign verify "$image" --certificate-identity-regexp "$id" --certificate-oidc-issuer "$issuer" >/dev/null
	gh attestation verify "oci://$image" --repo "$repo"
fi
tar -xzf "$archive" kissmirror
[ "$(./kissmirror version)" = "kissmirror $version" ] || fail "the $arch archive's binary says $(./kissmirror version)"
[ "$(docker run --rm "$image" version)" = "kissmirror $version" ] || fail "$image says $(docker run --rm "$image" version)"
cd ..
make package-test
echo "Release $version verified on $arch."
