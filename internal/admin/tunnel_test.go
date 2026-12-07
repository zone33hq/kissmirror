package admin

import (
	"errors"
	"strings"
	"testing"

	"github.com/zone33hq/kissmirror/internal/config"
)

// tunnelEngine is the rig's engine with one more repo, a tunnel one.
type tunnelEngine struct {
	Engine
	tunnel string
}

func (e tunnelEngine) Repo(name string) *config.Repo {
	if name == e.tunnel {
		r := &config.Repo{Name: name, Format: config.FormatTunnel}
		if err := r.SetTunnel([]string{"api.example.com"}, nil); err != nil {
			panic(err)
		}
		return r
	}
	return e.Engine.Repo(name)
}

// A purge or an invalidate of a tunnel repo is refused as an invalid request
// (tunnel spec §6.3), whoever calls the service: it holds no object.
func TestPurgeAndInvalidateRefuseTunnel(t *testing.T) {
	g := newRig(t, func(d *Deps) { d.Engine = tunnelEngine{Engine: d.Engine, tunnel: "payments"} })
	s := g.service()
	_, err := s.Purge(ctx, PurgeRequest{Repo: "payments", All: true})
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "purge does not apply to tunnel repo payments: it holds no object") {
		t.Fatalf("purge: %v", err)
	}
	_, err = s.Invalidate(ctx, InvalidateRequest{Repo: "payments"})
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "invalidate does not apply to tunnel repo payments: it holds no object") {
		t.Fatalf("invalidate: %v", err)
	}
}
