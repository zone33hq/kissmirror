package oci

import (
	"encoding/json"
	"net/http"
)

// ErrorCode is a code of the registry's error document (OCI distribution
// spec, "Error Codes"): what a client prints before the message, such as
// "denied: tag v1 is immutable".
type ErrorCode string

// The thirteen codes the distribution spec registers, and the three the
// reference registry (distribution) adds and clients know: UNAVAILABLE,
// UNKNOWN and RANGE_INVALID. A client that meets a code it does not know
// prints "unknown:" and the message, so nothing else is ever sent (hosted
// spec §8.4, Plan S ruling S17).
const (
	CodeBlobUnknown         ErrorCode = "BLOB_UNKNOWN"
	CodeBlobUploadInvalid   ErrorCode = "BLOB_UPLOAD_INVALID"
	CodeBlobUploadUnknown   ErrorCode = "BLOB_UPLOAD_UNKNOWN"
	CodeDigestInvalid       ErrorCode = "DIGEST_INVALID"
	CodeManifestBlobUnknown ErrorCode = "MANIFEST_BLOB_UNKNOWN"
	CodeManifestInvalid     ErrorCode = "MANIFEST_INVALID"
	CodeManifestUnknown     ErrorCode = "MANIFEST_UNKNOWN"
	CodeNameInvalid         ErrorCode = "NAME_INVALID"
	CodeNameUnknown         ErrorCode = "NAME_UNKNOWN"
	CodeSizeInvalid         ErrorCode = "SIZE_INVALID"
	CodeUnauthorized        ErrorCode = "UNAUTHORIZED"
	CodeDenied              ErrorCode = "DENIED"
	CodeUnsupported         ErrorCode = "UNSUPPORTED"
	CodeTooManyRequests     ErrorCode = "TOOMANYREQUESTS"
	// The reference registry's own, outside the spec's table.
	CodeUnavailable  ErrorCode = "UNAVAILABLE"
	CodeUnknown      ErrorCode = "UNKNOWN"
	CodeRangeInvalid ErrorCode = "RANGE_INVALID"
)

// codeStatus is the status each code is answered with when its Error names
// none: the reference registry's (distribution, registry/api/v2/errors.go
// and registry/api/errcode/register.go), which is what clients have met,
// but for BLOB_UPLOAD_INVALID, which distribution answers 404 and which is
// a 400 here: the upload exists, the request about it is what is wrong.
var codeStatus = map[ErrorCode]int{
	CodeBlobUnknown:         http.StatusNotFound,
	CodeBlobUploadInvalid:   http.StatusBadRequest,
	CodeBlobUploadUnknown:   http.StatusNotFound,
	CodeDigestInvalid:       http.StatusBadRequest,
	CodeManifestBlobUnknown: http.StatusBadRequest,
	CodeManifestInvalid:     http.StatusBadRequest,
	CodeManifestUnknown:     http.StatusNotFound,
	CodeNameInvalid:         http.StatusBadRequest,
	CodeNameUnknown:         http.StatusNotFound,
	CodeSizeInvalid:         http.StatusBadRequest,
	CodeUnauthorized:        http.StatusUnauthorized,
	CodeDenied:              http.StatusForbidden,
	CodeUnsupported:         http.StatusMethodNotAllowed,
	CodeTooManyRequests:     http.StatusTooManyRequests,
	CodeUnavailable:         http.StatusServiceUnavailable,
	CodeUnknown:             http.StatusInternalServerError,
	CodeRangeInvalid:        http.StatusRequestedRangeNotSatisfiable,
}

// Status is the status code is answered with by default; 500 for a code
// that is not one of the constants above.
func (c ErrorCode) Status() int {
	if s, ok := codeStatus[c]; ok {
		return s
	}
	return http.StatusInternalServerError
}

// Error is one refusal of a registry request, as the error document says
// it: the code, a message a person reads, and an optional detail (a JSON
// value, such as {"digest": "sha256:..."}). It is also the error the
// parsers of pushed data return (ParseManifest, ParseDigest, CheckPushName,
// ParseContentRange), so that the handler answers what they found as it is.
type Error struct {
	// Status is the HTTP status; 0 is the code's own (ErrorCode.Status).
	Status  int
	Code    ErrorCode
	Message string
	// Detail is marshalled as the entry's "detail"; nil leaves it out.
	Detail any
}

func (e *Error) Error() string { return "oci: " + string(e.Code) + ": " + e.Message }

// StatusCode is the status the error is answered with.
func (e *Error) StatusCode() int {
	if e.Status != 0 {
		return e.Status
	}
	return e.Code.Status()
}

// errorEntry is one entry of the document's "errors" array. The order of
// its fields is the order they are written in.
type errorEntry struct {
	Code    ErrorCode `json:"code"`
	Message string    `json:"message"`
	Detail  any       `json:"detail,omitempty"`
}

// errorBody is the error document of e: {"errors":[{"code","message"[,
// "detail"]}]} and a newline.
func errorBody(e *Error) []byte {
	b, err := json.Marshal(struct {
		Errors []errorEntry `json:"errors"`
	}{[]errorEntry{{e.Code, e.Message, e.Detail}}})
	if err != nil {
		// Only a Detail that cannot be marshalled gets here; the refusal
		// is still worth its code and message.
		b, _ = json.Marshal(struct {
			Errors []errorEntry `json:"errors"`
		}{[]errorEntry{{Code: e.Code, Message: e.Message}}})
	}
	return append(b, '\n')
}

// WriteError answers e as the registry's error document (OCI distribution
// spec, "Error Codes"), with the headers every registry answer carries. It
// is the one writer of the document: the server's refusals before any
// format is chosen (a 401 challenge, a 403) go through it as well as the
// hosted handler's. The caller sets any other header first (a
// WWW-Authenticate, a Retry-After, a Range).
func WriteError(w http.ResponseWriter, e *Error) {
	b := errorBody(e)
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set(apiVersionHeader, apiVersion)
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(e.StatusCode())
	_, _ = w.Write(b)
}
