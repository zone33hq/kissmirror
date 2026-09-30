package apt

import "testing"

// TestClassify runs the classes of §4.1 over every layout of §5.1: the path
// is what follows the repo prefix, as the client of each preset asks for it.
func TestClassify(t *testing.T) {
	h := "0a" + hexA[2:]
	for _, c := range []struct {
		path             string
		class            class
		root, suite, rel string
	}{
		// debian, debian-security, ubuntu, ubuntu-ports, postgresql: an
		// archive root.
		{"dists/bookworm/InRelease", classRelease, "", "bookworm", "InRelease"},
		{"dists/bookworm/Release", classRelease, "", "bookworm", "Release"},
		{"dists/bookworm/Release.gpg", classRelease, "", "bookworm", "Release.gpg"},
		{"dists/bookworm/main/binary-amd64/Packages.xz", classIndex, "", "bookworm", "main/binary-amd64/Packages.xz"},
		{"dists/bookworm/main/binary-amd64/by-hash/SHA256/" + h, classIndex, "", "bookworm", "main/binary-amd64/by-hash/SHA256/" + h},
		{"dists/bookworm/main/binary-amd64/Release", classIndex, "", "bookworm", "main/binary-amd64/Release"},
		{"dists/bookworm/main/i18n/Translation-en.bz2", classIndex, "", "bookworm", "main/i18n/Translation-en.bz2"},
		{"dists/bookworm/main/Contents-amd64.gz", classIndex, "", "bookworm", "main/Contents-amd64.gz"},
		{"dists/bookworm/main/dep11/Components-amd64.yml.gz", classIndex, "", "bookworm", "main/dep11/Components-amd64.yml.gz"},
		{"dists/bookworm/main/binary-amd64/Packages.diff/Index", classIndex, "", "bookworm", "main/binary-amd64/Packages.diff/Index"},
		{"dists/bookworm-security/updates/main/binary-amd64/Packages.xz", classIndex, "", "bookworm-security", "updates/main/binary-amd64/Packages.xz"},
		{"dists/noble-security/InRelease", classRelease, "", "noble-security", "InRelease"},
		{"dists/bookworm-pgdg/main/binary-arm64/Packages.gz", classIndex, "", "bookworm-pgdg", "main/binary-arm64/Packages.gz"},
		{"pool/main/h/hello/hello_2.10-3_amd64.deb", classPackage, "", "", ""},
		{"pool/main/h/hello/hello_2.10-3.dsc", classPackage, "", "", ""},
		{"pool/main/h/hello/hello_2.10.orig.tar.gz", classPackage, "", "", ""},
		{"pool/main/h/hello/hello_2.10-3.debian.tar.xz", classPackage, "", "", ""},
		{"pool/main/h/hello/hello_2.10-3.diff.gz", classPackage, "", "", ""},
		{"pool/main/d/debian-installer/di-utils_1_amd64.udeb", classPackage, "", "", ""},
		{"pool/main/h/hello/hello-dbgsym_2.10_amd64.ddeb", classPackage, "", "", ""},
		{"pool/updates/main/o/openssl/libssl3_3.0.17_amd64.deb", classPackage, "", "", ""},
		{"ls-lR.gz", classOther, "", "", ""},
		{"README.txt", classOther, "", "", ""},
		{"dists/", classListing, "", "", ""},
		{"", classListing, "", "", ""},
		// The directories an operator browses (§4.1, listing): the upstream
		// answers them with a redirect to the "/" form and an HTML page, which
		// must never be stored at a key that is the parent of the suite's.
		{"dists/bookworm", classListing, "", "", ""},
		{"dists", classListing, "", "", ""},
		{"pool", classListing, "", "", ""},
		{"pool/main", classListing, "", "", ""},
		{"pool/main/z/zsh", classListing, "", "", ""},
		{"pool/main/z/zsh/README", classListing, "", "", ""},
		{"ubuntu/dists", classListing, "", "", ""},
		{"ubuntu/dists/noble", classListing, "", "", ""},
		{"ubuntu/24.04/prod/pool", classListing, "", "", ""},
		{"ubuntu/dists/noble/pool", classListing, "ubuntu/", "noble", "pool"},
		{"ubuntu/dists/noble/pool/stable/amd64", classListing, "ubuntu/", "noble", "pool/stable/amd64"},
		// A repo root, or any other path whose last segment has no ".", is a
		// directory too: microsoft's per-version roots, a PPA's, docker-ce's
		// per-distribution ones. A file named without an extension there is
		// taken for one: a README, and docker-ce's gpg key.
		{"debian", classListing, "", "", ""},
		{"debian/12/prod", classListing, "", "", ""},
		{"ubuntu/24.04/prod", classListing, "", "", ""},
		{"deadsnakes/ppa/ubuntu", classListing, "", "", ""},
		{"README", classListing, "", "", ""},
		// A package-looking name under dists/<suite>/ but outside its pool is
		// an index file: AppStream icons, the installer's images.
		{"dists/bookworm/main/dep11/icons-48x48.tar.gz", classIndex, "", "bookworm", "main/dep11/icons-48x48.tar.gz"},
		{"dists/bookworm/main/installer-amd64/current/images/netboot/netboot.tar.gz", classIndex, "", "bookworm",
			"main/installer-amd64/current/images/netboot/netboot.tar.gz"},
		{"dists/trixie/main/installer-amd64/current/images/cdrom/debian-cd_info.tar.gz", classIndex, "", "trixie",
			"main/installer-amd64/current/images/cdrom/debian-cd_info.tar.gz"},
		// A root that happens to hold a "pool" segment is still a root.
		{"pool/ppa/ubuntu/dists/noble/InRelease", classRelease, "pool/ppa/ubuntu/", "noble", "InRelease"},
		{"pool/ppa/ubuntu/pool/main/h/hello/hello_1_amd64.deb", classPackage, "", "", ""},
		// docker-ce: <mirror>/docker-ce/ubuntu, packages under dists/<suite>/pool/.
		{"ubuntu/dists/noble/InRelease", classRelease, "ubuntu/", "noble", "InRelease"},
		{"ubuntu/dists/noble/stable/binary-amd64/Packages", classIndex, "ubuntu/", "noble", "stable/binary-amd64/Packages"},
		{"ubuntu/dists/noble/pool/stable/amd64/containerd.io_1.7.27-1_amd64.deb", classPackage, "ubuntu/", "noble", "pool/stable/amd64/containerd.io_1.7.27-1_amd64.deb"},
		{"ubuntu/gpg", classListing, "", "", ""},
		{"debian/gpg", classListing, "", "", ""},
		// microsoft: a per-version root, and its key.
		{"ubuntu/24.04/prod/dists/noble/InRelease", classRelease, "ubuntu/24.04/prod/", "noble", "InRelease"},
		{"ubuntu/24.04/prod/dists/noble/main/binary-amd64/Packages.bz2", classIndex, "ubuntu/24.04/prod/", "noble", "main/binary-amd64/Packages.bz2"},
		{"ubuntu/24.04/prod/pool/main/p/powershell/powershell_7.4.6-1.deb_amd64.deb", classPackage, "", "", ""},
		{"keys/microsoft.asc", classOther, "", "", ""},
		// postgresql's key.
		{"ACCC4CF8.asc", classOther, "", "", ""},
		// nodesource: the nodistro suite under node_<major>.x, and its key.
		{"node_22.x/dists/nodistro/InRelease", classRelease, "node_22.x/", "nodistro", "InRelease"},
		{"node_22.x/pool/main/n/nodejs/nodejs_22.9.0-1nodesource1_amd64.deb", classPackage, "", "", ""},
		{"gpgkey/nodesource-repo.gpg.key", classOther, "", "", ""},
		// ppa: a per-owner root.
		{"deadsnakes/ppa/ubuntu/dists/noble/InRelease", classRelease, "deadsnakes/ppa/ubuntu/", "noble", "InRelease"},
		{"deadsnakes/ppa/ubuntu/dists/noble/main/source/Sources.xz", classIndex, "deadsnakes/ppa/ubuntu/", "noble", "main/source/Sources.xz"},
		{"deadsnakes/ppa/ubuntu/pool/main/p/python3.13/python3.13_3.13.0-1_amd64.deb", classPackage, "", "", ""},
		{"deadsnakes/ppa/ubuntu/", classListing, "", "", ""},
		// The first dists segment decides.
		{"a/dists/s/dists/t/InRelease", classIndex, "a/", "s", "dists/t/InRelease"},
	} {
		l := classify(c.path)
		if l.class != c.class || l.root != c.root || l.suite != c.suite || l.rel != c.rel {
			t.Errorf("%q: %s root=%q suite=%q rel=%q, want %s root=%q suite=%q rel=%q",
				c.path, l.class, l.root, l.suite, l.rel, c.class, c.root, c.suite, c.rel)
		}
	}
}

