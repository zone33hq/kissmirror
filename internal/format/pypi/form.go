package pypi

import (
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"strings"
)

// The bounds of the legacy upload form (Plan Q ruling Q7). Everything
// before the content part is held in memory, so each of these is a bound on
// what one upload can make the server hold: a field's value, the number of
// fields, and all their names and values together.
const (
	// MaxFormField is the largest field value, in bytes, but for the
	// fields of MaxLongFormField.
	MaxFormField = 64 << 10
	// MaxLongFormField is the largest value of the description and license
	// fields (Plan Q ruling Q17): a project's README and its licence text
	// travel in them, and real ones exceed 64 KiB (zope.interface's README
	// is 45 KB, scipy's licence 58 KB).
	MaxLongFormField = 1 << 20
	// MaxFormFields is the most fields before the content part.
	MaxFormFields = 256
	// MaxFormBytes is the most bytes of field names and values together.
	MaxFormBytes = 2 << 20
)

// longFormFields are the fields that may hold up to MaxLongFormField bytes.
var longFormFields = map[string]bool{"description": true, "license": true}

// fieldBound is the largest value the field of that name may hold.
func fieldBound(name string) int {
	if longFormFields[name] {
		return MaxLongFormField
	}
	return MaxFormField
}

// maxFormHead bounds every byte read from the body before the content part
// begins: the fields and also their part headers, the boundaries and a
// preamble, which the three bounds above do not count. mime/multipart would
// otherwise read a part header of up to 10 MiB, or a preamble of any length.
const maxFormHead = 3 << 20

// maxFormTail bounds the bytes Finish reads after the content part: the
// closing boundary, or the header of a part that should not be there.
const maxFormTail = 64 << 10

// maxContentType bounds the Content-Type header ReadUploadForm parses.
const maxContentType = 1024

// formError is a refusal of the upload form: the upload is answered 400
// with its text (Plan Q ruling Q7). Every one of them is also ErrBadForm.
type formError struct{ msg string }

func (e *formError) Error() string { return "pypi: " + e.msg }

func (e *formError) Is(target error) bool { return target == ErrBadForm }

// The refusals of the upload form. Each is also ErrBadForm, and some come
// wrapped with a detail (which field, which bound).
var (
	// ErrBadForm is what every refusal of the form is, whatever its cause.
	// An error that is not ErrBadForm is the body's own (a client that went
	// away, an idle timeout), and ReadUploadForm and Finish wrap it.
	ErrBadForm = errors.New("pypi: the upload form is refused")

	ErrNotMultipart      error = &formError{"the upload is not a multipart/form-data request with a valid boundary"}
	ErrMalformedForm     error = &formError{"the multipart form is malformed"}
	ErrFormTooLarge      error = &formError{"the form's fields are too large"}
	ErrNoAction          error = &formError{"the form has no :action field"}
	ErrNotFileUpload     error = &formError{"the form's :action is not file_upload"}
	ErrNoContent         error = &formError{"the form has no content part"}
	ErrFieldAfterContent error = &formError{"the content part must be the last one"}
)

// UploadForm is a legacy upload request (hosted spec §8.2, Plan Q ruling
// Q7): the fields read before the content part, and the content part itself,
// which is streamed and never held.
type UploadForm struct {
	// Fields are the form's fields by name, in the order sent; a repeated
	// field (classifiers) keeps every value.
	Fields map[string][]string
	// Filename is the content part's filename parameter as the client sent
	// it: not passed through filepath.Base as multipart.Part.FileName would,
	// so that "../x.whl" reaches the file name check and is refused there.
	Filename string
	// Content reads the content part's bytes: the file. The caller reads it
	// to its end, then calls Finish.
	Content io.Reader

	mr      *multipart.Reader
	body    *formBody
	content *eofReader
}

// Value is the first value of a field, or "" when the form has none.
func (f *UploadForm) Value(name string) string {
	if v := f.Fields[name]; len(v) > 0 {
		return v[0]
	}
	return ""
}

