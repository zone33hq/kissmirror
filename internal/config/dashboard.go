package config

import (
	"fmt"

	"go.yaml.in/yaml/v3"
)

// DashboardMode is the `dashboard` setting: off, on (each viewer sees the
// repos it can read), or public (anyone sees every eligible repo's figures,
// while pulls keep following read rights; public dashboard spec §4).
type DashboardMode string

const (
	DashboardOff    DashboardMode = "false"
	DashboardOn     DashboardMode = "true"
	DashboardPublic DashboardMode = "public"
)

// Enabled reports whether the dashboard page is served at all.
func (m DashboardMode) Enabled() bool { return m == DashboardOn || m == DashboardPublic }

// Public reports whether the page shows every eligible repo to anyone.
func (m DashboardMode) Public() bool { return m == DashboardPublic }

// UnmarshalYAML accepts the booleans of earlier versions and the word public.
func (m *DashboardMode) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		if n.Value == string(DashboardPublic) {
			*m = DashboardPublic
			return nil
		}
		// yaml.v3 decodes the YAML 1.1 words (yes, no, on, off) into a
		// bool, as it did for the bool field of earlier versions.
		var b bool
		if n.Decode(&b) == nil {
			*m = DashboardOff
			if b {
				*m = DashboardOn
			}
			return nil
		}
	}
	return fmt.Errorf("line %d: dashboard is true, false or public, not %q", n.Line, n.Value)
}

// MarshalYAML writes true and false as booleans, as before, and public as
// the word.
func (m DashboardMode) MarshalYAML() (any, error) {
	if m == DashboardPublic {
		return string(m), nil
	}
	return m == DashboardOn, nil
}
