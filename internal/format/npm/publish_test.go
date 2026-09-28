package npm

import (
	"bytes"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// maxUploadNPM is the npm default max_upload (hosted spec §4).
const maxUploadNPM = 256 << 20

// readPut is ReadPut into a buffer.
func readPut(t testing.TB, body, name string, maxUpload int64) (*Put, []byte, error) {
	t.Helper()
	var tgz bytes.Buffer
	put, err := ReadPut(strings.NewReader(body), name, &tgz, maxUpload)
	return put, tgz.Bytes(), err
}

func hexSum(h interface{ Sum([]byte) []byte }) string { return hex.EncodeToString(h.Sum(nil)) }

// TestThePublishesNPMPNPMAndYarnSend reads the captured bodies (survey §3):
// npm 11, pnpm 12, and yarn berry 4, which sends _attachments first.
func TestThePublishesNPMPNPMAndYarnSend(t *testing.T) {
	for _, c := range []struct {
		file, name, version, access, readme string
	}{
		{"npm-demo-lib.json", "demo-lib", "2.0.2", "", "# demo readme\n"},
		{"npm-demo-shape.json", "demo-shape", "1.0.1", "", "ERROR: No README data found!"},
		{"pnpm-scoped.json", "@corp/pn", "1.1.0", "", ""},
		{"yarn-scoped.json", "@corp/yb", "1.1.0", "restricted", "# @corp/yb\n"},
	} {
		body, err := os.ReadFile(filepath.Join("testdata/publish", c.file))
		if err != nil {
			t.Fatal(err)
		}
		put, tgz, err := readPut(t, string(body), c.name, maxUploadNPM)
		if err != nil {
			t.Fatalf("%s: %v", c.file, err)
		}
		want := fixtureTarball(t, c.file)
		if !bytes.Equal(tgz, want) {
			t.Fatalf("%s: the tarball written is not the attachment", c.file)
		}
		p := put.Publish
		if p == nil || p.Name != c.name || p.Version != c.version || p.Tag != "latest" || p.Access != c.access || p.Readme != c.readme {
			t.Fatalf("%s: %+v", c.file, p)
		}
		s1, s256, s512 := sha1.Sum(want), sha256.Sum256(want), sha512.Sum512(want)
		if p.Size != int64(len(want)) || p.SHA1 != hex.EncodeToString(s1[:]) || p.SHA256 != hex.EncodeToString(s256[:]) || p.SHA512 != hex.EncodeToString(s512[:]) {
			t.Errorf("%s: size and digests %d %s %s %s", c.file, p.Size, p.SHA1, p.SHA256, p.SHA512)
		}
		if !json.Valid(p.Manifest) || !bytes.Contains(p.Manifest, []byte(`"version":"`+c.version+`"`)) {
			t.Errorf("%s: manifest %s", c.file, p.Manifest)
		}
		if bytes.Contains(put.Doc, want[:8]) || !json.Valid(put.Doc) {
			t.Errorf("%s: the document holds the data", c.file)
		}
		f, err := parseTar(t, tgz)
		if err != nil || f.Check(p.Name, p.Version) != nil {
			t.Errorf("%s: the tarball written: %+v, %v", c.file, f, err)
		}
	}
}

// pubBody is a publish body, member by member, each a JSON value; "" leaves
// the member out. String writes it in npm's order, or yarn's when
// attachFirst is set.
type pubBody struct {
	ID, Name, Access, DistTags, Versions, Attachments, Readme, Extra string
	AttachFirst                                                      bool
}

func (b pubBody) String() string {
	var parts []string
	add := func(k, v string) {
		if v != "" {
			parts = append(parts, fmt.Sprintf("%q:%s", k, v))
		}
	}
	if b.AttachFirst {
		add("_attachments", b.Attachments)
	}
	add("_id", b.ID)
	add("name", b.Name)
	add("dist-tags", b.DistTags)
	add("versions", b.Versions)
	add("access", b.Access)
	add("readme", b.Readme)
	if b.Extra != "" {
		parts = append(parts, b.Extra)
	}
	if !b.AttachFirst {
		add("_attachments", b.Attachments)
	}
	return "{" + strings.Join(parts, ",") + "}"
}

// manifestOf is a version manifest whose dist is tgz's.
func manifestOf(name, version string, tgz []byte, extra string) string {
	s512, s1 := sha512.Sum512(tgz), sha1.Sum(tgz)
	return fmt.Sprintf(`{"name":%q,"version":%q,"_id":"%s@%s",%s"dist":{"integrity":"sha512-%s","shasum":"%x","tarball":"http://x/%s/-/x.tgz"}}`,
		name, version, name, version, extra, base64.StdEncoding.EncodeToString(s512[:]), s1, name)
}

// validBody is a valid publish of name@version with the tarball tgz.
func validBody(name, version string, tgz []byte) pubBody {
	file := unscoped(name) + "-" + version + ".tgz"
	return pubBody{
		ID: fmt.Sprintf("%q", name), Name: fmt.Sprintf("%q", name), Access: "null",
		DistTags:    fmt.Sprintf(`{"latest":%q}`, version),
		Versions:    fmt.Sprintf(`{%q:%s}`, version, manifestOf(name, version, tgz, "")),
		Attachments: fmt.Sprintf(`{%q:{"content_type":"application/octet-stream","data":%q,"length":%d}}`, file, base64.StdEncoding.EncodeToString(tgz), len(tgz)),
	}
}

// testTgz is a small valid tarball.
func testTgz(t testing.TB) []byte {
	return makeTarball(t, pkgJSON(`{"name":"@corp/lib","version":"1.0.0"}`), tarEntry{name: "package/index.js", body: "module.exports = 1\n"})
}

func wantPutRefusal(t *testing.T, err error, status int, want string) {
	t.Helper()
	var r *Refusal
	if !errors.As(err, &r) || !errors.Is(err, ErrRefused) || r.Status != status || !strings.Contains(r.Msg, want) {
		t.Errorf("got %v, want a %d saying %q", err, status, want)
	}
}

// TestTheOrderOfMembersDoesNotMatter: yarn's order, npm's, and the data
// with every "/" written "\/", read the same.
func TestTheOrderOfMembersDoesNotMatter(t *testing.T) {
	tgz := testTgz(t)
	b := validBody("@corp/lib", "1.0.0", tgz)
	escaped := b
	escaped.Attachments = strings.ReplaceAll(b.Attachments, "/", `\/`)
	first := b
	first.AttachFirst = true
	var want *Publish
	for i, body := range []pubBody{b, first, escaped} {
		put, got, err := readPut(t, body.String(), "@corp/lib", maxUploadNPM)
		if err != nil {
			t.Fatalf("body %d: %v", i, err)
		}
		if !bytes.Equal(got, tgz) {
			t.Fatalf("body %d: the tarball differs", i)
		}
		if want == nil {
			want = put.Publish
		} else if fmt.Sprint(*put.Publish) != fmt.Sprint(*want) {
			t.Errorf("body %d: %+v, want %+v", i, put.Publish, want)
		}
	}
	if !strings.Contains(escaped.Attachments, `\/`) {
		t.Fatal("the base64 has no slash to escape")
	}
}

// TestPublishRefusals proves each check of ruling R15 with its own body.
func TestPublishRefusals(t *testing.T) {
	tgz := testTgz(t)
	ok := validBody("@corp/lib", "1.0.0", tgz)
	other := makeTarball(t, pkgJSON(`{"name":"@corp/lib","version":"1.0.0"}`))
	for _, c := range []struct {
		want string
		edit func(b *pubBody)
	}{
		{"provenance is not supported", func(b *pubBody) {
			b.Attachments = strings.TrimSuffix(b.Attachments, "}") + `,"@corp/lib-1.0.0.sigstore":{"data":"e30="}}`
		}},
		{"exactly one attachment, its tarball: this one has", func(b *pubBody) {
			b.Attachments = strings.TrimSuffix(b.Attachments, "}") + `,"b.tgz":{"data":"e30="}}`
		}},
		{"exactly one attachment, its tarball: this one has none", func(b *pubBody) { b.Attachments = `{}` }},
		{"exactly one attachment, its tarball: this one has none", func(b *pubBody) { b.Attachments = `null` }},
		{`the attachment "x.tar" is not a .tgz tarball`, func(b *pubBody) { b.Attachments = `{"x.tar":{"data":"e30="}}` }},
		{"has no data", func(b *pubBody) { b.Attachments = `{"x.tgz":{"length":2}}` }},
		{"has no data", func(b *pubBody) { b.Attachments = `{"x.tgz":{"data":1}}` }},
		{"more than one data member", func(b *pubBody) { b.Attachments = `{"x.tgz":{"data":"e30=","data":"e30="}}` }},
		{"the tarball is empty", func(b *pubBody) { b.Attachments = `{"x.tgz":{"data":"","length":0}}` }},
		{"is not the 3 bytes", func(b *pubBody) { b.Attachments = `{"x.tgz":{"data":"YWJj","length":4}}` }},
		{`length "" is not`, func(b *pubBody) { b.Attachments = `{"x.tgz":{"data":"YWJj"}}` }},
		{"an escape other than \\/", func(b *pubBody) { b.Attachments = `{"x.tgz":{"data":"YW\u004Aj"}}` }},
		{"an escape other than \\/", func(b *pubBody) { b.Attachments = `{"x.tgz":{"data":"YWJ\"j"}}` }},
		{"an escape other than \\/", func(b *pubBody) { b.Attachments = `{"x.tgz":{"data":"YWJj\\"}}` }},
		{"is not standard base64: it has '-'", func(b *pubBody) { b.Attachments = `{"x.tgz":{"data":"YW-j"}}` }},
		{"not standard base64 with its padding", func(b *pubBody) { b.Attachments = `{"x.tgz":{"data":"YWJjZA"}}` }},
		{"is not standard base64", func(b *pubBody) { b.Attachments = `{"x.tgz":{"data":"YQ==YWJj"}}` }},
		{"is not standard base64", func(b *pubBody) { b.Attachments = `{"x.tgz":{"data":"YR=="}}` }},
		{"the body has no name", func(b *pubBody) { b.Name = "" }},
		{`the body's name "@corp/other" is not the package of the URL, @corp/lib`, func(b *pubBody) { b.Name = `"@corp/other"` }},
		{`the body's _id "\"x\"" is not its name`, func(b *pubBody) { b.ID = `"x"` }},
		{`the body has two "name" members`, func(b *pubBody) { b.Extra = `"name":"@corp/lib"` }},
		{"the body has no versions object", func(b *pubBody) { b.Versions = "" }},
		{"exactly one version: this one has 0", func(b *pubBody) { b.Versions = "{}" }},
		{"exactly one version: this one has 2", func(b *pubBody) {
			b.Versions = fmt.Sprintf(`{"1.0.0":%s,"1.0.1":%s}`, manifestOf("@corp/lib", "1.0.0", tgz, ""), manifestOf("@corp/lib", "1.0.1", tgz, ""))
		}},
		{"versions with build metadata are not accepted", func(b *pubBody) {
			b.Versions = fmt.Sprintf(`{"1.0.0+b":%s}`, manifestOf("@corp/lib", "1.0.0+b", tgz, ""))
			b.DistTags = `{"latest":"1.0.0+b"}`
		}},
		{"not a canonical semver version", func(b *pubBody) {
			b.Versions = fmt.Sprintf(`{"v1.0.0":%s}`, manifestOf("@corp/lib", "v1.0.0", tgz, ""))
		}},
		{"version 1.0.0 is not an object", func(b *pubBody) { b.Versions = `{"1.0.0":"x"}` }},
		{`version 1.0.0 names package "\"@corp/other\"", not @corp/lib`, func(b *pubBody) {
			b.Versions = fmt.Sprintf(`{"1.0.0":%s}`, manifestOf("@corp/other", "1.0.0", tgz, ""))
		}},
		{`version 1.0.0 says it is version`, func(b *pubBody) {
			b.Versions = `{"1.0.0":` + strings.Replace(manifestOf("@corp/lib", "1.0.0", tgz, ""), `"version":"1.0.0"`, `"version":"1.0.1"`, 1) + `}`
		}},
		{`version 1.0.0 has _id`, func(b *pubBody) {
			b.Versions = `{"1.0.0":` + strings.Replace(manifestOf("@corp/lib", "1.0.0", tgz, ""), `"_id":"@corp/lib@1.0.0"`, `"_id":"x"`, 1) + `}`
		}},
		{`version 1.0.0 has two "main" members`, func(b *pubBody) {
			b.Versions = fmt.Sprintf(`{"1.0.0":%s}`, manifestOf("@corp/lib", "1.0.0", tgz, `"main":"a","m\u0061in":"b",`))
		}},
		{"the body has no dist-tags object", func(b *pubBody) { b.DistTags = "" }},
		{"exactly one dist-tag: this one sets 2", func(b *pubBody) { b.DistTags = `{"latest":"1.0.0","next":"1.0.0"}` }},
		{"exactly one dist-tag: this one sets 0", func(b *pubBody) { b.DistTags = `{}` }},
		{"Tag name must not be a valid SemVer range: 1.x", func(b *pubBody) { b.DistTags = `{"1.x":"1.0.0"}` }},
		{`the dist-tag latest names "\"0.9.0\"", not the version published, 1.0.0`, func(b *pubBody) { b.DistTags = `{"latest":"0.9.0"}` }},
		{`the body's access "\"private\"" is not public or restricted`, func(b *pubBody) { b.Access = `"private"` }},
		{"has no sha512 in its dist.integrity", func(b *pubBody) {
			b.Versions = `{"1.0.0":` + strings.Replace(manifestOf("@corp/lib", "1.0.0", tgz, ""), `"integrity":"sha512-`, `"x":"`, 1) + `}`
		}},
		{"does not match version 1.0.0's dist.integrity", func(b *pubBody) {
			b.Versions = fmt.Sprintf(`{"1.0.0":%s}`, manifestOf("@corp/lib", "1.0.0", other, ""))
		}},
		{"does not match version 1.0.0's dist.shasum", func(b *pubBody) {
			s1 := sha1.Sum(tgz)
			b.Versions = `{"1.0.0":` + strings.Replace(manifestOf("@corp/lib", "1.0.0", tgz, ""), fmt.Sprintf("%x", s1), strings.Repeat("0", 40), 1) + `}`
		}},
		{"is not a sha512", func(b *pubBody) {
			b.Versions = `{"1.0.0":` + strings.Replace(manifestOf("@corp/lib", "1.0.0", tgz, ""), `"integrity":"sha512-`, `"integrity":"sha512-x`, 1) + `}`
		}},
		{"version 1.0.0 has no dist", func(b *pubBody) {
			b.Versions = `{"1.0.0":{"name":"@corp/lib","version":"1.0.0"}}`
		}},
	} {
		b := ok
		c.edit(&b)
		_, _, err := readPut(t, b.String(), "@corp/lib", maxUploadNPM)
		wantPutRefusal(t, err, http.StatusBadRequest, c.want)
	}
	// A name valid for old packages is refused for a new one, in npm's words.
	up := makeTarball(t, pkgJSON(`{"name":"Demo-Upper","version":"1.0.0"}`))
	_, _, err := readPut(t, validBody("Demo-Upper", "1.0.0", up).String(), "Demo-Upper", maxUploadNPM)
	wantPutRefusal(t, err, http.StatusBadRequest, "name can no longer contain capital letters")
}

// TestTheJSONOfTheBodyIsChecked: malformed bodies are 400s, whatever part
// of them is malformed.
func TestTheJSONOfTheBodyIsChecked(t *testing.T) {
	ok := validBody("@corp/lib", "1.0.0", testTgz(t)).String()
	for body, want := range map[string]string{
		`[]`:                       "not a JSON object",
		``:                         "ends too soon",
		ok[:len(ok)-1]:             "ends too soon",
		ok + `x`:                   "more after its JSON object",
		`{"a":tru}`:                "not valid JSON",
		`{"a":"\q"}`:               "not valid JSON",
		`{"a" 1}`:                  "not valid JSON",
		`{"a":1 "b":2}`:            "not valid JSON",
		`{"a":[1 2]}`:              "not valid JSON",
		`{a:1}`:                    "not valid JSON",
		`{"a":{"b":1,}}`:           "not valid JSON",
		`{"a":"` + "\x01" + `"}`:   "not valid JSON",
		`{"a":1}` + "\n \t":        "",
		`{"_attachments":{"x.tgz"`: "ends too soon",
	} {
		put, _, err := readPut(t, body, "@corp/lib", maxUploadNPM)
		if want == "" {
			if err != nil || put.Publish != nil || string(put.Doc) != `{"a":1}` {
				t.Errorf("%q: %v, %+v", body, err, put)
			}
			continue
		}
		wantPutRefusal(t, err, http.StatusBadRequest, want)
	}
}

// TestAMetadataPutIsItsDocument: a body without _attachments is returned
// for ParseMetaPut, compact and whole.
func TestAMetadataPutIsItsDocument(t *testing.T) {
	body := "{\n \"_id\": \"demo-lib\",\n \"versions\": {\"1.0.0\": {\"deprecated\": \"use 2.x\"}},\n \"_rev\": \"7-x\"\n}\n"
	var tgz bytes.Buffer
	put, err := ReadPut(strings.NewReader(body), "demo-lib", &tgz, maxUploadNPM)
	if err != nil || put.Publish != nil || tgz.Len() != 0 {
		t.Fatalf("%+v, %v", put, err)
	}
	if want := `{"_id":"demo-lib","versions":{"1.0.0":{"deprecated":"use 2.x"}},"_rev":"7-x"}`; string(put.Doc) != want {
		t.Errorf("%s, want %s", put.Doc, want)
	}
}

// TestTheBoundsOfAPut proves each bound of ruling R15 with a body just past
// it, and the ones at it that are not too costly to build.
func TestTheBoundsOfAPut(t *testing.T) {
	tgz := testTgz(t)
	mib := strings.Repeat("a", 1<<20)

	// Nesting: 64 levels are read, 65 are not.
	nest := func(n int) string { return `{"a":` + strings.Repeat("[", n-1) + strings.Repeat("]", n-1) + `}` }
	if _, _, err := readPut(t, nest(64), "x", maxUploadNPM); err != nil {
		t.Errorf("64 levels: %v", err)
	}
	_, _, err := readPut(t, nest(65), "x", maxUploadNPM)
	wantPutRefusal(t, err, http.StatusBadRequest, "nests more than 64 levels deep")
	_, _, err = readPut(t, strings.Repeat(`{"a":`, 65)+"1"+strings.Repeat("}", 65), "x", maxUploadNPM)
	wantPutRefusal(t, err, http.StatusBadRequest, "nests more than 64 levels deep")

	// Members: maxJSONMembers are read, one more is not.
	members := func(n int) string {
		var b strings.Builder
		b.WriteString(`{"v":{`)
		for i := range n {
			if i > 0 {
				b.WriteByte(',')
			}
			fmt.Fprintf(&b, `"%d":1`, i)
		}
		b.WriteString("}}")
		return b.String()
	}
	if _, _, err := readPut(t, members(maxJSONMembers), "x", maxUploadNPM); err != nil {
		t.Errorf("%d members: %v", maxJSONMembers, err)
	}
	_, _, err = readPut(t, members(maxJSONMembers+1), "x", maxUploadNPM)
	wantPutRefusal(t, err, http.StatusBadRequest, fmt.Sprintf("more than %d members", maxJSONMembers))

	// Strings: MaxJSONString bytes are read, one more is not; an escape
	// counts its two bytes.
	if _, _, err := readPut(t, `{"a":"`+mib+`"}`, "x", maxUploadNPM); err != nil {
		t.Errorf("a string of 1 MiB: %v", err)
	}
	_, _, err = readPut(t, `{"a":"`+mib+`b"}`, "x", maxUploadNPM)
	wantPutRefusal(t, err, http.StatusRequestEntityTooLarge, "a string of the body is longer than 1048576 bytes")
	_, _, err = readPut(t, `{"a":"`+mib[2:]+`\nb"}`, "x", maxUploadNPM)
	wantPutRefusal(t, err, http.StatusRequestEntityTooLarge, "a string of the body is longer than 1048576 bytes")
	_, _, err = readPut(t, `{"`+mib+`b":1}`, "x", maxUploadNPM)
	wantPutRefusal(t, err, http.StatusRequestEntityTooLarge, "a string of the body is longer than 1048576 bytes")

	// A publish's JSON but its data: 8 MiB, whether it comes before the
	// attachment (checked when the attachment begins) or after it.
	big := make([]string, 9)
	for i := range big {
		big[i] = fmt.Sprintf(`"x%d":"%s"`, i, mib[:1<<20-16])
	}
	b := validBody("@corp/lib", "1.0.0", tgz)
	b.Extra = strings.Join(big, ",")
	_, _, err = readPut(t, b.String(), "@corp/lib", maxUploadNPM)
	wantPutRefusal(t, err, http.StatusRequestEntityTooLarge, "the publish body's JSON, its tarball left out, is larger than 8388608 bytes")
	b.AttachFirst = true
	_, _, err = readPut(t, b.String(), "@corp/lib", maxUploadNPM)
	wantPutRefusal(t, err, http.StatusRequestEntityTooLarge, "the publish body's JSON, its tarball left out, is larger than 8388608 bytes")

	// The tarball: max_upload bytes are accepted, one more is not, cut
	// while it streams.
	ok := validBody("@corp/lib", "1.0.0", tgz)
	if _, _, err := readPut(t, ok.String(), "@corp/lib", int64(len(tgz))); err != nil {
		t.Errorf("a tarball of max_upload bytes: %v", err)
	}
	_, got, err := readPut(t, ok.String(), "@corp/lib", int64(len(tgz)-1))
	wantPutRefusal(t, err, http.StatusRequestEntityTooLarge, fmt.Sprintf("the tarball is larger than the repo's max_upload, %d bytes", len(tgz)-1))
	if len(got) != 0 {
		t.Errorf("%d bytes of a refused tarball were written", len(got))
	}

	// The body: MaxPublishBody once it is a publish, and the space between
	// its tokens counts.
	pad := strings.Repeat(" ", int(MaxPublishBody(3)))
	first := validBody("@corp/lib", "1.0.0", []byte("abc"))
	first.AttachFirst = true
	_, _, err = readPut(t, strings.Replace(first.String(), `"_id"`, pad+`"_id"`, 1), "@corp/lib", 3)
	wantPutRefusal(t, err, http.StatusRequestEntityTooLarge, fmt.Sprintf("the publish body is larger than %d bytes, for a max_upload of 3", MaxPublishBody(3)))
	if MaxPublishBody(3) != 4+16<<20 || MaxPublishBody(256<<20) != 357913944+16<<20 {
		t.Errorf("MaxPublishBody: %d, %d", MaxPublishBody(3), MaxPublishBody(256<<20))
	}
	if MaxPutBody(3) != MaxMetaPut || MaxPutBody(maxUploadNPM) != MaxPublishBody(maxUploadNPM) {
		t.Errorf("MaxPutBody: %d, %d", MaxPutBody(3), MaxPutBody(maxUploadNPM))
	}
}

// TestAMetadataPutIsBoundedAt64MiB: its document, which is held whole.
func TestAMetadataPutIsBoundedAt64MiB(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a 64 MiB body")
	}
	s := `"` + strings.Repeat("a", 1<<20-8) + `"`
	var b strings.Builder
	b.WriteString(`{"versions":{`)
	for i := 0; b.Len() < MaxMetaPut; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `"%d":%s`, i, s)
	}
	b.WriteString("}}")
	_, _, err := readPut(t, b.String(), "x", 1<<30)
	wantPutRefusal(t, err, http.StatusRequestEntityTooLarge, "the body is larger than 67108864 bytes")
}

