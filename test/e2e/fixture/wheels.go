package fixture

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
)

// wheelEpoch is the modification time every generated file carries, so that
// two runs of the suite produce byte-identical wheels and therefore identical
// hashes: a --require-hashes row can then be written from what the fixture
// reports without the hashes moving under it.
var wheelEpoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// Dist is one distribution file the fixture serves: the wheel itself, the
// core metadata document of PEP 658, and everything a Simple page says about
// them.
type Dist struct {
	Project        string // normalised project name, as PEP 503 spells it
	Version        string
	Filename       string // <escaped name>-<version>-py3-none-any.whl
	Module         string // the Python module the wheel installs
	Bytes          []byte
	SHA256         string
	Metadata       []byte // the METADATA document, served as <file>.metadata
	MetadataSHA256 string
	// CoreMetadata says whether the Simple page advertises the .metadata
	// document (PEP 658). One project per family advertises it, so that a row
	// can assert that a client used it and another that a client managed
	// without.
	CoreMetadata   bool
	RequiresPython string
	UploadTime     time.Time
}

// Project is one project of the fixture, newest version last.
type Project struct {
	Name  string
	Dists []*Dist
}

// Versions lists the project's versions in page order.
func (p *Project) Versions() []string {
	out := make([]string, 0, len(p.Dists))
	for _, d := range p.Dists {
		out = append(out, d.Version)
	}
	return out
}

// distSpec is what buildDist needs to make one wheel.
type distSpec struct {
	project, version string
	requires         []string // Requires-Dist lines
	requiresPython   string
	coreMetadata     bool
	upload           time.Time
}

// family builds the three projects of one family: an application with two
// versions that depends on a library, the library, which depends on a core
// package and is the one that advertises PEP 658 metadata, and the core
// package, which is the one that declares Requires-Python. A resolver
// therefore has a graph to walk and a version to choose (spec §13.1).
func family(name string) []*Project {
	app, lib, core := name+"-app", name+"-lib", name+"-core"
	return []*Project{
		{Name: app, Dists: []*Dist{
			buildDist(distSpec{project: app, version: "1.0.0", requires: []string{lib + ">=1.0"}, upload: wheelEpoch}),
			buildDist(distSpec{project: app, version: "1.1.0", requires: []string{lib + ">=1.0"}, upload: wheelEpoch.Add(24 * time.Hour)}),
		}},
		{Name: lib, Dists: []*Dist{
			buildDist(distSpec{project: lib, version: "1.0.0", requires: []string{core}, coreMetadata: true, upload: wheelEpoch}),
		}},
		{Name: core, Dists: []*Dist{
			buildDist(distSpec{project: core, version: "1.0.0", requiresPython: ">=3.6", upload: wheelEpoch}),
		}},
	}
}

// escape is the wheel filename form of a project name (PEP 427): every run of
// "-", "_" and "." becomes one "_".
func escape(name string) string {
	var b strings.Builder
	prev := false
	for _, r := range name {
		if r == '-' || r == '_' || r == '.' {
			if !prev {
				b.WriteByte('_')
			}
			prev = true
			continue
		}
		prev = false
		b.WriteRune(r)
	}
	return b.String()
}

// buildDist generates one pure-Python wheel. It is a real zip with a correct
// METADATA, WHEEL and RECORD, because pip — from 9.0.3 to the current one —
// verifies all three; a hand-waved archive would fail in the oldest row only,
// and long after the install looked fine.
func buildDist(s distSpec) *Dist {
	module := strings.ReplaceAll(escape(s.project), "-", "_")
	dist := escape(s.project)
	info := fmt.Sprintf("%s-%s.dist-info", dist, s.version)

	files := []struct{ name, body string }{
		{module + "/__init__.py", pyInit(s.project, s.version)},
		{info + "/METADATA", metadataDoc(s)},
		{info + "/WHEEL", wheelDoc()},
	}
	var record strings.Builder
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range files {
		write(zw, f.name, f.body)
		sum := sha256.Sum256([]byte(f.body))
		fmt.Fprintf(&record, "%s,sha256=%s,%d\n", f.name,
			base64.RawURLEncoding.EncodeToString(sum[:]), len(f.body))
	}
	// RECORD names itself with neither a hash nor a size: it cannot hash its
	// own contents (PEP 376).
	fmt.Fprintf(&record, "%s/RECORD,,\n", info)
	write(zw, info+"/RECORD", record.String())
	if err := zw.Close(); err != nil {
		panic("fixture: " + err.Error())
	}

	meta := []byte(metadataDoc(s))
	body := buf.Bytes()
	return &Dist{
		Project: s.project, Version: s.version, Module: module,
		Filename:       fmt.Sprintf("%s-%s-py3-none-any.whl", dist, s.version),
		Bytes:          body,
		SHA256:         hexSum(body),
		Metadata:       meta,
		MetadataSHA256: hexSum(meta),
		CoreMetadata:   s.coreMetadata,
		RequiresPython: s.requiresPython,
		UploadTime:     s.upload,
	}
}

func write(zw *zip.Writer, name, body string) {
	h := &zip.FileHeader{Name: name, Method: zip.Deflate, Modified: wheelEpoch}
	w, err := zw.CreateHeader(h)
	if err != nil {
		panic("fixture: " + err.Error())
	}
	if _, err := w.Write([]byte(body)); err != nil {
		panic("fixture: " + err.Error())
	}
}

func hexSum(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func pyInit(project, version string) string {
	return fmt.Sprintf("# KissMirror end-to-end fixture package.\n__version__ = %q\nPROJECT = %q\n", version, project)
}

// metadataDoc is the METADATA of the wheel and, byte for byte, the document
// served as <file>.metadata: PEP 658 says they are the same document.
func metadataDoc(s distSpec) string {
	var b strings.Builder
	b.WriteString("Metadata-Version: 2.1\n")
	fmt.Fprintf(&b, "Name: %s\n", s.project)
	fmt.Fprintf(&b, "Version: %s\n", s.version)
	b.WriteString("Summary: A KissMirror end-to-end fixture package.\n")
	b.WriteString("Author: KissMirror\n")
	b.WriteString("License: MIT\n")
	if s.requiresPython != "" {
		fmt.Fprintf(&b, "Requires-Python: %s\n", s.requiresPython)
	}
	for _, r := range s.requires {
		fmt.Fprintf(&b, "Requires-Dist: %s\n", r)
	}
	b.WriteString("\nGenerated by the KissMirror offline client matrix.\n")
	return b.String()
}

func wheelDoc() string {
	return "Wheel-Version: 1.0\nGenerator: kissmirror-fixture 1.0\nRoot-Is-Purelib: true\nTag: py3-none-any\n"
}