func TestIndexKey(t *testing.T) {
	for _, c := range []struct{ root, suite, dir, algo, want string }{
		{"", "bookworm", "main/binary-amd64", "SHA256", "dists/bookworm/main/binary-amd64/by-hash/SHA256/" + hexA},
		{"", "bookworm", "", "SHA256", "dists/bookworm/by-hash/SHA256/" + hexA},
		{"ubuntu/24.04/prod/", "noble", "main/i18n", "SHA256", "ubuntu/24.04/prod/dists/noble/main/i18n/by-hash/SHA256/" + hexA},
		// A release file with no SHA256 section keys its files by sha512; a
		// flat repository's are under its own directory (AI spec §4.1).
		{"", "bookworm", "main/binary-amd64", "SHA512", "dists/bookworm/main/binary-amd64/by-hash/SHA512/" + hexA},
		{"stable/deb/amd64/", "", "", "SHA512", "stable/deb/amd64/by-hash/SHA512/" + hexA},
		{"", "", "", "SHA256", "by-hash/SHA256/" + hexA},
	} {
		if got := indexKey(c.root, c.suite, c.dir, c.algo, hexA); got != c.want {
			t.Errorf("%+v: %s", c, got)
		}
	}
	dir, algo, hx, ok := byHash("main/binary-amd64/by-hash/SHA512/xyz")
	if !ok || dir != "main/binary-amd64" || algo != "SHA512" || hx != "xyz" {
		t.Errorf("byHash: %q %q %q %v", dir, algo, hx, ok)
	}
	if _, _, _, ok := byHash("main/binary-amd64/Packages"); ok {
		t.Error("a plain path is not a by-hash name")
	}
}

