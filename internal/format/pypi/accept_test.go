package pypi

import "testing"

func TestNegotiate(t *testing.T) {
	cases := []struct {
		accept string
		want   Output
		ok     bool
	}{
		{"", OutputHTML, true},
		{"   ", OutputHTML, true},
		{"*/*", OutputHTML, true},
		{"text/html", OutputHTML, true},
		{"text/*", OutputHTML, true},
		{mediaJSON, OutputJSON, true},
		{mediaHTMLv1, OutputHTMLv1, true},
		// Both PEP 691 types are application/*: the tie goes to HTML, like
		// every other tie.
		{"application/*", OutputHTMLv1, true},
		// pip sends the three, JSON first: JSON wins.
		{mediaJSON + ", " + mediaHTMLv1 + ";q=0.2, text/html;q=0.01", OutputJSON, true},
		// The same q everywhere gives HTML, which every installer reads.
		{mediaJSON + ", text/html", OutputHTML, true},
		// An explicit refusal of JSON.
		{mediaJSON + ";q=0, text/html", OutputHTML, true},
		{"text/html;q=0.5, " + mediaJSON + ";q=0.9", OutputJSON, true},
		// Nothing acceptable.
		{"application/xml", OutputHTML, false},
		{"text/html;q=0", OutputHTML, false},
		{"*/*;q=0", OutputHTML, false},
		// A wildcard is less specific than an exact refusal.
		{"*/*, " + mediaJSON + ";q=0", OutputHTML, true},
		// Nonsense is treated as no header rather than as a refusal.
		{",,,", OutputHTML, true},
		{";;;", OutputHTML, true},
		// Case and spacing are not significant.
		{"TEXT/HTML ; Q=1.0", OutputHTML, true},
		{"  " + mediaJSON + "  ", OutputJSON, true},
	}
	for _, c := range cases {
		got, ok := Negotiate(c.accept)
		if got != c.want || ok != c.ok {
			t.Errorf("Negotiate(%q) = %v, %v; want %v, %v", c.accept, got, ok, c.want, c.ok)
		}
	}
}

func TestOutputContentType(t *testing.T) {
	if got := OutputHTML.ContentType(); got != htmlCharset {
		t.Errorf("html content type = %q", got)
	}
	if got := OutputHTMLv1.ContentType(); got != mediaHTMLv1 {
		t.Errorf("html v1 content type = %q", got)
	}
	if got := OutputJSON.ContentType(); got != mediaJSON {
		t.Errorf("json content type = %q", got)
	}
	if !OutputJSON.IsJSON() || OutputHTMLv1.IsJSON() {
		t.Error("IsJSON does not tell the two apart")
	}
	if OutputJSON.String() != "json" || OutputHTMLv1.String() != "html-v1" || OutputHTML.String() != "html" {
		t.Error("the output names are not the ones the cache keys on")
	}
}

func TestUpstreamAcceptPrefersJSON(t *testing.T) {
	// What KissMirror sends upstream must itself negotiate to JSON, or a
	// mirror of a mirror would settle on HTML and lose PEP 700.
	if got, ok := Negotiate(UpstreamAccept); !ok || got != OutputJSON {
		t.Errorf("UpstreamAccept negotiates to %v, %v", got, ok)
	}
}

func TestParseQ(t *testing.T) {
	cases := map[string]int{"1": 1000, "1.0": 1000, "0.5": 500, "0.001": 1, "0": 0, "x": 0, "-1": 0, "2": 1000}
	for in, want := range cases {
		if got := parseQ(in); got != want {
			t.Errorf("parseQ(%q) = %d, want %d", in, got, want)
		}
	}
}
