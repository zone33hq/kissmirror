package oci

import (
	"errors"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/store"
)

// wantCode checks that err is an *Error with code and status.
func wantCode(t *testing.T, what string, err error, code ErrorCode, status int) {
	t.Helper()
	var e *Error
	if !errors.As(err, &e) {
		t.Errorf("%s: %v, want an *Error %s", what, err, code)
		return
	}
	if e.Code != code || e.StatusCode() != status {
		t.Errorf("%s: %s %d (%s), want %s %d", what, e.Code, e.StatusCode(), e.Message, code, status)
	}
}

// Only the canonical spelling of a sha256 digest is accepted (rulings S1
// and S24); a respelling is refused, never canonicalised.
func TestParseDigestPush(t *testing.T) {
	hex := strings.Repeat("0f", 32)
	if got, err := ParseDigest("sha256:" + hex); err != nil || got != hex {
		t.Fatalf("ParseDigest = %q, %v", got, err)
	}
	for _, c := range []struct{ in, msg string }{
		{"sha512:" + hex + hex, "only sha256 digests are supported"},
		{"blake3:" + hex, "only sha256 digests are supported"},
		{"SHA256:" + hex, "only sha256 digests are supported"},
		{"sha256:" + strings.ToUpper(hex), "invalid digest"},
		{"sha256:" + hex[:63], "invalid digest"},
		{"sha256:" + hex + "0", "invalid digest"},
		{"sha256:" + hex + "\n", "invalid digest"},
		{" sha256:" + hex, "only sha256 digests are supported"},
		{"sha256:", "invalid digest"},
		{hex, "invalid digest"},
		{"", "invalid digest"},
		{"sha256:" + hex[:62] + "g0", "invalid digest"},
	} {
		_, err := ParseDigest(c.in)
		wantCode(t, c.in, err, CodeDigestInvalid, 400)
		var e *Error
		if errors.As(err, &e) && e.Message != c.msg {
			t.Errorf("%q: %q, want %q", c.in, e.Message, c.msg)
		}
	}
}

func TestCheckPushName(t *testing.T) {
	for _, ok := range []string{
		"app", "org/app", "a/b/c/d", "a.b", "a_b", "a__b", "a---b", "library/nginx", "nginx",
		"a/json", "a/b.jsonx", "a/b.json1", "x.json.y", strings.Repeat("a", store.MaxSegment),
		"x/" + strings.Repeat("a", store.MaxSegment),
	} {
		if err := CheckPushName(ok); err != nil {
			t.Errorf("CheckPushName(%q) = %v", ok, err)
		}
	}
	for _, bad := range []string{
		"", "App", "a//b", "a/", "/a", "a/./b", "a/../b", "..", "_gc", "a/_gc", "-a", "a-", "a..b",
		"a___b", "a/b.json", "b.json", "a.json/b", "x/y.z.json", strings.Repeat("a", maxName+1),
		"a b", "a\x00", "é",
		// A segment is a store key's segment (Plan S ruling S83, review 1
		// I3): 251 to 255 bytes passed, and the store refused them later.
		strings.Repeat("a", store.MaxSegment+1), "x/" + strings.Repeat("a", store.MaxSegment+1), strings.Repeat("a", maxName),
	} {
		wantCode(t, bad, CheckPushName(bad), CodeNameInvalid, 400)
	}
}

// Every name CheckPushName accepts makes valid store keys and a pointer
// record key that no other image's can nest in (survey §1.7).
func TestCheckPushNameKeys(t *testing.T) {
	hex := strings.Repeat("0f", 32)
	for _, name := range []string{"a", "a/b", "a/b.jsonx", "a.b/c", strings.Repeat("a", store.MaxSegment),
		strings.Repeat("a", 125) + "/" + strings.Repeat("b", 125)} {
		if err := CheckPushName(name); err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{manifestKey(name, hex), store.PointerKey("r", store.RecordTags, name, "v1")} {
			if err := store.ValidateKey(key); err != nil {
				t.Errorf("%q: key %q: %v", name, key, err)
			}
		}
	}
	// The collision the rule removes: the tag b of the image a is the file
	// a/b.json, which the image a/b.json would need as a directory.
	tagFile := store.PointerKey("r", store.RecordTags, "a", "b")
	other := store.PointerKey("r", store.RecordTags, "a/b.json", "v1")
	if !strings.HasPrefix(other, tagFile+"/") {
		t.Fatalf("%q does not nest in %q: the test no longer shows the collision", other, tagFile)
	}
	if CheckPushName("a/b.json") == nil {
		t.Error("the image a/b.json is accepted")
	}
}

func TestParseContentRange(t *testing.T) {
	for in, want := range map[string]ContentRange{
		"0-0":                   {0, 0},
		"0-99":                  {0, 99},
		"100-199":               {100, 199},
		"007-9":                 {7, 9},
		"0-9223372036854775806": {0, 1<<63 - 2},
	} {
		got, err := ParseContentRange(in)
		if err != nil || got != want {
			t.Errorf("ParseContentRange(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	if n := (ContentRange{0, 99}).Len(); n != 100 {
		t.Errorf("Len = %d", n)
	}
	if n := (ContentRange{0, 1<<63 - 2}).Len(); n != 1<<63-1 {
		t.Errorf("Len of the largest range = %d", n)
	}
	for _, bad := range []string{
		"", "-", "0-", "-9", "bytes 0-99", "bytes=0-99", "0-99/100", " 0-99", "0 - 99", "0-99 ",
		"+0-99", "0-+99", "-1-5", "5-4", "0-9223372036854775807", "0-9223372036854775808",
		"99999999999999999999-99999999999999999999", "0x0-0x9", "0-9-10", "١-٢",
		strings.Repeat("0", 60) + "-1000",
	} {
		_, err := ParseContentRange(bad)
		wantCode(t, bad, err, CodeBlobUploadInvalid, 416)
	}
}

func TestUploadRange(t *testing.T) {
	for size, want := range map[int64]string{0: "0-0", 1: "0-0", 2: "0-1", 100: "0-99", 1 << 40: "0-1099511627775"} {
		if got := UploadRange(size); got != want {
			t.Errorf("UploadRange(%d) = %q, want %q", size, got, want)
		}
	}
}
