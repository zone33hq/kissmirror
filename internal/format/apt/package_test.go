package apt

import (
	"testing"

	"github.com/jonhicks/kissmirror/internal/format"
)

// TestPackageName runs §7 over pool, Docker and flat keys, and over keys
// that are not packages.
func TestPackageName(t *testing.T) {
	f := New(format.Deps{})
	for key, want := range map[string]string{
		// A pool key maps to its source package, binary or source file alike.
		"pool/main/n/nginx/nginx-common_1.26.0-1_all.deb":                             "nginx",
		"pool/main/n/nginx/libnginx-mod-http-geoip_1.26.0-1_amd64.deb":                "nginx",
		"pool/main/n/nginx/nginx_1.26.0-1.dsc":                                        "nginx",
		"pool/main/n/nginx/nginx_1.26.0.orig.tar.gz":                                  "nginx",
		"pool/main/libx/libxml2/libxml2_2.9.14_arm64.deb":                             "libxml2",
		"pool/updates/main/o/openssl/libssl3_3.0.17-1~deb12u2_amd64.deb":              "openssl",
		"ubuntu/24.04/prod/pool/main/p/powershell/powershell_7.4_amd64.deb":           "powershell",
		"deadsnakes/ppa/ubuntu/pool/main/p/python3.13/libpython3.13_3.13.0_amd64.deb": "python3.13",
		// Docker's layout and a flat repository: the file name before "_".
		"ubuntu/dists/noble/pool/stable/amd64/containerd.io_1.7.27-1_amd64.deb": "containerd.io",
		"docker-ce-cli_28.0.1-1~ubuntu.24.04~noble_amd64.deb":                   "docker-ce-cli",
		"repo/km-tool_2.0_all.deb":                                              "km-tool",
		"pool/km-flat_1_all.deb":                                                "km-flat",
		// A flat repository's package file under dists/<suite>/ outside pool/
		// (index-class, handed to the package path): the file-name rule too.
		"dists/kmtest/main/binary-amd64/km-flat_1_amd64.deb": "km-flat",
		"dists/stable/km-flat_1.0.orig.tar.gz":               "km-flat",
		// A flat repository without dists/ (AI spec §4.1): its package files
		// by the file-name rule; its release file and its indexes, by path
		// or by hash, are no package.
		"ubuntu2404/x86_64/cuda-keyring_1.1-1_all.deb":   "cuda-keyring",
		"ubuntu2404/x86_64/InRelease":                    "",
		"stable/deb/amd64/by-hash/SHA512/" + hexA + hexA: "",
		"stable/deb/amd64/Packages.xz":                   "",
		// Not packages.
		"dists/noble/InRelease":                                "",
		"dists/noble/main/binary-amd64/by-hash/SHA256/" + hexA: "",
		"dists/noble/main/binary-amd64/Packages.xz":            "",
		// Index files named like packages: dep11 icons and installer images
		// have no "_" and are no package; nor is anything by-hash.
		"dists/noble/main/dep11/icons-48x48.tar.gz":                              "",
		"dists/noble/main/installer-amd64/current/images/netboot/netboot.tar.gz": "",
		"dists/noble/main/binary-amd64/by-hash/SHA256/km-flat_1_amd64.deb":       "",
		"ubuntu/gpg":         "",
		"keys/microsoft.asc": "",
		"pool/main/n/nginx/": "",
	} {
		if got := f.PackageName(key); got != want {
			t.Errorf("%s: %q, want %q", key, got, want)
		}
	}
}
