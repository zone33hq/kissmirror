package pypi

import (
	"errors"
	"strings"
	"testing"
)

// TestNormalizeVersion checks NormalizeVersion against what packaging 26.3's
// str(Version(v)) prints for the same strings ("" when packaging raises
// InvalidVersion): the PEP 440 spellings, separators, implicit numbers,
// epochs, local versions and the real versions of numpy, cryptography and
// zope.interface (hosted spec §8.2, Plan Q ruling Q6).
func TestNormalizeVersion(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"1.0", "1.0"},
		{"1.0.0", "1.0.0"},
		{"v1.0RC1", "1.0rc1"},
		{"V1.0", "1.0"},
		{"1!2.0", "1!2.0"},
		{"0!1.0", "1.0"},
		{"01!02.003", "1!2.3"},
		{"1.0+abc", "1.0+abc"},
		{"1.0+ABC.007", "1.0+abc.7"},
		{"1.0+abc-def_1", "1.0+abc.def.1"},
		{"1.0.post1.dev2", "1.0.post1.dev2"},
		{"1.0-1", "1.0.post1"},
		{"1.0_1", ""},
		{"1.0-post1", "1.0.post1"},
		{"1.0.post", "1.0.post0"},
		{"1.0r", "1.0.post0"},
		{"1.0rev3", "1.0.post3"},
		{"1.0a", "1.0a0"},
		{"1.0alpha1", "1.0a1"},
		{"1.0.beta.2", "1.0b2"},
		{"1.0c1", "1.0rc1"},
		{"1.0pre1", "1.0rc1"},
		{"1.0preview1", "1.0rc1"},
		{"1.0-rc-1", "1.0rc1"},
		{"1.0.dev", "1.0.dev0"},
		{"1.0-dev1", "1.0.dev1"},
		{"1.0_dev_1", "1.0.dev1"},
		{"1.0a1.post2.dev3+local.1", "1.0a1.post2.dev3+local.1"},
		{"  1.0  ", "1.0"},
		{"1.0a-", "1.0a0"},
		{"1.0a-dev", "1.0a0.dev0"},
		{"2.1.3", "2.1.3"},
		{"46.0.1", "46.0.1"},
		{"2026.9.27", "2026.9.27"},
		{"1.26.4", "1.26.4"},
		{"7.0.1", "7.0.1"},
		{"1.0.0rc1", "1.0.0rc1"},
		{"1.0+", ""},
		{"1.0+abc.", ""},
		{"1..0", ""},
		{"", ""},
		{"1.0-", ""},
		{"a1.0", ""},
		{"1.0 a1", ""},
		{"1.0.dev1.dev2", ""},
		{"1.0a1a2", ""},
		{"1.0+abc+def", ""},
		{"vv1.0", ""},
		{"1.0post1", "1.0.post1"},
		{"1.0.POST1", "1.0.post1"},
		{"1.0-r1", "1.0.post1"},
		{"1.0+0001", "1.0+1"},
		{"1.0-1-1", ""},
		{"1.0a1-1", "1.0a1.post1"},
		{"000", "0"},
		{"1.0.0.0.0", "1.0.0.0.0"},
		{"1!", ""},
		{"!1", ""},
		{"1.0b", "1.0b0"},
		{"1.0-a1", "1.0a1"},
		{"1.0_a1", "1.0a1"},
		{"1.0.a.1", "1.0a1"},
		{"1.0\t", "1.0"},
		{"1.0\n", "1.0"},
		{"1.0\v", "1.0"},
		{"1.0-post", "1.0.post0"},
		{"1.0+abc_", ""},
		{"1.0+_abc", ""},
		{"1.0+a..b", ""},
		{"1.0.dev-1", "1.0.dev1"},
		{"1.0.devel", ""},
		{"1.0rc1.dev0", "1.0rc1.dev0"},
		{"1e3", ""},
		{"1.0.x", ""},
		{"0.1a1.post0.dev0+abc.1-2_3", "0.1a1.post0.dev0+abc.1.2.3"},
	} {
		got, err := NormalizeVersion(tc.in)
		if tc.want == "" {
			if err == nil || !errors.Is(err, ErrBadVersion) {
				t.Errorf("NormalizeVersion(%q) = %q, %v; want ErrBadVersion", tc.in, got, err)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("NormalizeVersion(%q) = %q, %v; want %q", tc.in, got, err, tc.want)
		}
		if again, err := NormalizeVersion(got); err != nil || again != got {
			t.Errorf("NormalizeVersion(%q) = %q, %v: the canonical form is not stable", got, again, err)
		}
	}
}

// TestNormalizeVersionBounds proves the two refusals before the pattern
// runs, a string past MaxVersion and any byte outside ASCII, and the one
// after it: a canonical form past MaxVersion, which could not be read again.
func TestNormalizeVersionBounds(t *testing.T) {
	long := "1." + strings.Repeat("0", MaxVersion-2)
	if got, err := NormalizeVersion(long); err != nil || got != "1.0" {
		t.Errorf("NormalizeVersion of %d bytes = %q, %v; want 1.0", len(long), got, err)
	}
	if _, err := NormalizeVersion(long + "0"); !errors.Is(err, ErrBadVersion) {
		t.Errorf("NormalizeVersion of %d bytes: %v; want ErrBadVersion", len(long)+1, err)
	}
	grows := strings.Repeat("1", MaxVersion-1) + "r"
	if got, err := NormalizeVersion(grows); !errors.Is(err, ErrBadVersion) {
		t.Errorf("NormalizeVersion of %d bytes whose canonical form is longer = %q, %v; want ErrBadVersion", len(grows), got, err)
	}
	fits := strings.Repeat("1", MaxVersion-6) + "r"
	if got, err := NormalizeVersion(fits); err != nil || got != strings.Repeat("1", MaxVersion-6)+".post0" {
		t.Errorf("NormalizeVersion(%q) = %q, %v", fits, got, err)
	}
	// U+212A KELVIN SIGN folds to "k" in Python's and Go's case-insensitive
	// matching; it is refused rather than read as a local label.
	for _, v := range []string{"1.0+K", "1.0 ", "1.0.poſt1"} {
		if _, err := NormalizeVersion(v); !errors.Is(err, ErrBadVersion) {
			t.Errorf("NormalizeVersion(%q): %v; want ErrBadVersion", v, err)
		}
	}
}

// TestNormalizeVersionHugeNumbers proves that numbers are normalised as
// strings: a release number past uint64 keeps its digits.
func TestNormalizeVersionHugeNumbers(t *testing.T) {
	got, err := NormalizeVersion("00099999999999999999999999999.1")
	if err != nil || got != "99999999999999999999999999.1" {
		t.Errorf("got %q, %v", got, err)
	}
}