// ReadUploadForm reads a legacy upload request up to its content part
// (Plan Q ruling Q7). contentType is the request's Content-Type, body its
// body. It returns once the part named "content" begins, with the fields
// before it, which must include ":action" = "file_upload".
//
// Its refusals are ErrBadForm: ErrNotMultipart (not multipart/form-data, no
// boundary, a boundary RFC 2046 does not allow), ErrMalformedForm,
// ErrFormTooLarge (MaxFormField, MaxLongFormField for the description and
// the license, MaxFormFields, MaxFormBytes, or 3 MiB of headers, boundaries
// and preamble), ErrNoAction, ErrNotFileUpload, ErrNoContent. An error from the body itself is returned wrapped, and is
// not ErrBadForm.
func ReadUploadForm(contentType string, body io.Reader) (*UploadForm, error) {
	if len(contentType) > maxContentType {
		return nil, fmt.Errorf("%w: the Content-Type is longer than %d bytes", ErrNotMultipart, maxContentType)
	}
	mt, params, err := mime.ParseMediaType(contentType)
	if err != nil || mt != "multipart/form-data" || !validBoundary(params["boundary"]) {
		return nil, ErrNotMultipart
	}
	b := &formBody{r: body, limit: maxFormHead}
	f := &UploadForm{Fields: map[string][]string{}, mr: multipart.NewReader(b, params["boundary"]), body: b}
	count, total := 0, 0
	for {
		p, err := f.mr.NextPart()
		if err == io.EOF {
			if err := f.checkAction(); err != nil {
				return nil, err
			}
			return nil, ErrNoContent
		}
		if err != nil {
			return nil, b.refusal(err)
		}
		name, filename, err := disposition(p)
		if err != nil {
			return nil, err
		}
		if name == "content" {
			if err := f.checkAction(); err != nil {
				return nil, err
			}
			if filename == "" {
				return nil, fmt.Errorf("%w: the content part has no filename", ErrMalformedForm)
			}
			b.limit = -1 // the file streams; the caller bounds it
			f.Filename, f.content = filename, &eofReader{r: p}
			f.Content = f.content
			return f, nil
		}
		if count++; count > MaxFormFields {
			return nil, fmt.Errorf("%w: more than %d fields", ErrFormTooLarge, MaxFormFields)
		}
		bound := fieldBound(name)
		value, err := io.ReadAll(io.LimitReader(p, int64(bound)+1))
		if err != nil {
			return nil, b.refusal(err)
		}
		if len(value) > bound {
			return nil, fmt.Errorf("%w: the field %.64q is larger than %d bytes", ErrFormTooLarge, name, bound)
		}
		if total += len(name) + len(value); total > MaxFormBytes {
			return nil, fmt.Errorf("%w: the fields are larger than %d bytes together", ErrFormTooLarge, MaxFormBytes)
		}
		f.Fields[name] = append(f.Fields[name], string(value))
	}
}

// Finish reads what follows the content part, once the caller has read it
// to its end, and refuses a part after it with ErrFieldAfterContent: a
// field sent after the file would have to be checked after the file was
// published (Plan Q ruling Q7). A form that does not close is
// ErrMalformedForm.
func (f *UploadForm) Finish() error {
	if !f.content.eof {
		return errors.New("pypi: Finish called before the content part was read to its end")
	}
	f.body.n, f.body.limit = 0, maxFormTail
	_, err := f.mr.NextPart()
	switch {
	case err == io.EOF:
		return nil
	case err == nil:
		return ErrFieldAfterContent
	}
	return f.body.refusal(err)
}

// checkAction refuses a form whose :action is missing or other than
// file_upload.
func (f *UploadForm) checkAction() error {
	switch v := f.Fields[":action"]; {
	case len(v) == 0:
		return ErrNoAction
	case len(v) > 1 || v[0] != "file_upload":
		return ErrNotFileUpload
	}
	return nil
}

// disposition reads a part's Content-Disposition: form-data, with a name,
// and the raw filename when it has one.
func disposition(p *multipart.Part) (name, filename string, err error) {
	d, params, err := mime.ParseMediaType(p.Header.Get("Content-Disposition"))
	if err != nil || d != "form-data" || params["name"] == "" {
		return "", "", fmt.Errorf("%w: a part is not a named form-data field", ErrMalformedForm)
	}
	return params["name"], params["filename"], nil
}

// validBoundary reports whether s is a boundary RFC 2046 §5.1.1 allows: 1 to
// 70 of its characters, not ending in a space.
func validBoundary(s string) bool {
	if s == "" || len(s) > 70 || s[len(s)-1] == ' ' {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !isAlnum(c) && !strings.ContainsRune("'()+_,-./:=? ", rune(c)) {
			return false
		}
	}
	return true
}

// errFormHead is what formBody returns past its limit.
var errFormHead = errors.New("pypi: the form's head is too large")

// formBody is the request body under the form: it counts the bytes read,
// refuses to read past a limit (the head of the form, or its tail), and
// keeps the body's own error so that it can be told from a malformed form.
type formBody struct {
	r     io.Reader
	n     int64
	limit int64 // -1: none
	over  bool  // the limit was hit
	err   error // the body's own error, io.EOF excepted
}

func (b *formBody) Read(p []byte) (int, error) {
	if b.limit >= 0 {
		left := b.limit - b.n
		if left <= 0 {
			b.over = true
			return 0, errFormHead
		}
		if int64(len(p)) > left {
			p = p[:left]
		}
	}
	n, err := b.r.Read(p)
	b.n += int64(n)
	if err != nil && err != io.EOF && b.err == nil {
		b.err = err
	}
	return n, err
}

// refusal is the error to return for an error of the multipart reader: the
// body's own error, the limit, or a malformed form.
func (b *formBody) refusal(err error) error {
	switch {
	case b.over:
		return fmt.Errorf("%w: its part headers, boundaries and fields are larger than %d bytes", ErrFormTooLarge, b.limit)
	case b.err != nil:
		return fmt.Errorf("pypi: reading the upload: %w", b.err)
	}
	return fmt.Errorf("%w: %v", ErrMalformedForm, err)
}

// eofReader remembers that its reader has reached its end.
type eofReader struct {
	r   io.Reader
	eof bool
}

func (e *eofReader) Read(p []byte) (int, error) {
	n, err := e.r.Read(p)
	if err == io.EOF {
		e.eof = true
	}
	return n, err
}
