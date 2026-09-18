package glob

import (
	"regexp"
	"strings"
	"testing"
)

func TestMatch(t *testing.T) {
	cases := []struct {
		pattern, s string
		want       bool
	}{
		{"corp-utils", "corp-utils", true},
		{"corp-utils", "corp-utils2", false},
		{"acme-*", "acme-lib", true},
		{"acme-*", "acme-", true},
		{"acme-*", "acme", false},
		{"*", "", true},
		{"*", "anything/at/all", true},
		{"", "", true},
		{"", "x", false},
		{"*.whl", "pkg-1.0-py3-none-any.whl", true},
		{"*.whl", "pkg-1.0.tar.gz", false},
		{"dist/*/node-*.tar.gz", "dist/v20.1.0/node-v20.1.0.tar.gz", true},
		{"dist/*", "dist/a/b/c", true},
		{"a*a", "a", false},
		{"a*a", "aa", true},
		{"a*b*c", "abcbc", true},
		{"a*b*c", "acb", false},
		{"a?c", "abc", false},
		{"a?c", "a?c", true},
		{"[ab]", "a", false},
	}
	for _, c := range cases {
		if got := Match(c.pattern, c.s); got != c.want {
			t.Errorf("Match(%q, %q) = %v, want %v", c.pattern, c.s, got, c.want)
		}
	}
}

func TestMatchAny(t *testing.T) {
	if !MatchAny([]string{"x", "acme-*"}, "acme-lib") {
		t.Error("want a match")
	}
	if MatchAny([]string{"x", "y"}, "acme-lib") || MatchAny(nil, "acme-lib") {
		t.Error("want no match")
	}
}

// FuzzMatch checks Match against the equivalent regular expression.
func FuzzMatch(f *testing.F) {
	f.Add("acme-*", "acme-lib")
	f.Add("a*b*c", "abcbc")
	f.Add("*", "")
	f.Fuzz(func(t *testing.T, pattern, s string) {
		parts := strings.Split(pattern, "*")
		for i, p := range parts {
			parts[i] = regexp.QuoteMeta(p)
		}
		re, err := regexp.Compile(`(?s)\A` + strings.Join(parts, `.*`) + `\z`)
		if err != nil {
			t.Skip()
		}
		if got, want := Match(pattern, s), re.MatchString(s); got != want {
			t.Fatalf("Match(%q, %q) = %v, regexp says %v", pattern, s, got, want)
		}
	})
}
