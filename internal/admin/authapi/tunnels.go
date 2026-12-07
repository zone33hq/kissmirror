package authapi

import (
	"errors"
	"net/http"
	"net/netip"
	"sort"
	"time"

	"github.com/zone33hq/kissmirror/internal/admin"
	"github.com/zone33hq/kissmirror/internal/tunnel"
)

// PathTunnels is GET /tunnels: what is relaying now (tunnel spec §8.4, §9.4).
// PathTunnelCheck is POST /tunnel/check: tunnel.Explain against the
// instance's grants, without connecting anywhere (§9.4).
const (
	PathTunnels     = "/tunnels"
	PathTunnelCheck = "/tunnel/check"
)

// TunnelCheckRequest is the body of POST /tunnel/check: a host or host:port,
// the account to answer for ("" is anonymous) and the client's address (""
// is not given).
type TunnelCheckRequest struct {
	Host string `json:"host"`
	As   string `json:"as"`
	From string `json:"from"`
}

// TunnelDoc is one open tunnel. Actor is "anonymous" when no token was sent,
// and Token is then empty: such a tunnel is listed like any other, since an
// open tunnel is what an operator looks for when a token is revoked (§8.4).
// Bytes are read when the list is built; a tunnel that has moved none says 0.
type TunnelDoc struct {
	ID         uint64    `json:"id"`
	Repo       string    `json:"repo"`
	Host       string    `json:"host"`
	Port       int       `json:"port"`
	Address    string    `json:"address"`
	Actor      string    `json:"actor"`
	Token      string    `json:"token"`
	Client     string    `json:"client"`
	Since      time.Time `json:"since"`
	AgeSeconds int64     `json:"age_seconds"`
	BytesIn    int64     `json:"bytes_in"`
	BytesOut   int64     `json:"bytes_out"`
}

// TunnelsResult is GET /tunnels, oldest first. Listener is false when the
// instance has no tunnel listener, which `tunnel ls` says rather than
// printing an empty list that would read as "nothing is open".
type TunnelsResult struct {
	Listener bool        `json:"listener"`
	Tunnels  []TunnelDoc `json:"tunnels"`
}

// Docs turns the registry's records into the documents of the endpoint and of
// the admin UI's page, oldest first (ties by ID, which grows).
func Docs(open []tunnel.Open, now time.Time) []TunnelDoc {
	out := make([]TunnelDoc, 0, len(open))
	for _, o := range open {
		d := TunnelDoc{ID: o.ID, Repo: o.Repo, Host: o.Host, Port: o.Port, Address: o.Addr.String(),
			Actor: o.Actor, Token: o.Token, Client: o.Client.String(), Since: o.Since,
			AgeSeconds: int64(now.Sub(o.Since) / time.Second)}
		if o.Counters != nil {
			d.BytesIn, d.BytesOut = o.Counters.In.Load(), o.Counters.Out.Load()
		}
		out = append(out, d)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].Since.Equal(out[j].Since) {
			return out[i].Since.Before(out[j].Since)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func (a api) tunnels(w http.ResponseWriter, _ *http.Request) {
	res := TunnelsResult{Tunnels: []TunnelDoc{}}
	if a.o.Tunnels != nil {
		res.Listener = true
		res.Tunnels = Docs(a.o.Tunnels(), a.o.Now())
	}
	admin.WriteJSON(w, http.StatusOK, res)
}

func (a api) tunnelCheck(w http.ResponseWriter, r *http.Request) {
	var req TunnelCheckRequest
	if !admin.Decode(w, r, &req) {
		return
	}
	var from netip.Addr
	if req.From != "" {
		var err error
		if from, err = netip.ParseAddr(req.From); err != nil {
			admin.Fail(w, http.StatusBadRequest, "--from must be an IP address")
			return
		}
	}
	e, err := tunnel.Explain(a.o.Config, a.o.Authz, req.Host, req.As, from)
	var ce *tunnel.CheckError
	switch {
	case errors.As(err, &ce):
		admin.Fail(w, http.StatusBadRequest, ce.Msg)
	case err != nil:
		failErr(w, err)
	default:
		admin.WriteJSON(w, http.StatusOK, e)
	}
}
