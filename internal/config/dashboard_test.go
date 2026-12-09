package config

import (
	"bytes"
	"strings"
	"testing"
)

func TestDashboardModeParses(t *testing.T) {
	for _, c := range []struct {
		line string
		want DashboardMode
	}{
		{"dashboard: true\n", DashboardOn},
		{"dashboard: false\n", DashboardOff},
		{"dashboard: public\n", DashboardPublic},
		{"", DashboardOn}, // the embedded default
		// YAML 1.1 booleans, which the bool field of earlier versions took.
		{"dashboard: off\n", DashboardOff},
		{"dashboard: no\n", DashboardOff},
		{"dashboard: on\n", DashboardOn},
		{"dashboard: yes\n", DashboardOn},
	} {
		cfg, err := loadString(t, "data: /d\n"+c.line, nil)
		if err != nil {
			t.Fatalf("%q: %v", c.line, err)
		}
		if cfg.Dashboard != c.want {
			t.Errorf("%q: got %q, want %q", c.line, cfg.Dashboard, c.want)
		}
	}
	if !DashboardPublic.Enabled() || !DashboardOn.Enabled() || DashboardOff.Enabled() {
		t.Error("Enabled: public and true are on, false is off")
	}
	if !DashboardPublic.Public() || DashboardOn.Public() || DashboardOff.Public() {
		t.Error("Public: only public")
	}
	_, err := loadString(t, "data: /d\ndashboard: yes-please\n", nil)
	if err == nil || !strings.Contains(err.Error(), "true, false or public") {
		t.Fatalf("want a refusal naming the allowed values, got %v", err)
	}
}

func TestDashboardModeShowRoundTrips(t *testing.T) {
	for _, v := range []string{"true", "false", "public"} {
		cfg, err := loadString(t, "data: /d\ndashboard: "+v+"\n", nil)
		if err != nil {
			t.Fatal(err)
		}
		var b bytes.Buffer
		if err := cfg.Show(&b); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(b.String(), "dashboard: "+v+"\n") {
			t.Errorf("%s: show wrote:\n%s", v, b.String())
		}
		again, err := loadString(t, b.String(), nil)
		if err != nil {
			t.Fatalf("%s: reload: %v", v, err)
		}
		if again.Dashboard != cfg.Dashboard {
			t.Errorf("%s: reload got %q", v, again.Dashboard)
		}
	}
}

func TestPresetURLOverrideIsRecorded(t *testing.T) {
	cfg, err := loadString(t, `
data: /d
repos:
  plain: { format: pypi, upstreams: [{ preset: pypi.org }] }
  same: { format: pypi, upstreams: [{ preset: pypi.org, url: "https://pypi.org/simple/" }] }
  harbor: { format: pypi, upstreams: [{ preset: pypi.org, url: "https://harbor.corp.internal/simple/" }] }
`, nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{"plain": false, "same": false, "harbor": true} {
		if got := cfg.Repo(name).Upstreams[0].URLOverridden; got != want {
			t.Errorf("%s: URLOverridden %v, want %v", name, got, want)
		}
	}
}
