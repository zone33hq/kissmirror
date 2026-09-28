package npm

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/store"
)

func TestCheckTagName(t *testing.T) {
	for _, ok := range []string{"latest", "next", "beta", "v1-lts", "1-lts", "stable", "canary", "x-1", "a*", "it's", "(x)", "_x", ".x", strings.Repeat("a", 214)} {
		if err := CheckTagName(ok); err != nil {
			t.Errorf("CheckTagName(%q): %v", ok, err)
		}
		// Every tag accepted names a pointer the store can write.
		p := &store.Pointer{Repo: "r", Kind: store.RecordDistTags, Scope: "@corp/lib", Name: ok}
		if err := store.ValidateKey(p.RecordKey()); err != nil {
			t.Errorf("tag %q: its pointer key %q: %v", ok, p.RecordKey(), err)
		}
	}
	for in, want := range map[string]string{
		"":                       "is empty",
		strings.Repeat("a", 215): "longer than 214 bytes",
		"a/b":                    "URL-friendly",
		"a b":                    "URL-friendly",
		"é":                      "URL-friendly",
		"1.0.0":                  "Tag name must not be a valid SemVer range: 1.0.0",
		"x":                      "SemVer range",
		"v2":                     "SemVer range",
		"1.x":                    "SemVer range",
		"~1.2":                   "SemVer range",
		"*":                      "SemVer range",
		"*1.2.3":                 "SemVer range",
		"LATEST":                 `the dist-tag "LATEST" differs only by case from latest`,
		"Latest":                 "differs only by case from latest",
		"lAtEsT":                 "differs only by case from latest",
	} {
		err := CheckTagName(in)
		var r *Refusal
		if !errors.As(err, &r) || r.Status != http.StatusBadRequest || !strings.Contains(r.Msg, want) {
			t.Errorf("CheckTagName(%q) = %v, want a 400 saying %q", in, err, want)
		}
	}
	// A case of latest is audited as the core audits it (Plan R ruling
	// R43): "tag case", not its words.
	var r *Refusal
	if !errors.As(CheckTagName("LATEST"), &r) || r.reason() != "tag case" {
		t.Errorf("the refusal of LATEST is audited as %q", r.reason())
	}
	if !errors.As(CheckTagName("1.x"), &r) || r.reason() != r.Msg {
		t.Errorf("the refusal of 1.x is audited as %q", r.reason())
	}
}

func TestReadDistTagBody(t *testing.T) {
	for body, want := range map[string]string{`"1.0.0"`: "1.0.0", " \"1.0.0-rc.1\"\n": "1.0.0-rc.1"} {
		if got, err := ReadDistTagBody(strings.NewReader(body)); err != nil || got != want {
			t.Errorf("%q: %q, %v", body, got, err)
		}
	}
	for body, want := range map[string]string{
		`1.0.0`:     "not a JSON string",
		`"1.0.0`:    "not a JSON string",
		`["1.0.0"]`: "not a JSON string",
		`"latest"`:  "does not name a version",
		`" 1.0.0"`:  "does not name a version",
		`""`:        "does not name a version",
		`"v1.0.0"`:  "does not name a version",
	} {
		_, err := ReadDistTagBody(strings.NewReader(body))
		var r *Refusal
		if !errors.As(err, &r) || r.Status != http.StatusBadRequest || !strings.Contains(r.Msg, want) {
			t.Errorf("%q: %v, want a 400 saying %q", body, err, want)
		}
	}
	_, err := ReadDistTagBody(strings.NewReader(`"` + strings.Repeat("1", MaxDistTagBody) + `"`))
	var r *Refusal
	if !errors.As(err, &r) || r.Status != http.StatusRequestEntityTooLarge {
		t.Errorf("a body of %d bytes: %v", MaxDistTagBody+2, err)
	}
	gone := errors.New("reset")
	if _, err := ReadDistTagBody(&failingReader{r: strings.NewReader(`"1.`), err: gone}); !errors.Is(err, gone) || errors.Is(err, ErrRefused) {
		t.Errorf("a failed body: %v", err)
	}
}
