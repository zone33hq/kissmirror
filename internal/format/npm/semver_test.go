package npm

import (
	"errors"
	"net/http"
	"strings"
	"testing"
)

func TestCheckPublishVersion(t *testing.T) {
	for _, ok := range []string{"1.0.0", "0.0.0", "1.0.0-RC.1", "1.0.0-rc.1", "1.0.0-0a", "1.2.3--", "9007199254740991.0.0",
		"1.0.0-9007199254740992", "1.0.0-x.7.z.92"} {
		if err := CheckPublishVersion(ok); err != nil {
			t.Errorf("CheckPublishVersion(%q): %v", ok, err)
		}
	}
	for in, want := range map[string]string{
		"1.0.0+b1":               "versions with build metadata are not accepted (npm strips it)",
		"1.0.0-a+b":              "versions with build metadata are not accepted",
		"v1.0.0":                 "not a canonical semver version (it would be 1.0.0)",
		"=1.0.0":                 "not a canonical semver version (it would be 1.0.0)",
		" 1.0.0":                 "not a canonical semver version",
		"01.0.0":                 "not a canonical semver version (it would be 1.0.0)",
		"1.0.0-01":               "not a canonical semver version (it would be 1.0.0-1)",
		"1.0":                    "not a valid semver version",
		"":                       "not a valid semver version",
		"9007199254740992.0.0":   "larger than 9007199254740991",
		strings.Repeat("1", 257): "longer than 256 bytes",
	} {
		err := CheckPublishVersion(in)
		var r *Refusal
		if !errors.As(err, &r) || r.Status != http.StatusBadRequest || !errors.Is(err, ErrRefused) || !strings.Contains(r.Msg, want) {
			t.Errorf("CheckPublishVersion(%q) = %v, want a 400 saying %q", in, err, want)
		}
	}
}
