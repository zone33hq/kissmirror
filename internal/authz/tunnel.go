package authz

import (
	"net/netip"
	"slices"

	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/config"
)

// Tunnel reports whether repo is a configured tunnel repo. The configuration
// is fixed for the life of the process, so the answer is too.
func (s *Service) Tunnel(repo string) bool {
	r := s.cfg.Repo(repo)
	return r != nil && r.Tunnel()
}

// TunnelAllowed decides whether p may open a tunnel through repo from the
// connection address client (tunnel spec §6.1 step 3, §6.3). "" is allowed;
// otherwise the result the listener answers and audits:
//
//   - auth_required: anonymous without the right, or anonymous on a repo that
//     sets no clients. A tokenless tunnel is allowed only when the client's
//     address is the credential (ruling 3), whatever the grant says.
//   - denied_actor: a principal without read on the repo by name.
//   - denied_client: read held, but the address is outside the repo's clients.
//
// The level is LevelIn's, which routes a tunnel repo through NamedLevel: root
// and every '*' are already left out, and a read-only or scoped token keeps
// its limits (ruling 10). read is the one right a tunnel needs; write and
// delete add nothing.
func (s *Service) TunnelAllowed(p auth.Principal, repo *config.Repo, client netip.Addr) string {
	anonymous := p.Kind == auth.KindAnonymous
	if s.LevelIn(s.Rights(p), repo.Name) < auth.Read {
		if anonymous {
			return "auth_required"
		}
		return "denied_actor"
	}
	if anonymous && !repo.HasClients() {
		return "auth_required"
	}
	if !repo.ClientAllowed(client) {
		return "denied_client"
	}
	return ""
}

// AnonymousTunnelGrants lists the tunnel repos the anonymous group is granted
// by name while the repo sets no clients, in name order: a grant that can
// never serve a request (§6.3), which the start warns about.
func (s *Service) AnonymousTunnelGrants() []string {
	rights := s.Rights(auth.Anonymous)
	var out []string
	for _, r := range s.cfg.TunnelRepos() {
		if !r.HasClients() && rights.NamedLevel(r.Name) >= auth.Read {
			out = append(out, r.Name)
		}
	}
	slices.Sort(out)
	return out
}

// TunnelRefused records a CONNECT refused for a reason of authorisation or of
// the client's address (tunnel.refused, §9.2). It aggregates per minute like
// auth.refused, by token, host and port, and result, so that a client in a
// retry loop writes a line a minute; the address, actor and repo of the
// first occurrence stay in the record.
func (s *Service) TunnelRefused(c Caller, repo, hostport, result string) {
	s.log.Failure(s.record(c, audit.ActionTunnelRefused, "tunnel:"+hostport, audit.ResultRefused,
		map[string]any{"result": result, "repo": repo}), c.Principal.TokenID+"/"+result)
}
