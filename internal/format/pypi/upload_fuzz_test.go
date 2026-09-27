package pypi

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"strings"
	"testing"
)

// The fuzz targets of the hosted upload's parsers (Plan Q ruling Q16).

func FuzzPEP440(f *testing.F) {
	for _, s := range []string{"1.0", "v1.0RC1", "1!2.0", "1.0+abc", "1.0.post1.dev2", "1.0-1", "1.0a-dev",
		"0.1a1.post0.dev0+abc.1-2_3", " 1.0 ", "1..0", "1.0+", "", strings.Repeat("9", 200)} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, v string) {
		got, err := NormalizeVersion(v)
		if err != nil {
			if !errors.Is(err, ErrBadVersion) {
				t.Fatalf("NormalizeVersion(%q): %v is not ErrBadVersion", v, err)
			}
			return
		}
		if again, err := NormalizeVersion(got); err != nil || again != got {
			t.Fatalf("NormalizeVersion(%q) = %q, then %q, %v: not idempotent", v, got, again, err)
		}
		if got == "" || got != strings.ToLower(got) || strings.ContainsAny(got, " \t\n\r\f\v-_") {
			t.Fatalf("NormalizeVersion(%q) = %q, which is not canonical", v, got)
		}
		if len(got) > 2*MaxVersion {
			t.Fatalf("NormalizeVersion(%q) = %q grew past its bound", v, got)
		}
	})
}

func FuzzDistFilename(f *testing.F) {
	for _, s := range []string{
		"numpy-2.1.3-cp312-cp312-manylinux_2_17_x86_64.manylinux2014_x86_64.whl",
		"zope.interface-6.0-1b-cp311-cp311-macosx_11_0_arm64.whl",
		"Foo_Bar-v1.0RC1-py3-none-any.whl", "foo-bar-1.0.post1.tar.gz", "Django-1.0.zip",
		"foo-1.0-7-8-py3-none-any.whl", "../foo-1.0.tar.gz", "foo-1.0.whl", "",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, name string) {
		d, err := ParseDistFilename(name)
		if err != nil {
			if !errors.Is(err, ErrBadFilename) {
				t.Fatalf("ParseDistFilename(%q): %v is not ErrBadFilename", name, err)
			}
			return
		}
		if d.Filename != name || len(name) > MaxFilename || strings.ContainsAny(name, "/\\\x00 ") {
			t.Fatalf("ParseDistFilename accepted %q: %+v", name, d)
		}
		if d.Project == "" || !IsNormalized(d.Project) {
			t.Fatalf("ParseDistFilename(%q): project %q is not normalised", name, d.Project)
		}
		if v, err := NormalizeVersion(d.Version); err != nil || v != d.Version {
			t.Fatalf("ParseDistFilename(%q): version %q is not canonical", name, d.Version)
		}
		switch d.Kind {
		case KindWheel:
			if d.Python == "" || d.ABI == "" || d.Platform == "" {
				t.Fatalf("ParseDistFilename(%q): a wheel without its tags: %+v", name, d)
			}
		case KindSdist:
			if d.Python != "" || d.Build != "" {
				t.Fatalf("ParseDistFilename(%q): an sdist with tags: %+v", name, d)
			}
		default:
			t.Fatalf("ParseDistFilename(%q): kind %v", name, d.Kind)
		}
	})
}

func FuzzUploadForm(f *testing.F) {
	for _, parts := range [][]formField{
		append(twineFields(), formField{name: "content", value: "PK\x03\x04", file: "zope_interface-7.0.1-py3-none-any.whl"}),
		{{name: ":action", value: "file_upload"}, {name: "content", value: "x", file: "a-1.0.tar.gz"}, {name: "late", value: "v"}},
		{{name: ":action", value: "submit"}},
		{{name: "content", value: "x", file: "a-1.0.tar.gz"}},
	} {
		ct, body := buildForm(f, parts...)
		f.Add(ct, body)
	}
	f.Add("multipart/form-data; boundary=b", []byte("--b\r\nContent-Disposition: form-data; name=\":action\"\r\n\r\nfile_upload\r\n--b--\r\n"))
	f.Add("text/plain", []byte("x"))
	f.Fuzz(func(t *testing.T, ct string, body []byte) {
		form, err := ReadUploadForm(ct, bytes.NewReader(body))
		if err != nil {
			// A bytes.Reader has no error of its own: every error is a
			// refusal of the form.
			if !errors.Is(err, ErrBadForm) {
				t.Fatalf("ReadUploadForm: %v is not ErrBadForm", err)
			}
			return
		}
		if form.Value(":action") != "file_upload" || form.Filename == "" {
			t.Fatalf("accepted a form with :action %q, filename %q", form.Value(":action"), form.Filename)
		}
		count, total := 0, 0
		for name, values := range form.Fields {
			for _, v := range values {
				if len(v) > fieldBound(name) {
					t.Fatalf("field %q holds %d bytes", name, len(v))
				}
				count++
				total += len(name) + len(v)
			}
		}
		if count > MaxFormFields || total > MaxFormBytes {
			t.Fatalf("%d fields, %d bytes, past the bounds", count, total)
		}
		if _, err := io.Copy(io.Discard, form.Content); err != nil {
			return
		}
		if err := form.Finish(); err != nil && !errors.Is(err, ErrBadForm) {
			t.Fatalf("Finish: %v is not ErrBadForm", err)
		}
	})
}

func FuzzWheelMetadata(f *testing.F) {
	wheel, _ := zopeWheel(f, zopeMetadata)
	f.Add(wheel, "zope.interface-7.0.1.dist-info/METADATA", []byte(zopeMetadata))
	f.Add([]byte("PK\x05\x06"), "zope_interface-7.0.1.dist-info/METADATA", []byte("Name: zope-interface\nVersion: 7.0.1\n"))
	f.Add([]byte{}, "zope.interface-7.0.1.dist-info/METADATA", []byte("Name: zope.interface\r\nVersion: 7.0.1\r\nRequires-Python: >=3.8,\r\n <4\r\n\r\nbody"))
	f.Add([]byte{}, "x.dist-info/METADATA", []byte(" folded\nName: a\n"))
	d, err := ParseDistFilename("zope.interface-7.0.1-cp312-cp312-macosx_11_0_arm64.whl")
	if err != nil {
		f.Fatal(err)
	}
	check := func(t *testing.T, raw []byte) {
		m, err := ParseWheelMetadata(bytes.NewReader(raw), int64(len(raw)), d)
		if err != nil {
			if !errors.Is(err, ErrBadWheel) {
				t.Fatalf("ParseWheelMetadata: %v is not ErrBadWheel", err)
			}
			return
		}
		sum := sha256.Sum256(m.Metadata)
		if len(m.Metadata) > MaxMetadata || m.SHA256 != hex.EncodeToString(sum[:]) ||
			Normalize(m.Name) != d.Project || m.Version != d.Version || len(m.RequiresPython) > MaxRequiresPython {
			t.Fatalf("accepted %+v", m)
		}
	}
	f.Fuzz(func(t *testing.T, raw []byte, entry string, metadata []byte) {
		// Arbitrary bytes as a wheel: the zip reader's bounds.
		check(t, raw)
		// A well-formed zip with an arbitrary entry: the METADATA parser.
		var buf bytes.Buffer
		w := zip.NewWriter(&buf)
		if fw, err := w.Create(entry); err == nil {
			fw.Write(metadata)
		}
		if w.Close() == nil {
			check(t, buf.Bytes())
		}
	})
}
