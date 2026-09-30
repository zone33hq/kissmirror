package authz

import (
	"fmt"
	"strings"

	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/config"
)

// OpenProbe is a main listener whose /v2/ probe is open while it serves
// hosted oci repos (Plan S ruling S48). The main listener serves every oci
// repo, and its probe answers without credentials while anonymous may read
// one of them (auth spec §6.3). podman, skopeo and buildah (containers/
// image) send their login only after the probe asks for it, so they never
// send it there: their pushes to a hosted repo fail with authentication required
// although their login succeeded (docker 29 pushes and pulls there, the
// matrix found, but its login of a wrong token succeeds). A hosted repo
// with a listener of its own is left out: its port's probe asks, since
// anonymous reads nothing there but that repo, and its guides name the
// port.
type OpenProbe struct {
	// Open is the first oci repo, in configuration order, that anonymous
	// may read: what opens the probe.
	Open string
	// Hosted are the hosted oci repos pushed to through the main listener
	// alone, in configuration order.
	Hosted []string
}

// OpenProbe reports the main listener's state of Plan S ruling S48, from
// the configuration and the anonymous group's grants as they are now: ok
// is false when no hosted oci repo is reached through an open probe.
func (s *Service) OpenProbe() (OpenProbe, bool) {
	var p OpenProbe
	for _, r := range s.cfg.Repos {
		if r.Format != config.FormatOCI {
			continue
		}
		if p.Open == "" && s.Allowed(auth.Anonymous, r.Name, auth.Read) {
			p.Open = r.Name
		}
		if r.Hosted() && r.Listen == "" {
			p.Hosted = append(p.Hosted, r.Name)
		}
	}
	return p, p.Open != "" && len(p.Hosted) > 0
}

// Warning is the sentence the dashboard shows and serve logs: what is
// wrong, and the fix, a port of each hosted repo's own.
func (p OpenProbe) Warning() string {
	which := "it"
	if len(p.Hosted) > 1 {
		which = "each"
	}
	return fmt.Sprintf("the main listener's /v2/ answers without asking for credentials, since anonymous may read the oci repo %s: "+
		"podman, skopeo and buildah never send their login there, and their pushes to %s fail (authentication required); "+
		"give %s a port of its own (listen:) and push through it, as its guides then say",
		p.Open, strings.Join(p.Hosted, ", "), which)
}