// failingReader fails after its bytes, as a client that leaves does.
type failingReader struct {
	r   io.Reader
	err error
}

func (f *failingReader) Read(p []byte) (int, error) {
	n, err := f.r.Read(p)
	if err == io.EOF {
		return n, f.err
	}
	return n, err
}

type failingWriter struct{ err error }

func (f failingWriter) Write([]byte) (int, error) { return 0, f.err }

// TestAFailedBodyOrWriterIsNotARefusal: a client that leaves, or a
// staging file that cannot be written, is no refusal to audit (Plan Q's
// lesson).
func TestAFailedBodyOrWriterIsNotARefusal(t *testing.T) {
	body := validBody("@corp/lib", "1.0.0", testTgz(t)).String()
	gone := errors.New("connection reset")
	for _, cut := range []int{0, 10, len(body) / 2, len(body) - 3} {
		_, err := ReadPut(&failingReader{r: strings.NewReader(body[:cut]), err: gone}, "@corp/lib", io.Discard, maxUploadNPM)
		if !errors.Is(err, gone) || errors.Is(err, ErrRefused) {
			t.Errorf("cut at %d: %v", cut, err)
		}
	}
	full := errors.New("disk full")
	_, err := ReadPut(strings.NewReader(body), "@corp/lib", failingWriter{full}, maxUploadNPM)
	if !errors.Is(err, full) || !errors.Is(err, ErrTarballWrite) || errors.Is(err, ErrRefused) {
		t.Errorf("a failing writer: %v", err)
	}
}

