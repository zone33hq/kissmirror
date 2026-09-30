package main

import (
	"strings"
	"testing"

	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/format"
)

// TestEveryFormatIsRegistered: a repo whose format the binary does not
// register is refused by server.New at start, and `client-config` lists the
// guides of the formats registered here and of no other.
func TestEveryFormatIsRegistered(t *testing.T) {
	formats := newFormats(format.Deps{})
	for _, name := range []string{config.FormatPyPI, config.FormatRaw, config.FormatOCI, config.FormatNPM} {
		f, ok := formats[name]
		if !ok || f.Name() != name {
			t.Errorf("format %q is not registered", name)
		}
	}
	// The npm guides of npm spec §9.1, in their order, then the three of a
	// hosted npm repo (Plan R ruling R17).
	if got := strings.Join(newGuides(formats).Envs(config.FormatNPM), ","); got != "npm,yarn,yarn-berry,pnpm,bun,docker,npm-publish,pnpm-publish,yarn-publish" {
		t.Errorf("npm guides: %s", got)
	}
}
