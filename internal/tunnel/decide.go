package tunnel

import (
	"context"
	"fmt"
	"net/netip"
	"strconv"

	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/config"
)

// Authorizer is what the decision needs of authz; *authz.Service satisfies
// it, and tests supply a table.
type Authorizer interface {
	Authenticate(ctx context.Context, authorization, ip string) (auth.Principal, error)
	TunnelAllowed(p auth.Principal, repo *config.Repo, client netip.Addr) string
}

// Request is a CONNECT as the decision sees it. ProxyAuthorization carries
// every value of the header, so that two of them are refused as malformed,
// as server.authenticate does for Authorization.
type Request struct {
	Host               string
	Port               int
	ProxyAuthorization []string
	Client             netip.Addr
}

// Decision is the answer of spec §6.2. Result "" means allowed, with Repo
// the first allowed repo in name order (§6.1 rule 4); otherwise Status and
// Message are what the client is told. Candidates and CredErr are kept for
// the server's logs, metrics and audit record.
type Decision struct {
	Repo       *config.Repo
	Candidates []*config.Repo
	Principal  auth.Principal
	CredErr    error
	Result     string
	Status     int
	Message    string
}

// challenge is the body of both 407s; the server adds Proxy-Authenticate.
const challenge = "proxy authentication required"

// Decide applies spec §6.1 in its order: the host first, which tells a
// client without credentials whether a host is on the allowlist and spares
// it a 407 for a host nobody may reach (ruling 11); then the credentials;
// then the grants.
func Decide(ctx context.Context, cfg *config.Config, az Authorizer, req Request) Decision {
	// The target is client text and is echoed in messages: a CONNECT that
	// is not a name and a port is refused before anything reads it, with a
	// message of ours (the tunnel server's 400).
	if !config.ValidTunnelName(req.Host) || req.Port < 1 || req.Port > 65535 {
		return Decision{}.refuse(400, "bad_request", "the CONNECT target must be a host name and a port")
	}
	// An IPv4 peer arrives as ::ffff:a.b.c.d on a dual-stack listener.
	req.Client = req.Client.Unmap()
	hostPort := req.Host + ":" + strconv.Itoa(req.Port)
	var d Decision
	for _, r := range cfg.TunnelRepos() {
		if r.MatchesHost(req.Host, req.Port) {
			d.Candidates = append(d.Candidates, r)
		}
	}
	if len(d.Candidates) == 0 {
		return d.refuse(403, "denied_host", hostPort+" is not in any tunnel repo of this instance")
	}

	// A header that is there but empty, or there twice, is worth nothing
	// and which of two a client meant is not our guess. Any credential
	// error is final, a well-formed non-token included, whatever anonymous
	// could do (ruling 9).
	var err error
	switch h := req.ProxyAuthorization; {
	case len(h) > 1 || len(h) == 1 && h[0] == "":
		d.Principal, err = auth.Anonymous, fmt.Errorf("tunnel: malformed Proxy-Authorization")
	case len(h) == 1:
		d.Principal, err = az.Authenticate(ctx, h[0], req.Client.String())
	default:
		d.Principal, err = az.Authenticate(ctx, "", req.Client.String())
	}
	if err != nil {
		d.Principal = auth.Anonymous
		d.CredErr = err
		return d.refuse(407, "auth_failed", challenge)
	}

	var deniedClient *config.Repo
	needAuthSeen := false
	for _, r := range d.Candidates {
		switch az.TunnelAllowed(d.Principal, r, req.Client) {
		case "":
			d.Repo = r
			return d
		case "auth_required":
			needAuthSeen = true
		case "denied_client":
			if deniedClient == nil {
				deniedClient = r
			}
		}
	}
	switch {
	case needAuthSeen:
		return d.refuse(407, "auth_required", challenge)
	case deniedClient != nil:
		return d.refuse(403, "denied_client", req.Client.String()+" is not in the clients of "+deniedClient.Name)
	}
	// The message names no repo: the dashboard hides from an actor the
	// repos it cannot read (§6.2).
	return d.refuse(403, "denied_actor", d.Principal.Name+" may not open tunnels to "+hostPort)
}

func (d Decision) refuse(status int, result, msg string) Decision {
	d.Status, d.Result, d.Message = status, result, msg
	return d
}
