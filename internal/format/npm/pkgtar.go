package npm

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/zone33hq/kissmirror/internal/semver"
)

// The bounds of reading a published tarball (Plan R ruling R16, survey
// §5). The tarball is a client's upload, as hostile as upstream data: each
// of these bounds what one publish can make the server inflate, walk or
// hold.
const (
	// MaxTarInflated is the most bytes a tarball may inflate to.
	MaxTarInflated = 1 << 30
	// tarInflateRatio and minTarInflated bound the inflated bytes by the
	// compressed ones as well, so that a small tarball cannot make the
	// server inflate a gigabyte: at most 16 times the compressed size, but
	// never less than 64 MiB, since the tar format pads every file to 512
	// bytes and ends with 1 KiB of zeros, which gzip squeezes away (npm's
	// own 256-byte tarball of three small files inflates exactly 16 times).
	tarInflateRatio = 16
	minTarInflated  = 64 << 20
	// MaxTarEntries is the most entries a tarball may hold.
	MaxTarEntries = 100000
	// MaxPackageJSON is the largest package/package.json, in bytes.
	MaxPackageJSON = 1 << 20
	// maxPackageJSONDepth bounds how deep package.json nests, as the
	// publish body's JSON is bounded.
	maxPackageJSONDepth = 64
)

// maxTarReads is how many publishes may read a tarball at once (Plan R
// ruling R16, as pypi's wheel reads): each inflates up to a gigabyte, so
// the fifth waits for one of them, as long as its client does.
const maxTarReads = 4

// tarReads holds a token for each tarball read in progress.
var tarReads = make(chan struct{}, maxTarReads)

