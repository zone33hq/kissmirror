//go:build e2e

package e2e

import (
	"fmt"
	"strings"
	"testing"

	"github.com/zone33hq/kissmirror/internal/config"
)

// The hosted pypi repos of hosted spec §8.2, on both instances: libs as a
// team's release repo is configured, libs-ro read-only, libs-small with a
// max_upload of 1KiB, and libs-ret, whose retention keeps the last version
// of each project, so that a row meets the tombstone of a version retention
// deleted. The rows publish their own family's projects (<family>-app), so
// that they run at the same time; each builds its wheels and sdists with
// mkdist.py, which the prelude writes, and the real clients (twine, uv
// publish, poetry publish) publish them and install them back.

// hostedPyPIRepos are the hosted pypi repos, in the order of
// hostedPyPIConfig.
var hostedPyPIRepos = []string{"libs", "libs-ro", "libs-small", "libs-ret"}

func (in *instance) hostedPyPIConfig() string {
	return `  libs:
    type: hosted
    format: pypi
  libs-ro:
    type: hosted
    format: pypi
    read_only: true
  libs-small:
    type: hosted
    format: pypi
    max_upload: 1KiB
  libs-ret:
    type: hosted
    format: pypi
    retention:
      - keep_last: 1
`
}

// referenceHostedPyPI are the hosted pypi repos the reference registry renders
// the hosted guides for (referenceHosted), shaped like hostedPyPIConfig's.
func referenceHostedPyPI() map[string]*config.Repo {
	return map[string]*config.Repo{
		"libs":       {Name: "libs", Format: config.FormatPyPI, Type: config.TypeHosted, MaxUpload: 1 << 30},
		"libs-ro":    {Name: "libs-ro", Format: config.FormatPyPI, Type: config.TypeHosted, MaxUpload: 1 << 30, ReadOnly: true},
		"libs-small": {Name: "libs-small", Format: config.FormatPyPI, Type: config.TypeHosted, MaxUpload: 1 << 10},
		"libs-ret":   {Name: "libs-ret", Format: config.FormatPyPI, Type: config.TypeHosted, MaxUpload: 1 << 30},
	}
}

// hostedPyPI reports whether a row publishes to a hosted pypi repo: a pypi
// row that names its repo. Such a row installs nothing from the fixture.
func (r *Row) hostedPyPI() bool { return r.Format == "pypi" && r.Repo != "" }

// between runs the row's admin commands between its first and second runs,
// as an operator would through the CLI on the admin listener: a yank
// (kissmirror pypi yank, Plan Q ruling Q13), a release's delete (kissmirror
// pypi delete, Plan Q ruling Q33), or a retention pass that leaves a
// tombstone (kissmirror retention run).
func (in *instance) between(t *testing.T, r *Row, v vars) {
	t.Helper()
	for i, args := range r.Between {
		rendered := make([]string, len(args))
		for j, a := range args {
			rendered[j] = render(t, fmt.Sprintf("%s.between[%d][%d]", r.ID, i, j), a, v)
		}
		in.cli(t, rendered...)
		t.Logf("kissmirror %s", strings.Join(rendered, " "))
	}
}

// mkdistPath is where the prelude of a hosted pypi row writes mkdist.py.
const mkdistPath = workDir + "/mkdist.py"

// mkdist builds a pure-Python wheel and a reproducible sdist of one project
// with the standard library alone, so that a row needs no build backend from
// the network: python3 mkdist.py <project> <version> <dir> [marker [pad]].
// A marker changes the bytes of the same version; pad adds that many random
// bytes, stored, to the wheel. The wheel's METADATA names the project as
// given and requires Python 3.8, which the hosted repo records.
const mkdist = `import base64, gzip, hashlib, io, os, re, sys, tarfile, zipfile

project, version, out = sys.argv[1], sys.argv[2], sys.argv[3]
marker = sys.argv[4] if len(sys.argv) > 4 else ""
pad = int(sys.argv[5]) if len(sys.argv) > 5 else 0
mod = re.sub(r"[-_.]+", "_", project).lower()
os.makedirs(out, exist_ok=True)
metadata = (
    "Metadata-Version: 2.1\n"
    f"Name: {project}\n"
    f"Version: {version}\n"
    "Summary: a KissMirror end-to-end package\n"
    "Requires-Python: >=3.8\n"
).encode()
init = f'__version__ = "{version}"\n# {marker}\n'.encode()
dist_info = f"{mod}-{version}.dist-info"
files = {
    f"{mod}/__init__.py": init,
    f"{dist_info}/METADATA": metadata,
    f"{dist_info}/WHEEL": b"Wheel-Version: 1.0\nGenerator: mkdist\nRoot-Is-Purelib: true\nTag: py3-none-any\n",
}
if pad:
    files[f"{mod}/pad.bin"] = os.urandom(pad)
record = ""
for name, body in files.items():
    digest = base64.urlsafe_b64encode(hashlib.sha256(body).digest()).rstrip(b"=").decode()
    record += f"{name},sha256={digest},{len(body)}\n"
record += f"{dist_info}/RECORD,,\n"
files[f"{dist_info}/RECORD"] = record.encode()
wheel = os.path.join(out, f"{mod}-{version}-py3-none-any.whl")
with zipfile.ZipFile(wheel, "w", zipfile.ZIP_DEFLATED) as z:
    for name, body in files.items():
        z.writestr(zipfile.ZipInfo(name, date_time=(2026, 9, 27, 0, 0, 0)), body)
sdist = os.path.join(out, f"{mod}-{version}.tar.gz")
with open(sdist, "wb") as f, gzip.GzipFile(filename="", mode="wb", fileobj=f, mtime=0) as gz, tarfile.open(fileobj=gz, mode="w") as t:
    for name, body in {f"{mod}-{version}/PKG-INFO": metadata, f"{mod}-{version}/{mod}/__init__.py": init}.items():
        info = tarfile.TarInfo(name)
        info.size, info.mtime = len(body), 1790000000
        t.addfile(info, io.BytesIO(body))
print(wheel)
print(sdist)
`

// hostedPyPIPrelude writes mkdist.py for a hosted pypi row.
func hostedPyPIPrelude(b *strings.Builder) {
	heredoc(b, mkdistPath, mkdist)
}
