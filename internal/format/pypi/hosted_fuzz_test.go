package pypi

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/authz"
	"github.com/zone33hq/kissmirror/internal/config"
)

// FuzzHostedPyPIUpload sends a hosted pypi repo any method, path,
// Content-Type and body, as hostile clients do: it never panics, never
// fails (500), answers only the statuses of an upload, of the pages and of a
// delete, and a 200 to an upload stored exactly the file the form carried,
// under the file name's project, which its page then lists and its file URL
// serves.
func FuzzHostedPyPIUpload(f *testing.F) {
	wheel, _ := zopeWheel(f, zopeMetadata)
	src := sdist(f, "demo-1.0", "Name: demo\n")
	seed := func(file string, content []byte, fields []formField, after ...formField) (string, []byte) {
		return buildForm(f, append(append(fields, formField{name: "content", value: string(content), file: file}), after...)...)
	}
	for _, s := range []struct {
		file    string
		content []byte
		fields  []formField
		after   []formField
	}{
		{zopeWheelName, wheel, uploadFields("zope.interface", "7.0.1", "bdist_wheel", wheel), nil},
		{"demo-1.0.tar.gz", src, uploadFields("demo", "1.0", "sdist", src, formField{name: "requires_python", value: ">=3.9"}), nil},
		{"demo-1.0.tar.gz", src, uploadFields("demo", "1.0", "sdist", src), []formField{{name: "late", value: "x"}}},
		{"demo-1.0.zip", src, uploadFields("Demo", "1.0.0", "sdist", src), nil},
		{"demo-1.0-py3-none-any.whl", src, uploadFields("demo", "1.0", "bdist_wheel", src), nil},
		{"../demo-1.0.tar.gz", src, uploadFields("demo", "1.0", "sdist", src), nil},
	} {
		ct, body := seed(s.file, s.content, s.fields, s.after...)
		f.Add(uint8(0), "", ct, body)
		f.Add(uint8(0), "legacy/", ct, body)
	}
	f.Add(uint8(0), "", "multipart/form-data; boundary=x", []byte("--x\r\nContent-Disposition: form-data; name=\":action\"\r\n\r\nfile_upload\r\n--x--\r\n"))
	f.Add(uint8(1), "simple/", "", []byte(nil))
	f.Add(uint8(1), "simple/zope-interface/", "", []byte(nil))
	f.Add(uint8(1), "simple/Zope.Interface", "", []byte(nil))
	f.Add(uint8(1), "files/_hosted/zope-interface/"+zopeWheelName+".metadata", "", []byte(nil))
	f.Add(uint8(2), "files/_hosted/demo/demo-1.0.tar.gz", "", []byte(nil))
	f.Add(uint8(3), "", "", []byte("x"))
	// Last, as it tombstones the sdist the seeds above uploaded: a DELETE of a
	// stored file is answered 204.
	f.Add(uint8(3), "files/_hosted/demo/demo-1.0.tar.gz", "", []byte(nil))

	g := newHostedPyPI(f, func(r *config.Repo) { r.MaxUpload = 256 << 10 })
	methods := []string{http.MethodPost, http.MethodGet, http.MethodHead, http.MethodDelete}
	caller := authz.Caller{Principal: auth.Principal{Name: "fuzz", Kind: auth.KindUser}}
	allowed := map[int]bool{200: true, 301: true, 304: true, 400: true, 404: true, 405: true, 406: true, 409: true, 413: true}
	f.Fuzz(func(t *testing.T, m uint8, path, ctype string, body []byte) {
		method := methods[int(m)%len(methods)]
		r := &http.Request{
			Method: method, URL: &url.URL{Path: "/" + path}, Header: http.Header{},
			Body: http.NoBody, ContentLength: int64(len(body)),
		}
		if len(body) > 0 {
			r.Body = io.NopCloser(bytes.NewReader(body))
		}
		if ctype != "" {
			r.Header.Set("Content-Type", ctype)
		}
		r = r.WithContext(authz.WithCaller(t.Context(), caller))
		w := httptest.NewRecorder()
		g.handler.ServeHTTP(w, r)
		// 204 is the answer to a DELETE of a stored file, and to nothing else.
		if !allowed[w.Code] && (method != http.MethodDelete || w.Code != http.StatusNoContent) {
			t.Fatalf("%s %q: status %d %q\n%s", method, path, w.Code, w.Body.String(), g.log.String())
		}
		if method != http.MethodPost || w.Code != http.StatusOK {
			return
		}
		// What was answered 200 is stored: the form's file, under its
		// project, listed on its page.
		form, err := ReadUploadForm(ctype, bytes.NewReader(body))
		if err != nil {
			t.Fatalf("a 200 to a form that does not read: %v", err)
		}
		content, _ := io.ReadAll(form.Content)
		d, err := ParseDistFilename(form.Filename)
		if err != nil {
			t.Fatalf("a 200 to the file name %q: %v", form.Filename, err)
		}
		get := func(p string) *httptest.ResponseRecorder {
			req := (&http.Request{Method: http.MethodGet, URL: &url.URL{Path: p}, Header: http.Header{}}).WithContext(t.Context())
			rec := httptest.NewRecorder()
			g.handler.ServeHTTP(rec, req)
			return rec
		}
		if rec := get("/files/_hosted/" + d.Project + "/" + d.Filename); rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), content) {
			t.Fatalf("GET after a 200: %d, %d bytes of %d", rec.Code, rec.Body.Len(), len(content))
		}
		if rec := get("/simple/" + d.Project + "/"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), d.Filename) {
			t.Fatalf("the page after a 200: %d %q", rec.Code, rec.Body.String())
		}
	})
}