func TestPackageArch(t *testing.T) {
	for name, want := range map[string]string{
		"hello_2.10-3_amd64.deb":           "amd64",
		"km-data_1.0_all.deb":              "all",
		"di-utils_1_arm64.udeb":            "arm64",
		"containerd.io_1.7.27-1_amd64.deb": "amd64",
		"odd.deb":                          "",
		"a_b.c_d":                          "",
	} {
		if got := packageArch(name); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
}

func TestContentType(t *testing.T) {
	for p, want := range map[string]string{
		"dists/s/InRelease":                     textPlainUTF8,
		"dists/s/Release":                       textPlainUTF8,
		"dists/s/Release.gpg":                   "application/pgp-signature",
		"dists/s/main/binary-amd64/Packages.xz": "application/x-xz",
		"dists/s/main/binary-amd64/Packages.gz": "application/gzip",
		"dists/s/main/i18n/Translation-en.bz2":  "application/x-bzip2",
		"dists/s/main/binary-amd64/Packages":    "text/plain",
		"pool/main/h/hello/hello_1_amd64.deb":   debPackage,
		"pool/main/h/hello/hello_1.dsc":         octetStream,
		"keys/microsoft.asc":                    octetStream,
		// A by-hash name says nothing of what it holds: the handler labels it
		// from the release file's table, and this is the fallback (§4.3).
		"dists/s/main/binary-amd64/by-hash/SHA256/" + hexA: octetStream,
	} {
		if got := contentType(classify(p)); got != want {
			t.Errorf("%s: %q, want %q", p, got, want)
		}
	}
}
