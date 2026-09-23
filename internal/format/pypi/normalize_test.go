package pypi

import "testing"

func TestNormalizeIsPEP503(t *testing.T) {
	cases := map[string]string{
		"requests":               "requests",
		"Django":                 "django",
		"zope.interface":         "zope-interface",
		"backports_abc":          "backports-abc",
		"a.-_b":                  "a-b",
		"Twisted--Core":          "twisted-core",
		"":                       "",
		"...":                    "-",
		"ruamel.yaml.clib":       "ruamel-yaml-clib",
		"typing_extensions":      "typing-extensions",
		"OPENTELEMETRY_SDK.Test": "opentelemetry-sdk-test",
	}
	for in, want := range cases {
		if got := Normalize(in); got != want {
			t.Errorf("Normalize(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNormalizeIsIdempotent(t *testing.T) {
	for _, in := range []string{"Zope.Interface", "a__b", "---", "x", "A-.-B"} {
		once := Normalize(in)
		if twice := Normalize(once); twice != once {
			t.Errorf("Normalize(%q) = %q, then %q", in, once, twice)
		}
		if !IsNormalized(once) {
			t.Errorf("IsNormalized(Normalize(%q)) is false for %q", in, once)
		}
	}
}

func TestIsNormalizedAgreesWithNormalize(t *testing.T) {
	for _, in := range []string{"requests", "Django", "a.b", "a_b", "a--b", "a-b", "", "-", "a-b-c", "ä"} {
		if got, want := IsNormalized(in), Normalize(in) == in; got != want {
			t.Errorf("IsNormalized(%q) = %v, Normalize gives %q", in, got, Normalize(in))
		}
	}
}
