package authz

import "github.com/jonhicks/kissmirror/internal/auth"

// AccessReport is what the Access page, `kissmirror access` and the MCP
// access tool show (spec §7.2, §9.2): a principal's or a token's effective
// rights per configured repo, each with the group that grants it.
type AccessReport struct {
	// Principal is the user or service account; for a token, its owner with
	// the token's id, read-only cap and repos scope (hosted spec §7.2).
	Principal auth.Principal `json:"principal"`
	Disabled  bool           `json:"disabled"`
	// TokenState is the token's state (auth.TokenActive…), for a token.
	TokenState string   `json:"token_state,omitempty"`
	Groups     []string `json:"groups"`
	Admin      bool     `json:"admin"`
	AdminGroup string   `json:"admin_group,omitempty"`
	// Repos is '*' first, then every configured repo, by name as the
	// configuration sorts them.
	Repos []RepoAccess `json:"repos"`
	// Dormant are the grants on repos that are not configured: kept, shown
	// as "unknown repo", granting nothing until the repo is back (§4.2).
	Dormant []auth.Grant `json:"dormant"`
	// DormantScope are the repos of a token's scope that are not
	// configured: kept, reaching nothing until the repo is back.
	DormantScope []string `json:"dormant_scope,omitempty"`
}

// RepoAccess is one repo's level and where it comes from ("" when nothing
// grants it). Hosted says the repo is a hosted one, which the anonymous
// group's '*' does not reach (hosted spec §7.1).

type RepoAccess struct {
	Repo   string     `json:"repo"`
	Format string     `json:"format,omitempty"`
	Hosted bool       `json:"hosted,omitempty"`
	Level  auth.Level `json:"level"`
	Group  string     `json:"group,omitempty"`
}

// Access reports the rights of target: a user or service account by name, or
// a token by its public id. Admin only; a read, so an admin's token may ask
// (the MCP access tool), a read-only one may not, having no admin right. A
// disabled principal, or a token that is not live, has no rights, and the
// report says why.
func (s *Service) Access(c Caller, target string) (AccessReport, error) {
	if !s.Rights(c.Principal).Admin() {
		return AccessReport{}, forbidden("%s does not have the admin right", c.Principal.Name)
	}
	snap := s.store.Snapshot()
	var rep AccessReport
	p, isPrincipal := snap.PrincipalOf(target)
	if !isPrincipal {
		tok, found := snap.Token(target)
		if !found {
			return AccessReport{}, notFound("%q is neither a user, a service account nor a token id", target)
		}
		// An owner that is gone leaves a principal of no kind, which has
		// no rights.
		p, _ = snap.PrincipalOf(tok.Owner)
		p.Name, p.TokenID, p.ReadOnly, p.Repos = tok.Owner, tok.ID, tok.ReadOnly, tok.Repos
		rep.TokenState = tok.State(s.now())
	}
	rep.Principal = p
	if u, isUser := snap.User(p.Name); isUser {
		rep.Disabled, rep.Groups = u.Disabled, u.Groups
	} else if a, isSA := snap.ServiceAccount(p.Name); isSA {
		rep.Disabled, rep.Groups = a.Disabled, a.Groups
	} else {
		rep.Disabled = true // a token whose owner is gone
	}
	rights := snap.Rights(p)
	if rep.TokenState == auth.TokenExpired || rep.TokenState == auth.TokenRevoked {
		rights = auth.Rights{}
	}
	rep.Admin, rep.AdminGroup = rights.Admin(), rights.AdminGroup()
	lvl, group := s.SourceIn(rights, auth.AllRepos)
	rep.Repos = append(rep.Repos, RepoAccess{Repo: auth.AllRepos, Level: lvl, Group: group})
	configured := map[string]bool{}
	for _, r := range s.cfg.Repos {
		configured[r.Name] = true
		lvl, group := s.SourceIn(rights, r.Name)
		rep.Repos = append(rep.Repos, RepoAccess{Repo: r.Name, Format: r.Format, Hosted: r.Hosted(), Level: lvl, Group: group})
	}
	rep.DormantScope = s.Dormant(p.Repos)
	rep.Dormant = []auth.Grant{}
	for _, g := range rights.Grants() {
		if g.Repo != auth.AllRepos && !configured[g.Repo] {
			rep.Dormant = append(rep.Dormant, g)
		}
	}
	if rep.Groups == nil {
		rep.Groups = []string{}
	}
	return rep, nil
}
