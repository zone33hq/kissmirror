package pypi

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/textproto"
	"strings"
	"testing"
)

// formField is one part of a test form: a field, or the content part when
// file is set.
type formField struct {
	name, value string
	file        string // the content part's filename
}

// buildForm writes a multipart/form-data body with the parts in order, as
// twine, uv and poetry do (fields, then the content part last).
func buildForm(t testing.TB, parts ...formField) (string, []byte) {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for _, p := range parts {
		var err error
		var pw io.Writer
		if p.file != "" {
			pw, err = w.CreateFormFile(p.name, p.file)
		} else {
			pw, err = w.CreateFormField(p.name)
		}
		if err == nil {
			_, err = io.WriteString(pw, p.value)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return w.FormDataContentType(), buf.Bytes()
}

// twineFields are the fields twine 7 (the version tested) sends for a wheel, before the file.
func twineFields() []formField {
	return []formField{
		{name: ":action", value: "file_upload"},
		{name: "protocol_version", value: "1"},
		{name: "metadata_version", value: "2.4"},
		{name: "name", value: "Zope.Interface"},
		{name: "version", value: "7.0.1"},
		{name: "filetype", value: "bdist_wheel"},
		{name: "pyversion", value: "py3"},
		{name: "classifiers", value: "Framework :: Zope :: 3"},
		{name: "classifiers", value: "Programming Language :: Python :: 3"},
		{name: "requires_python", value: ">=3.8"},
		{name: "sha256_digest", value: strings.Repeat("ab", 32)},
	}
}

// readAllForm reads a form the way the upload handler does: the fields,
// the content to its end, then Finish.
func readAllForm(ct string, body io.Reader) (*UploadForm, []byte, error) {
	f, err := ReadUploadForm(ct, body)
	if err != nil {
		return nil, nil, err
	}
	content, err := io.ReadAll(f.Content)
	if err != nil {
		return f, content, err
	}
	return f, content, f.Finish()
}

func TestReadUploadFormTwine(t *testing.T) {
	parts := append(twineFields(), formField{name: "content", value: "PK\x03\x04 the wheel", file: "zope_interface-7.0.1-py3-none-any.whl"})
	ct, body := buildForm(t, parts...)
	f, content, err := readAllForm(ct, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "PK\x03\x04 the wheel" || f.Filename != "zope_interface-7.0.1-py3-none-any.whl" {
		t.Errorf("content %q, filename %q", content, f.Filename)
	}
	if f.Value("name") != "Zope.Interface" || f.Value("version") != "7.0.1" || f.Value("missing") != "" {
		t.Errorf("fields %v", f.Fields)
	}
	if c := f.Fields["classifiers"]; len(c) != 2 || c[1] != "Programming Language :: Python :: 3" {
		t.Errorf("repeated field kept as %q", c)
	}
}

// TestReadUploadFormStreams proves the content part is not read by
// ReadUploadForm: it returns having read only the head of a body whose file
// is 64 MiB, and the file then streams through Content.
func TestReadUploadFormStreams(t *testing.T) {
	const size = 64 << 20
	ct, form := buildForm(t, formField{name: ":action", value: "file_upload"}, formField{name: "content", value: "@", file: "a-1.0.tar.gz"})
	// Put a generated file in place of the content part's one byte.
	cut := bytes.LastIndexByte(form, '@')
	counted := &countingReader{r: io.MultiReader(bytes.NewReader(form[:cut]), io.LimitReader(zeros{}, size), bytes.NewReader(form[cut+1:]))}
	f, err := ReadUploadForm(ct, counted)
	if err != nil {
		t.Fatal(err)
	}
	if counted.n > 64<<10 {
		t.Errorf("ReadUploadForm read %d bytes of a %d-byte body before returning", counted.n, size)
	}
	n, err := io.Copy(io.Discard, f.Content)
	if err != nil || n != size {
		t.Fatalf("content: %d bytes, %v", n, err)
	}
	if err := f.Finish(); err != nil {
		t.Fatal(err)
	}
}

func TestReadUploadFormRefusals(t *testing.T) {
	content := formField{name: "content", value: "x", file: "a-1.0.tar.gz"}
	action := formField{name: ":action", value: "file_upload"}
	for _, tc := range []struct {
		name  string
		parts []formField
		want  error
	}{
		{"no :action", []formField{{name: "name", value: "a"}, content}, ErrNoAction},
		{"no :action, no content", []formField{{name: "name", value: "a"}}, ErrNoAction},
		{"another action", []formField{{name: ":action", value: "submit"}, content}, ErrNotFileUpload},
		{"two actions", []formField{action, action, content}, ErrNotFileUpload},
		{"no content", []formField{action, {name: "name", value: "a"}}, ErrNoContent},
		{"no parts", nil, ErrNoAction},
		{"a field after content", []formField{action, content, {name: "sha256_digest", value: "aa"}}, ErrFieldAfterContent},
		{"two content parts", []formField{action, content, content}, ErrFieldAfterContent},
		{"content without filename", []formField{action, {name: "content", value: "x"}}, ErrMalformedForm},
	} {
		ct, body := buildForm(t, tc.parts...)
		_, _, err := readAllForm(ct, bytes.NewReader(body))
		if !errors.Is(err, tc.want) || !errors.Is(err, ErrBadForm) {
			t.Errorf("%s: %v; want %v", tc.name, err, tc.want)
		}
	}
	// The text the handler answers with (Plan Q ruling Q7).
	if ErrFieldAfterContent.Error() != "pypi: the content part must be the last one" {
		t.Errorf("ErrFieldAfterContent says %q", ErrFieldAfterContent)
	}
}

func TestReadUploadFormContentType(t *testing.T) {
	ct, body := buildForm(t, formField{name: ":action", value: "file_upload"}, formField{name: "content", value: "x", file: "a-1.0.tar.gz"})
	for _, bad := range []string{
		"",
		"application/json",
		"multipart/mixed; boundary=abc",
		"multipart/form-data",
		"multipart/form-data; boundary=",
		"multipart/form-data; boundary=\"" + strings.Repeat("a", 71) + "\"",
		"multipart/form-data; boundary=\"abc \"",
		"multipart/form-data; boundary=\"a\\\"b\"",
		"multipart/form-data; boundary=abc; x=" + strings.Repeat("a", maxContentType),
	} {
		if _, err := ReadUploadForm(bad, bytes.NewReader(body)); !errors.Is(err, ErrNotMultipart) {
			t.Errorf("Content-Type %.60q: %v; want ErrNotMultipart", bad, err)
		}
	}
	// A 70-character boundary is the longest RFC 2046 allows.
	long := strings.Repeat("b", 70)
	longBody := bytes.ReplaceAll(body, []byte(strings.TrimPrefix(ct, "multipart/form-data; boundary=")), []byte(long))
	if _, _, err := readAllForm("multipart/form-data; boundary="+long, bytes.NewReader(longBody)); err != nil {
		t.Errorf("a 70-character boundary: %v", err)
	}
	// A body that is not the form its Content-Type says.
	if _, err := ReadUploadForm(ct, strings.NewReader("--nope\r\n")); !errors.Is(err, ErrMalformedForm) {
		t.Errorf("a body with another boundary: %v; want ErrMalformedForm", err)
	}
}

// TestReadUploadFormFieldBounds proves MaxFormField, MaxLongFormField (the
// description and the license, Plan Q ruling Q17), MaxFormFields and
// MaxFormBytes, each at the bound and one past it.
func TestReadUploadFormFieldBounds(t *testing.T) {
	action := formField{name: ":action", value: "file_upload"}
	content := formField{name: "content", value: "x", file: "a-1.0.tar.gz"}
	fields := func(n, size int) []formField {
		out := []formField{action}
		for i := 1; i < n; i++ {
			out = append(out, formField{name: fmt.Sprintf("f%d", i), value: strings.Repeat("v", size)})
		}
		return append(out, content)
	}
	for _, tc := range []struct {
		name  string
		parts []formField
		ok    bool
	}{
		{"a field of MaxFormField bytes", []formField{action, {name: "summary", value: strings.Repeat("d", MaxFormField)}, content}, true},
		{"a field one byte larger", []formField{action, {name: "summary", value: strings.Repeat("d", MaxFormField+1)}, content}, false},
		{"a description of MaxLongFormField bytes", []formField{action, {name: "description", value: strings.Repeat("d", MaxLongFormField)}, content}, true},
		{"a description one byte larger", []formField{action, {name: "description", value: strings.Repeat("d", MaxLongFormField+1)}, content}, false},
		{"a license of MaxLongFormField bytes", []formField{action, {name: "license", value: strings.Repeat("l", MaxLongFormField)}, content}, true},
		{"a license one byte larger", []formField{action, {name: "license", value: strings.Repeat("l", MaxLongFormField+1)}, content}, false},
		{"MaxFormFields fields", fields(MaxFormFields, 1), true},
		{"one field more", fields(MaxFormFields+1, 1), false},
		{"fields under MaxFormBytes together", fields(32, MaxFormField), true},
		{"fields over MaxFormBytes together", fields(33, MaxFormField), false},
		// The long fields count towards MaxFormBytes too.
		{"a description, a license and fields over MaxFormBytes", append([]formField{
			{name: "description", value: strings.Repeat("d", MaxLongFormField)},
			{name: "license", value: strings.Repeat("l", MaxLongFormField)},
		}, fields(2, 1)...), false},
	} {
		ct, body := buildForm(t, tc.parts...)
		_, _, err := readAllForm(ct, bytes.NewReader(body))
		if tc.ok && err != nil {
			t.Errorf("%s: %v", tc.name, err)
		}
		if !tc.ok && !errors.Is(err, ErrFormTooLarge) {
			t.Errorf("%s: %v; want ErrFormTooLarge", tc.name, err)
		}
	}
}

// TestReadUploadFormHeadBound proves maxFormHead: a part header, or a
// preamble, of 4 MiB is refused having read at most maxFormHead bytes.
// mime/multipart alone would read a 10 MiB header, and a preamble of any
// length.
func TestReadUploadFormHeadBound(t *testing.T) {
	const boundary = "xyz"
	ct := "multipart/form-data; boundary=" + boundary
	hugeHeader := "--xyz\r\nContent-Disposition: form-data; name=\":action\"\r\nX-Pad: " + strings.Repeat("p", 4<<20) + "\r\n\r\nfile_upload\r\n--xyz--\r\n"
	preamble := strings.Repeat("preamble line\r\n", (4<<20)/15) + "--xyz\r\n"
	for name, body := range map[string]string{"a 4 MiB part header": hugeHeader, "a 4 MiB preamble": preamble} {
		counted := &countingReader{r: strings.NewReader(body)}
		_, err := ReadUploadForm(ct, counted)
		if !errors.Is(err, ErrFormTooLarge) {
			t.Errorf("%s: %v; want ErrFormTooLarge", name, err)
		}
		if counted.n > maxFormHead {
			t.Errorf("%s: read %d bytes, past maxFormHead", name, counted.n)
		}
	}
}

// TestUploadFormTailBound proves maxFormTail: what follows the content part
// is read no further than that, a huge part header after it included.
func TestUploadFormTailBound(t *testing.T) {
	ct, head := buildForm(t, formField{name: ":action", value: "file_upload"}, formField{name: "content", value: "x", file: "a-1.0.tar.gz"})
	head = bytes.TrimSuffix(head, []byte("--\r\n"))
	boundary := strings.TrimPrefix(ct, "multipart/form-data; boundary=")
	tail := "\r\nContent-Disposition: form-data; name=\"late\"\r\nX-Pad: " + strings.Repeat("p", 1<<20) + "\r\n\r\nv\r\n--" + boundary + "--\r\n"
	counted := &countingReader{r: io.MultiReader(bytes.NewReader(head), strings.NewReader(tail))}
	f, err := ReadUploadForm(ct, counted)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, f.Content); err != nil {
		t.Fatal(err)
	}
	before := counted.n
	if err := f.Finish(); !errors.Is(err, ErrBadForm) {
		t.Errorf("Finish: %v; want a refusal", err)
	}
	if read := counted.n - before; read > maxFormTail {
		t.Errorf("Finish read %d bytes, past maxFormTail", read)
	}
}

// TestReadUploadFormBodyError proves the body's own error is returned as
// itself, not as a refusal of the form: a client that went away is not a
// malformed upload.
func TestReadUploadFormBodyError(t *testing.T) {
	gone := errors.New("the client went away")
	ct, body := buildForm(t, twineFields()...)
	_, err := ReadUploadForm(ct, io.MultiReader(bytes.NewReader(body[:len(body)/2]), errReader{gone}))
	if !errors.Is(err, gone) || errors.Is(err, ErrBadForm) {
		t.Errorf("got %v; want the body's error, not ErrBadForm", err)
	}
}

// TestUploadFormRawFilename proves the content part's filename is the raw
// parameter: a path reaches the file name check, which refuses it.
func TestUploadFormRawFilename(t *testing.T) {
	ct, body := buildForm(t, formField{name: ":action", value: "file_upload"}, formField{name: "content", value: "x", file: "../a-1.0.tar.gz"})
	f, _, err := readAllForm(ct, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if f.Filename != "../a-1.0.tar.gz" {
		t.Errorf("filename %q", f.Filename)
	}
	if _, err := ParseDistFilename(f.Filename); !errors.Is(err, ErrBadFilename) {
		t.Errorf("ParseDistFilename(%q): %v", f.Filename, err)
	}
}

// TestUploadFormFinishEarly proves Finish refuses to run before the content
// has been read, and that a form cut inside the content fails the read.
func TestUploadFormFinishEarly(t *testing.T) {
	ct, body := buildForm(t, formField{name: ":action", value: "file_upload"}, formField{name: "content", value: strings.Repeat("x", 10000), file: "a-1.0.tar.gz"})
	f, err := ReadUploadForm(ct, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Finish(); err == nil || errors.Is(err, ErrBadForm) {
		t.Errorf("Finish before the content was read: %v", err)
	}
	f, err = ReadUploadForm(ct, bytes.NewReader(body[:len(body)-100]))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(f.Content); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("a cut content part: %v", err)
	}
}

// TestUploadFormHeaderQuotedPrintable is a regression guard on the part
// headers mime/multipart interprets: a quoted-printable field is decoded.
func TestUploadFormHeaderQuotedPrintable(t *testing.T) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	h := textproto.MIMEHeader{}
	h.Set("Content-Disposition", `form-data; name=":action"`)
	h.Set("Content-Transfer-Encoding", "quoted-printable")
	pw, _ := w.CreatePart(h)
	io.WriteString(pw, "file=5Fupload")
	fw, _ := w.CreateFormFile("content", "a-1.0.tar.gz")
	io.WriteString(fw, "x")
	w.Close()
	if _, _, err := readAllForm(w.FormDataContentType(), &buf); err != nil {
		t.Errorf("a quoted-printable :action: %v", err)
	}
}

type countingReader struct {
	r io.Reader
	n int
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }
