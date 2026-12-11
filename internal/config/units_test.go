package config

import (
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

func TestParseSize(t *testing.T) {
	good := map[string]Size{
		"0": 0, "1024": 1024, "10B": 10, "1KiB": 1 << 10, " 2 MiB ": 2 << 20,
		"500GiB": 500 << 30, "1.5TiB": 3 << 39,
	}
	for in, want := range good {
		got, err := ParseSize(in)
		if err != nil || got != want {
			t.Errorf("ParseSize(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "abc", "-1", "5GB", "1e30TiB", "NaN", "Inf"} {
		if _, err := ParseSize(in); err == nil {
			t.Errorf("ParseSize(%q): want an error", in)
		}
	}
}

func TestSizeString(t *testing.T) {
	cases := map[Size]string{0: "0", 1536: "1536", 1 << 10: "1KiB", 500 << 30: "500GiB", 3 << 40: "3TiB"}
	for in, want := range cases {
		if got := in.String(); got != want {
			t.Errorf("Size(%d).String() = %q, want %q", in, got, want)
		}
	}
}

func TestParseMinFree(t *testing.T) {
	m, err := ParseMinFree("5%")
	if err != nil || m.Percent != 5 || m.Bytes != 0 {
		t.Fatalf("got %+v, %v", m, err)
	}
	if got := m.Threshold(1000); got != 50 {
		t.Errorf("Threshold = %d, want 50", got)
	}
	m, err = ParseMinFree("10GiB")
	if err != nil || m.Percent != 0 || m.Bytes != 10<<30 {
		t.Fatalf("got %+v, %v", m, err)
	}
	if got := m.Threshold(1); got != 10<<30 {
		t.Errorf("Threshold = %d", got)
	}
	for _, in := range []string{"100%", "-1%", "x%", "", "5 percent"} {
		if _, err := ParseMinFree(in); err == nil {
			t.Errorf("ParseMinFree(%q): want an error", in)
		}
	}
}

func TestParseTTL(t *testing.T) {
	ttl, err := ParseTTL("30s")
	if err != nil || ttl.D != 30*time.Second || ttl.Forever {
		t.Fatalf("got %+v, %v", ttl, err)
	}
	now := time.Now()
	if !ttl.Fresh(now.Add(-10*time.Second), now) || ttl.Fresh(now.Add(-31*time.Second), now) {
		t.Error("Fresh is wrong for 30s")
	}
	forever, err := ParseTTL("forever")
	if err != nil || !forever.Forever || !forever.Fresh(now.Add(-24*time.Hour), now) {
		t.Fatalf("got %+v, %v", forever, err)
	}
	// A zero checked_at is never fresh, whatever the ttl: `admin invalidate`
	// zeroes it, and a "forever" upstream must be rechecked afterwards.
	if forever.Fresh(time.Time{}, now) || ttl.Fresh(time.Time{}, now) {
		t.Error("a zero checked_at must never be fresh")
	}
	for _, in := range []string{"", "soon", "-5s", "10"} {
		if _, err := ParseTTL(in); err == nil {
			t.Errorf("ParseTTL(%q): want an error", in)
		}
	}
}

func TestParseClockTime(t *testing.T) {
	c, err := ParseClockTime("03:00")
	if err != nil || c.Hour != 3 || c.Minute != 0 || c.String() != "03:00" {
		t.Fatalf("got %+v, %v", c, err)
	}
	for _, in := range []string{"25:00", "3", "03:60", ""} {
		if _, err := ParseClockTime(in); err == nil {
			t.Errorf("ParseClockTime(%q): want an error", in)
		}
	}
}

type unitsDoc struct {
	S Size      `yaml:"s"`
	M MinFree   `yaml:"m"`
	T TTL       `yaml:"t"`
	F TTL       `yaml:"f"`
	D Duration  `yaml:"d"`
	C ClockTime `yaml:"c"`
	U ClockTime `yaml:"u"`
}

func TestUnitsYAMLRoundTrip(t *testing.T) {
	in := "s: 500GiB\nm: 5%\nt: 10m\nf: forever\nd: 90s\nc: \"03:00\"\nu: 23:59\n"
	var doc unitsDoc
	if err := yaml.Unmarshal([]byte(in), &doc); err != nil {
		t.Fatal(err)
	}
	want := unitsDoc{
		S: 500 << 30, M: MinFree{Percent: 5}, T: TTL{D: 10 * time.Minute}, F: TTL{Forever: true},
		D: Duration(90 * time.Second), C: ClockTime{Hour: 3}, U: ClockTime{Hour: 23, Minute: 59},
	}
	if doc != want {
		t.Fatalf("decoded %+v, want %+v", doc, want)
	}
	out, err := yaml.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	var again unitsDoc
	if err := yaml.Unmarshal(out, &again); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if again != want {
		t.Fatalf("round trip gave %+v\n%s", again, out)
	}
}

func TestUnitsYAMLErrors(t *testing.T) {
	for _, in := range []string{"s: 12XB", "m: 100%", "t: soon", "d: -1s", "c: 25:00", "s: [1]"} {
		var doc unitsDoc
		if err := yaml.Unmarshal([]byte(in), &doc); err == nil {
			t.Errorf("%q: want an error", in)
		}
	}
}
