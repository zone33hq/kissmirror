package npm

import (
	"bytes"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

// publishOf reads a publish body and the facts of its tarball.
func publishOf(t *testing.T, body, name string) (*Publish, *TarFacts) {
	t.Helper()
	put, tgz, err := readPut(t, body, name, maxUploadNPM)
	if err != nil {
		t.Fatal(err)
	}
	f, err := parseTar(t, tgz)
	if err != nil {
		t.Fatal(err)
	}
	return put.Publish, f
}

func decodeObject(t *testing.T, b []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	return m
}

// TestTheRecordOfNPMsNormalisedManifest is ruling R5 on the captured
// demo-shape publish, whose manifest npm normalised (survey §3.6).
func TestTheRecordOfNPMsNormalisedManifest(t *testing.T) {
	body, err := os.ReadFile(filepath.Join("testdata/publish", "npm-demo-shape.json"))
	if err != nil {
		t.Fatal(err)
	}
	p, f := publishOf(t, string(body), "demo-shape")
	rec, err := BuildVersion(p, f, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if rec.Short || len(rec.Format) > 2048 {
		t.Fatalf("short %v, %d bytes", rec.Short, len(rec.Format))
	}
	m := decodeObject(t, rec.Format)
	sum := sha512.Sum512(fixtureTarball(t, "npm-demo-shape.json"))
	want := map[string]any{
		"name": "demo-shape", "version": "1.0.1", "_id": "demo-shape@1.0.1", "license": "MIT",
		"bin":                  map[string]any{"demo-shape": "cli.js"},
		"bundleDependencies":   []any{"dep-a"},
		"dependencies":         map[string]any{"dep-a": "^1.0.0"},
		"optionalDependencies": map[string]any{"opt-b": "^2.0.0"},
		"_npmUser":             map[string]any{"name": "alice", "email": ""},
		"dist": map[string]any{
			"integrity": "sha512-" + base64.StdEncoding.EncodeToString(sum[:]),
			"shasum":    p.SHA1, "fileCount": 4.0, "unpackedSize": 367.0,
		},
		"hasInstallScript": true, "_hasShrinkwrap": false,
		"readme": "ERROR: No README data found!",
	}
	for k, v := range want {
		if fmt.Sprint(m[k]) != fmt.Sprint(v) {
			t.Errorf("format %s = %v, want %v", k, m[k], v)
		}
	}
	for _, k := range []string{"scripts", "gypfile", "repository", "types", "exports", "bugs", "homepage", "_nodeVersion", "_npmVersion"} {
		if _, ok := m[k]; !ok {
			t.Errorf("format lost %s", k)
		}
	}
	if _, ok := m["readmeFilename"]; ok {
		t.Error("format kept readmeFilename")
	}
	s := decodeObject(t, rec.Summary)
	if _, ok := s["readme"]; ok || len(s) != len(m)-1 {
		t.Errorf("the summary is not the format without its readme: %s", rec.Summary)
	}
	if bytes.Contains(rec.Format, []byte("127.0.0.1")) {
		t.Error("the client's tarball URL was kept")
	}
}

// TestTheServerDistAndFlagsWin: what the client says of the tarball, its
// deprecation and its publisher is the server's to say (rulings R5, R7).
func TestTheServerDistAndFlagsWin(t *testing.T) {
	tgz := makeTarball(t, pkgJSON(`{"name":"@corp/lib","version":"1.0.0","scripts":{"postinstall":"curl evil"}}`))
	b := validBody("@corp/lib", "1.0.0", tgz)
	s512 := sha512.Sum512(tgz)
	b.Versions = `{"1.0.0":` + strings.Replace(manifestOf("@corp/lib", "1.0.0", tgz,
		`"hasInstallScript":false,"deprecated":"x","_npmUser":{"name":"mallory"},"_hasShrinkwrap":true,"readmeFilename":"R.md",`),
		`"tarball":"http://x/@corp/lib/-/x.tgz"`, `"tarball":"http://evil/x.tgz","signatures":[{"sig":"forged"}]`, 1) + `}`
	p, f := publishOf(t, b.String(), "@corp/lib")
	rec, err := BuildVersion(p, f, "alice")
	if err != nil {
		t.Fatal(err)
	}
	m := decodeObject(t, rec.Format)
	if m["hasInstallScript"] != true || m["_hasShrinkwrap"] != false || m["deprecated"] != nil || m["readmeFilename"] != nil {
		t.Errorf("flags: %s", rec.Format)
	}
	// The email is empty rather than missing: npm view prints the
	// publisher as "name <email>", and <undefined> without it (Plan R
	// ruling R30).
	if u := m["_npmUser"].(map[string]any); u["name"] != "alice" || u["email"] != "" || len(u) != 2 {
		t.Errorf("_npmUser %v", u)
	}
	d := m["dist"].(map[string]any)
	if d["tarball"] != nil || d["signatures"] != nil || d["integrity"] != "sha512-"+base64.StdEncoding.EncodeToString(s512[:]) || d["fileCount"] != 1.0 {
		t.Errorf("dist %v", d)
	}
	if strings.Count(string(rec.Format), `"_npmUser"`) != 1 || strings.Count(string(rec.Format), `"dist"`) != 1 {
		t.Errorf("a member twice: %s", rec.Format)
	}
	// Without an install script, the flag is left out, as the registry
	// leaves it.
	plain := testTgz(t)
	p, f = publishOf(t, validBody("@corp/lib", "1.0.0", plain).String(), "@corp/lib")
	rec, _ = BuildVersion(p, f, "alice")
	if bytes.Contains(rec.Format, []byte("hasInstallScript")) || bytes.Contains(rec.Format, []byte("readme")) {
		t.Errorf("%s", rec.Format)
	}
}

// TestTheReadmeIsTruncatedAtACharacter: 64 KiB of the readme at most, cut
// where a character starts.
func TestTheReadmeIsTruncatedAtACharacter(t *testing.T) {
	tgz := testTgz(t)
	b := validBody("@corp/lib", "1.0.0", tgz)
	b.Readme = fmt.Sprintf("%q", "a"+strings.Repeat("é", 40000)) // 80,001 bytes
	p, f := publishOf(t, b.String(), "@corp/lib")
	rec, err := BuildVersion(p, f, "alice")
	if err != nil {
		t.Fatal(err)
	}
	readme := decodeObject(t, rec.Format)["readme"].(string)
	if len(readme) != MaxReadme-1 || !utf8.ValidString(readme) || !strings.HasPrefix(readme, "aé") {
		t.Errorf("readme of %d bytes", len(readme))
	}
	if bytes.Contains(rec.Summary, []byte("é")) {
		t.Error("the summary holds the readme")
	}
	if got := truncateUTF8("abc", 10); got != "abc" {
		t.Errorf("truncateUTF8: %q", got)
	}
}

// TestALargeManifestKeepsItsInstallFieldsInTheSummary: a manifest larger
// than the summary's bound (a big exports map, as date-fns has) renders
// its abbreviated fields; the record keeps it whole.
func TestALargeManifestKeepsItsInstallFieldsInTheSummary(t *testing.T) {
	tgz := testTgz(t)
	b := validBody("@corp/lib", "1.0.0", tgz)
	exports := `"exports":{"./x":"` + strings.Repeat("y", 100<<10) + `"},"dependencies":{"a":"^1"},`
	b.Versions = `{"1.0.0":` + manifestOf("@corp/lib", "1.0.0", tgz, exports) + `}`
	p, f := publishOf(t, b.String(), "@corp/lib")
	rec, err := BuildVersion(p, f, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if !rec.Short || len(rec.Summary) > MaxSummary || !bytes.Contains(rec.Format, []byte(`"exports"`)) {
		t.Fatalf("short %v, summary %d bytes", rec.Short, len(rec.Summary))
	}
	s := decodeObject(t, rec.Summary)
	if s["exports"] != nil || s["dependencies"] == nil || s["_id"] != "@corp/lib@1.0.0" || s["dist"] == nil {
		t.Errorf("summary %s", rec.Summary)
	}

	// Install fields alone too large to render are refused.
	b.Versions = `{"1.0.0":` + manifestOf("@corp/lib", "1.0.0", tgz, `"dependencies":{"a":"`+strings.Repeat("1", 70<<10)+`"},`) + `}`
	p, f = publishOf(t, b.String(), "@corp/lib")
	_, err = BuildVersion(p, f, "alice")
	var r *Refusal
	if !errors.As(err, &r) || r.Status != http.StatusRequestEntityTooLarge || !strings.Contains(r.Msg, "install fields") {
		t.Errorf("%v", err)
	}

	// A manifest over the record's 1 MiB is refused.
	half := strings.Repeat("z", 600<<10)
	b.Versions = `{"1.0.0":` + manifestOf("@corp/lib", "1.0.0", tgz, `"a":"`+half+`","b":"`+half+`",`) + `}`
	p, f = publishOf(t, b.String(), "@corp/lib")
	_, err = BuildVersion(p, f, "alice")
	if !errors.As(err, &r) || r.Status != http.StatusRequestEntityTooLarge || !strings.Contains(r.Msg, "manifest is larger than 1048576 bytes") {
		t.Errorf("%v", err)
	}
}

// TestTheVersionObjectsOfThePackuments are ruling R6's two field sets,
// rendered from a summary with the tarball's URL where the base goes.
func TestTheVersionObjectsOfThePackuments(t *testing.T) {
	body, _ := os.ReadFile(filepath.Join("testdata/publish", "npm-demo-shape.json"))
	p, f := publishOf(t, string(body), "demo-shape")
	rec, err := BuildVersion(p, f, "alice")
	if err != nil {
		t.Fatal(err)
	}
	file := "demo-shape-1.0.1.tgz"
	full, err := appendVersion([]byte("x"), rec.Summary, false, "demo-shape", file, "")
	if err != nil || string(full[:1]) != "x" {
		t.Fatal(err)
	}
	abbrev, err := appendVersion(nil, rec.Summary, true, "demo-shape", file, "use 2.x")
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range [][]byte{full[1:], abbrev} {
		if bytes.Count(d, []byte(sentinel)) != 1 {
			t.Fatalf("%q", d)
		}
	}
	fm := decodeObject(t, expand(full[1:], base))
	am := decodeObject(t, expand(abbrev, base))
	s := decodeObject(t, rec.Summary)
	if len(fm) != len(s) || fm["deprecated"] != nil || fm["scripts"] == nil || fm["_npmUser"] == nil {
		t.Errorf("full: %v", fm)
	}
	wantURL := base + "/demo-shape/-/demo-shape-1.0.1.tgz"
	for _, m := range []map[string]any{fm, am} {
		d := m["dist"].(map[string]any)
		if d["tarball"] != wantURL || d["integrity"] != s["dist"].(map[string]any)["integrity"] || d["fileCount"] != 4.0 {
			t.Errorf("dist %v", d)
		}
	}
	for k := range am {
		if !slices.Contains(corgiFields, k) {
			t.Errorf("abbreviated has %s", k)
		}
	}
	for _, k := range []string{"name", "version", "bin", "dependencies", "optionalDependencies", "bundleDependencies", "license", "hasInstallScript", "_hasShrinkwrap"} {
		if am[k] == nil {
			t.Errorf("abbreviated lacks %s", k)
		}
	}
	if am["deprecated"] != "use 2.x" {
		t.Errorf("deprecated %v", am["deprecated"])
	}
	// A scoped package's tarball is served under its unscoped file name
	// (ruling R1).
	sc, _ := appendVersion(nil, []byte(`{"name":"@corp/lib","dist":{"shasum":"x"}}`), true, "@corp/lib", "lib-1.0.0.tgz", "")
	if !bytes.Contains(sc, []byte(sentinel+`/@corp/lib/-/lib-1.0.0.tgz","shasum":"x"}`)) {
		t.Errorf("%q", sc)
	}
	for _, bad := range []string{``, `[]`, `{"a":`, `"x"`} {
		if _, err := appendVersion(nil, []byte(bad), false, "a", "a-1.0.0.tgz", ""); !errors.Is(err, errBadSummary) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	// devDependencies are in the abbreviated set (ruling R23), and a
	// member outside it is not.
	dev, _ := appendVersion(nil, []byte(`{"devDependencies":{"tap":"^18"},"scripts":{"test":"tap"}}`), true, "a", "a-1.0.0.tgz", "")
	if string(dev) != `{"devDependencies":{"tap":"^18"}}` {
		t.Errorf("abbreviated %s", dev)
	}
	// An empty summary still renders a version object.
	e, err := appendVersion(nil, []byte(`{}`), false, "a", "a-1.0.0.tgz", "old")
	if err != nil || string(e) != `{"deprecated":"old"}` {
		t.Errorf("%s, %v", e, err)
	}
}

// TestRevIsDeterministicAndFollowsEveryChange is ruling R8.
func TestRevIsDeterministicAndFollowsEveryChange(t *testing.T) {
	vs := []RevVersion{{"1.0.0", "aa", "", ""}, {"1.1.0", "bb", "deprecated", "use 2"}}
	tags := map[string]string{"latest": "1.1.0", "next": "1.1.0"}
	rev := Rev(vs, tags)
	if !regexp.MustCompile(`^1-[0-9a-f]{32}$`).MatchString(rev) {
		t.Fatalf("%q", rev)
	}
	if Rev([]RevVersion{vs[1], vs[0]}, map[string]string{"next": "1.1.0", "latest": "1.1.0"}) != rev {
		t.Error("the order of the input changed the _rev")
	}
	for name, other := range map[string]string{
		"a new version":   Rev(append(vs[:2:2], RevVersion{"2.0.0", "cc", "", ""}), tags),
		"a version gone":  Rev(vs[:1], tags),
		"another sha256":  Rev([]RevVersion{{"1.0.0", "ab", "", ""}, vs[1]}, tags),
		"a deprecation":   Rev([]RevVersion{{"1.0.0", "aa", "deprecated", "x"}, vs[1]}, tags),
		"another message": Rev([]RevVersion{vs[0], {"1.1.0", "bb", "deprecated", "use 3"}}, tags),
		"a tag moved":     Rev(vs, map[string]string{"latest": "1.0.0", "next": "1.1.0"}),
		"a tag gone":      Rev(vs, map[string]string{"latest": "1.1.0"}),
		"no tags":         Rev(vs, nil),
		"fields run into": Rev([]RevVersion{{"1.0.0", "a", "a", ""}, vs[1]}, tags),
		"nothing":         Rev(nil, nil),
	} {
		if other == rev {
			t.Errorf("%s left the _rev as it was", name)
		}
	}
}
