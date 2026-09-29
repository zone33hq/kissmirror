package oci

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

// Every code the distribution spec registers has its status, and so do the
// reference registry's three (Plan S ruling S17).
func TestErrorCodeStatus(t *testing.T) {
	for code, want := range map[ErrorCode]int{
		CodeBlobUnknown: 404, CodeBlobUploadInvalid: 400, CodeBlobUploadUnknown: 404,
		CodeDigestInvalid: 400, CodeManifestBlobUnknown: 400, CodeManifestInvalid: 400,
		CodeManifestUnknown: 404, CodeNameInvalid: 400, CodeNameUnknown: 404,
		CodeSizeInvalid: 400, CodeUnauthorized: 401, CodeDenied: 403, CodeUnsupported: 405,
		CodeTooManyRequests: 429, CodeUnavailable: 503, CodeUnknown: 500, CodeRangeInvalid: 416,
		"NOT_A_CODE": 500,
	} {
		if got := code.Status(); got != want {
			t.Errorf("%s.Status() = %d, want %d", code, got, want)
		}
	}
	if n := len(codeStatus); n != 17 {
		t.Errorf("%d codes, want the spec's 14 and distribution's 3", n)
	}
}

func TestWriteError(t *testing.T) {
	for _, c := range []struct {
		name   string
		err    *Error
		status int
		body   string
	}{
		{"the code's status", &Error{Code: CodeManifestUnknown, Message: "manifest unknown"},
			404, `{"errors":[{"code":"MANIFEST_UNKNOWN","message":"manifest unknown"}]}` + "\n"},
		{"an explicit status", &Error{Status: 409, Code: CodeDenied, Message: "tag v1 is immutable (immutable_tags)"},
			409, `{"errors":[{"code":"DENIED","message":"tag v1 is immutable (immutable_tags)"}]}` + "\n"},
		{"a detail", &Error{Code: CodeManifestBlobUnknown, Message: "blob unknown to registry", Detail: map[string]string{"digest": "sha256:ab"}},
			400, `{"errors":[{"code":"MANIFEST_BLOB_UNKNOWN","message":"blob unknown to registry","detail":{"digest":"sha256:ab"}}]}` + "\n"},
		{"a detail that cannot be marshalled is left out", &Error{Code: CodeUnknown, Message: "x", Detail: func() {}},
			500, `{"errors":[{"code":"UNKNOWN","message":"x"}]}` + "\n"},
	} {
		rec := httptest.NewRecorder()
		rec.Header().Set("Retry-After", "5") // a header the caller set first stays
		WriteError(rec, c.err)
		if rec.Code != c.status || rec.Body.String() != c.body {
			t.Errorf("%s: %d %q, want %d %q", c.name, rec.Code, rec.Body.String(), c.status, c.body)
		}
		h := rec.Header()
		if h.Get("Content-Type") != "application/json" || h.Get(apiVersionHeader) != apiVersion ||
			h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Retry-After") != "5" {
			t.Errorf("%s: headers %v", c.name, h)
		}
		if !json.Valid(rec.Body.Bytes()) {
			t.Errorf("%s: the body is not JSON", c.name)
		}
	}
}

// A HEAD gets the status and the headers; net/http drops the body.
func TestWriteErrorHead(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		WriteError(w, &Error{Code: CodeBlobUnknown, Message: "blob unknown to registry"})
	}))
	defer srv.Close()
	resp, err := http.Head(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 404 || resp.Header.Get(apiVersionHeader) != apiVersion {
		t.Errorf("HEAD: %d %v", resp.StatusCode, resp.Header)
	}
}

func TestErrorIsAnError(t *testing.T) {
	var err error = &Error{Code: CodeNameInvalid, Message: "invalid image name"}
	var e *Error
	if !errors.As(err, &e) || e.StatusCode() != 400 || err.Error() != "oci: NAME_INVALID: invalid image name" {
		t.Errorf("%v", err)
	}
}
