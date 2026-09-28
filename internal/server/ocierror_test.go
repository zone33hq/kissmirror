package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// ociError is written by the oci format's writer (Plan S ruling S17); what
// a client gets is byte for byte what the server's own writer sent before,
// headers and body, message escapes included (json.Marshal's HTML escapes
// of <, > and &).
func TestOCIErrorOutputUnchanged(t *testing.T) {
	for _, c := range []struct {
		status    int
		code, msg string
		want      string
	}{
		{http.StatusUnauthorized, "UNAUTHORIZED", "authentication required",
			`{"errors":[{"code":"UNAUTHORIZED","message":"authentication required"}]}` + "\n"},
		{http.StatusForbidden, "DENIED", `alice may not read repo <tools> & "x"; the token reaches only a, b`,
			`{"errors":[{"code":"DENIED","message":"alice may not read repo \u003ctools\u003e \u0026 \"x\"; the token reaches only a, b"}]}` + "\n"},
		{http.StatusForbidden, "DENIED", "",
			`{"errors":[{"code":"DENIED","message":""}]}` + "\n"},
	} {
		rec := httptest.NewRecorder()
		ociError(rec, c.status, c.code, c.msg)
		if rec.Code != c.status {
			t.Errorf("%s: status %d, want %d", c.code, rec.Code, c.status)
		}
		if got := rec.Body.String(); got != c.want {
			t.Errorf("%s: body\n%q, want\n%q", c.code, got, c.want)
		}
		want := http.Header{
			"Content-Type":                    {"application/json"},
			"Docker-Distribution-Api-Version": {"registry/2.0"},
			"X-Content-Type-Options":          {"nosniff"},
		}
		if len(rec.Header()) != len(want) {
			t.Errorf("%s: headers %v, want %v", c.code, rec.Header(), want)
		}
		for k, v := range want {
			if got := rec.Header().Values(k); len(got) != 1 || got[0] != v[0] {
				t.Errorf("%s: %s = %q, want %q", c.code, k, got, v)
			}
		}
	}
}