// acquireTarRead waits for one of the maxTarReads, or for ctx to be done.
// On success it returns the function that gives the read back.
func acquireTarRead(ctx context.Context) (func(), error) {
	select {
	case tarReads <- struct{}{}:
		return func() { <-tarReads }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// ErrBadTarball is what every refusal of a tarball's content wraps; each is
// also a 400 Refusal. An error that is neither is the file's own (it could
// not be opened or read).
var ErrBadTarball = errors.New("npm: the tarball is refused")

// badTarball is a refusal of the tarball: ErrBadTarball, and a 400.
func badTarball(format string, a ...any) error {
	return &Refusal{Status: http.StatusBadRequest, Msg: "the tarball " + fmt.Sprintf(format, a...), kind: ErrBadTarball}
}

// TarFacts are what the server reads from a published tarball (Plan R
// rulings R5, R7, R16): its package.json's name and version as written,
// and what the registry adds to the version's dist and manifest itself
// rather than trusting the client for it.
type TarFacts struct {
	// Name and Version are package/package.json's, as written: the version
	// raw, which Check compares after semver.Clean.
	Name, Version string
	// FileCount and UnpackedSize are the regular files and their bytes:
	// dist.fileCount and dist.unpackedSize.
	FileCount    int
	UnpackedSize int64
	// HasInstallScript is whether installing the package runs a script: a
	// preinstall, install or postinstall script, or a binding.gyp at the
	// package's root without "gypfile": false, for which npm runs
	// node-gyp rebuild. Computed, never trusted (ruling R7), so that
	// --ignore-scripts audits see a script the body left out.
	HasInstallScript bool
	// HasShrinkwrap is whether the package has an npm-shrinkwrap.json at
	// its root: the manifest's _hasShrinkwrap.
	HasShrinkwrap bool
}

// ReadPackageTar reads the tarball staged at path (as pypi's wheel reads
// read the staged file), holding one of the maxTarReads while it does.
// See ParsePackageTar.
func ReadPackageTar(ctx context.Context, path string) (*TarFacts, error) {
	release, err := acquireTarRead(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	return ParsePackageTar(f, st.Size())
}

// ParsePackageTar reads a published tarball of size bytes (Plan R ruling
// R16): a gzip stream of a tar archive, which
//
//   - inflates to at most MaxTarInflated bytes, and at most 16 times size
//     but for a floor of 64 MiB, counted as gzip produces them, so that
//     entries skipped unread count too;
//   - holds at most MaxTarEntries entries, each under package/, none with
//     a ".." segment, none sparse (a GNU sparse entry, or a PAX one with
//     GNU.sparse records, whose holes archive/tar fabricates from nothing,
//     the Plan L lesson), each a file, a directory or a link (links are
//     skipped and not counted: npm's installs ignore them);
//   - has exactly one package/package.json, a regular file of at most
//     MaxPackageJSON bytes, a JSON object nested at most 64 deep whose
//     name and version are strings. Two would be a confusion: an extractor
//     keeps the last, a reader the first.
//
// It returns the facts of TarFacts. Its refusals wrap ErrBadTarball; an
// error that does not is the reader's own.
func ParsePackageTar(r io.Reader, size int64) (*TarFacts, error) {
	limit := inflateLimit(size)
	src := &readErrs{r: r}
	zr, err := gzip.NewReader(bufio.NewReader(src))
	if err != nil {
		if src.err != nil {
			return nil, fmt.Errorf("npm: reading the tarball: %w", src.err)
		}
		return nil, badTarball("is not gzip-compressed: %v", err)
	}
	inflated := &countingReader{r: zr, limit: limit}
	tr := tar.NewReader(inflated)
	var facts TarFacts
	var manifest []byte
	var gyp bool
	for entries := 0; ; entries++ {
		h, err := tr.Next()
		switch {
		case src.err != nil:
			return nil, fmt.Errorf("npm: reading the tarball: %w", src.err)
		case inflated.over:
			return nil, badTarball("inflates to more than %d bytes", limit)
		case err == io.EOF:
			if manifest == nil {
				return nil, badTarball("has no package/package.json")
			}
			if err := facts.readManifest(manifest, gyp); err != nil {
				return nil, err
			}
			return &facts, nil
		case err != nil:
			return nil, badTarball("is not a tar archive: %v", err)
		}
		if entries == MaxTarEntries {
			return nil, badTarball("has more than %d entries", MaxTarEntries)
		}
		rest, err := entryPath(h.Name)
		if err != nil {
			return nil, err
		}
		if h.Typeflag == tar.TypeGNUSparse || hasSparseRecords(h) {
			return nil, badTarball("has a sparse entry, %.100q", h.Name)
		}
		// tar.Reader reports the legacy regular-file type '\x00' as TypeReg.
		switch h.Typeflag {
		case tar.TypeReg, tar.TypeCont:
		case tar.TypeDir, tar.TypeLink, tar.TypeSymlink:
			continue
		default:
			return nil, badTarball("has an entry of type %q, %.100q", h.Typeflag, h.Name)
		}
		facts.FileCount++
		facts.UnpackedSize += h.Size
		switch rest {
		case "package.json":
			if manifest != nil {
				return nil, badTarball("has two package/package.json entries")
			}
			if h.Size > MaxPackageJSON {
				return nil, badTarball("has a package/package.json larger than %d bytes", MaxPackageJSON)
			}
			b, err := io.ReadAll(io.LimitReader(tr, MaxPackageJSON+1))
			switch {
			case src.err != nil:
				return nil, fmt.Errorf("npm: reading the tarball: %w", src.err)
			case inflated.over:
				return nil, badTarball("inflates to more than %d bytes", limit)
			case err != nil:
				return nil, badTarball("is not a tar archive: %v", err)
			}
			manifest = b // not nil, even when empty
		case "binding.gyp":
			gyp = true
		case "npm-shrinkwrap.json":
			facts.HasShrinkwrap = true
		}
	}
}

// inflateLimit is the most bytes a tarball of size bytes may inflate to.
func inflateLimit(size int64) int64 {
	if size >= MaxTarInflated/tarInflateRatio {
		return MaxTarInflated
	}
	return max(size*tarInflateRatio, minTarInflated)
}

// entryPath is an entry's path under package/, or a refusal: every entry
// of a tarball npm, pnpm and yarn pack is under package/ (survey §5), and
// a ".." segment or an absolute path would reach outside it when
// extracted. The directory package/ itself is "".
func entryPath(name string) (string, error) {
	rest, ok := strings.CutPrefix(name, "package/")
	if !ok && name != "package" {
		return "", badTarball("has an entry outside package/, %.100q", name)
	}
	for _, seg := range strings.Split(rest, "/") {
		if seg == ".." {
			return "", badTarball("has an entry with a \"..\" segment, %.100q", name)
		}
	}
	if strings.ContainsRune(rest, '\\') || strings.ContainsRune(rest, 0) {
		return "", badTarball("has an entry named %.100q", name)
	}
	return strings.TrimSuffix(rest, "/"), nil
}

// hasSparseRecords reports whether a PAX header makes an entry sparse.
func hasSparseRecords(h *tar.Header) bool {
	for k := range h.PAXRecords {
		if strings.HasPrefix(k, "GNU.sparse.") {
			return true
		}
	}
	return false
}

// readManifest reads package.json's name, version and install scripts into
// f. gyp says whether the package has a binding.gyp at its root.
func (f *TarFacts) readManifest(b []byte, gyp bool) error {
	if !json.Valid(b) || nestsDeeper(b, maxPackageJSONDepth) {
		return badTarball("has a package/package.json that is not JSON nested at most %d deep", maxPackageJSONDepth)
	}
	i := skipSpace(b, 0)
	if b[i] != '{' {
		return badTarball("has a package/package.json that is not an object")
	}
	var name, version, scripts, gypfile []byte
	// The last of equal keys is the one JSON.parse keeps, as npm reads it.
	eachMember(b, i, func(m member) {
		switch {
		case keyIs(m.key, "name"):
			name = b[m.start:m.end]
		case keyIs(m.key, "version"):
			version = b[m.start:m.end]
		case keyIs(m.key, "scripts"):
			scripts = b[m.start:m.end]
		case keyIs(m.key, "gypfile"):
			gypfile = b[m.start:m.end]
		}
	})
	var ok bool
	if f.Name, ok = stringText(name); !ok {
		return badTarball("has a package/package.json without a name")
	}
	if f.Version, ok = stringText(version); !ok {
		return badTarball("has a package/package.json without a version")
	}
	if len(scripts) > 0 && scripts[0] == '{' {
		// npm runs a script whose value is a string that is not empty.
		eachMember(scripts, 0, func(m member) {
			if keyIs(m.key, "preinstall") || keyIs(m.key, "install") || keyIs(m.key, "postinstall") {
				if s, ok := stringText(scripts[m.start:m.end]); ok && s != "" {
					f.HasInstallScript = true
				}
			}
		})
	}
	// npm adds "install": "node-gyp rebuild" for a binding.gyp unless
	// "gypfile" is false (@npmcli/package-json's gypfile step).
	if gyp && string(gypfile) != "false" {
		f.HasInstallScript = true
	}
	return nil
}

// Check is the comparison of ruling R7 between a publish and its tarball:
// the tarball's package.json names the same package, exactly, and the same
// version once cleaned as npm cleans it when it packs (survey §3.6). Its
// refusals are 400 Refusals wrapping ErrBadTarball.
func (f *TarFacts) Check(name, version string) error {
	if f.Name != name {
		return badTarball("is of package %.220q, not %s", f.Name, name)
	}
	if v, ok := semver.Clean(f.Version); !ok || v != version {
		return badTarball("is of version %.80q, not %s", f.Version, version)
	}
	return nil
}

// countingReader reads at most limit bytes from r; over says that it was
// asked for more, and reads end with an error.
type countingReader struct {
	r     io.Reader
	n     int64
	limit int64
	over  bool
}

func (c *countingReader) Read(p []byte) (int, error) {
	if c.n >= c.limit {
		// One more byte tells a stream of exactly limit bytes from a
		// longer one.
		var one [1]byte
		if n, _ := c.r.Read(one[:]); n > 0 {
			c.over = true
			return 0, errors.New("npm: the tarball inflates past its bound")
		}
		return 0, io.EOF
	}
	if int64(len(p)) > c.limit-c.n {
		p = p[:c.limit-c.n]
	}
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// readErrs keeps the first error of the file under the gzip reader, so
// that it can be told from a malformed tarball.
type readErrs struct {
	r   io.Reader
	err error
}

func (r *readErrs) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if err != nil && err != io.EOF && r.err == nil {
		r.err = err
	}
	return n, err
}
