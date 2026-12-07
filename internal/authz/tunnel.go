package authz

import (
	"net/netip"
	"slices"
	"strconv"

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

// tunnelSource is the level on a tunnel repo and its source: the repo's own
// grant, and, when the repo sets no clients, not the anonymous group's. A
// tokenless request is the only thing that grant could serve, and the
// listener never serves it without clients (§6.3), so it is granted to no one
// rather than to every user and service account that carries it.
func (s *Service) tunnelSource(r auth.Rights, repo *config.Repo) (auth.Level, string) {
	if repo.HasClients() {
		return r.NamedSource(repo.Name)
	}
	return r.NamedSourceNoAnonymous(repo.Name)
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

// ReadsEveryTunnelRepo reports whether rights hold read on every configured
// tunnel repo, by name as always (tunnel spec §18.5): what /_metrics asks
// beyond '*', since its tunnel series name tunnel repos. True when there is
// none.
func (s *Service) ReadsEveryTunnelRepo(r auth.Rights) bool {
	for _, t := range s.cfg.TunnelRepos() {
		if l, _ := s.tunnelSource(r, t); l < auth.Read {
			return false
		}
	}
	return true
}

// AnonymousTunnelGrants lists the tunnel repos the anonymous group is granted
// by name while the repo sets no clients, in name order: a grant that serves
// no one, anonymous or authenticated (§6.3), which the start warns about.
// It reads the grant itself, since LevelIn no longer reports it.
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
// the client's address (tunnel.refused, §9.2). repo is the repo the refusal
// is attributed to, nil for denied_host. It aggregates per minute like
// auth.refused, by address, actor, token, result and target; the target is
// never what the client invents freely (tunnel spec §18.7), or one client
// could write a record per name it makes up: "tunnel:" for every denied_host,
// and for a listed host the repo's entry that matched it (the wildcard
// "*.s3.fr-par.scw.cloud:443", not the name under it). The requested host and
// port are in the detail, the first occurrence's of the minute, as the repo.
func (s *Service) TunnelRefused(c Caller, repo *config.Repo, host string, port int, result string) {
	target := "tunnel:"
	detail := map[string]any{"result": result, "host": host + ":" + strconv.Itoa(port)}
	if repo != nil {
		detail["repo"] = repo.Name
		for _, h := range repo.TunnelHosts() {
			if h.Matches(host, port) {
				target += h.String()
				break
			}
		}
	}
	s.log.Failure(s.record(c, audit.ActionTunnelRefused, target, audit.ResultRefused, detail),
		c.Principal.TokenID+"/"+result)
}

// TunnelAccount is the principal `kissmirror tunnel check --as name` asks
// about (tunnel spec §9.4): a user or a service account by name, with
// whether it is disabled, which the listener answers auth_failed whatever its
// grants; anonymous, the principal of a CONNECT without credentials; and
// root, which never opens a tunnel (ruling 10) and which the check names
// rather than refuses. A token id is refused by name: the check takes the
// account a token belongs to, not the token, whose scope it does not apply.
func (s *Service) TunnelAccount(name string) (p auth.Principal, disabledAcct bool, err error) {
	switch name {
	case auth.AnonymousName:
		return auth.Anonymous, false, nil
	case auth.RootName:
		return auth.Root, false, nil
	}
	snap := s.store.Snapshot()
	if p, ok := snap.PrincipalOf(name); ok {
		return p, disabled(snap, p), nil
	}
	if _, ok := snap.Token(name); ok {
		return auth.Principal{}, false, invalid("%q is a token id; --as takes the name of a user or service account", name)
	}
	return auth.Principal{}, false, invalid("no user or service account named %q", name)
}