// patternReader reads n bytes of a pattern that does not compress.
type patternReader struct{ n, i int64 }

func (p *patternReader) Read(b []byte) (int, error) {
	if p.i >= p.n {
		return 0, io.EOF
	}
	b = b[:min(int64(len(b)), p.n-p.i)]
	for k := range b {
		x := uint64(p.i+int64(k)) * 0x9E3779B97F4A7C15
		b[k] = byte(x >> 56)
	}
	p.i += int64(len(b))
	return len(b), nil
}

// TestALargeTarballStreamsInBoundedMemory is the work check of ruling
// R15: a 16 MiB tarball, in a body built as it is read, is decoded with a
// few chunks of memory, not a copy of the body.
func TestALargeTarballStreamsInBoundedMemory(t *testing.T) {
	const size = 16 << 20
	s512, s1 := sha512.New(), sha1.New()
	io.Copy(io.MultiWriter(s512, s1), &patternReader{n: size})
	manifest := fmt.Sprintf(`{"name":"big","version":"1.0.0","dist":{"integrity":"sha512-%s","shasum":"%x"}}`,
		base64.StdEncoding.EncodeToString(s512.Sum(nil)), s1.Sum(nil))
	head := `{"_id":"big","name":"big","dist-tags":{"latest":"1.0.0"},"versions":{"1.0.0":` + manifest + `},"_attachments":{"big-1.0.0.tgz":{"length":` + fmt.Sprint(size) + `,"data":"`
	pr, pw := io.Pipe()
	go func() {
		enc := base64.NewEncoder(base64.StdEncoding, pw)
		io.Copy(enc, &patternReader{n: size})
		enc.Close()
		pw.Close()
	}()
	body := io.MultiReader(strings.NewReader(head), pr, strings.NewReader(`"}}}`))
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	counted := &countWriter{}
	put, err := ReadPut(body, "big", counted, maxUploadNPM)
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatal(err)
	}
	if put.Publish.Size != size || counted.n != size || put.Publish.SHA512 != hexSum(s512) {
		t.Fatalf("%+v, %d written", put.Publish, counted.n)
	}
	// The pipe and the encoder allocate too; the parse itself holds a
	// chunk of base64 and its decoding.
	if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 2<<20 {
		t.Errorf("%d bytes allocated to stream a %d-byte tarball", alloc, size)
	}
}

type countWriter struct{ n int64 }

func (c *countWriter) Write(p []byte) (int, error) { c.n += int64(len(p)); return len(p), nil }

// TestPaddingIsOnlyAtTheEnd, across the chunks data decodes in.
func TestPaddingIsOnlyAtTheEnd(t *testing.T) {
	chunk := strings.Repeat("QUJD", dataChunk/4-1) + "QQ=="
	for data, want := range map[string]string{
		chunk + "QUJD":                        "more after its base64 padding",
		chunk:                                 "",
		strings.Repeat("QUJD", dataChunk/4+1): "",
	} {
		body := `{"_attachments":{"x.tgz":{"data":"` + data + `"}}}`
		_, _, err := readPut(t, body, "x", maxUploadNPM)
		if want == "" {
			// Decoded whole, then refused for what the body lacks.
			wantPutRefusal(t, err, http.StatusBadRequest, "is not the")
			continue
		}
		wantPutRefusal(t, err, http.StatusBadRequest, want)
	}
}
