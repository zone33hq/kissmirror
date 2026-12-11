package tunnel

import (
	"fmt"
	"net/netip"
	"strconv"
	"strings"

	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/config"
)

// CheckAuthorizer is what Explain needs of authz; *authz.Service satisfies
// it. TunnelAccount resolves --as by name; Rights and SourceIn give the
// grant behind a level, so that a line can name the rule that decided;
// TunnelAllowed is the listener's own per-repo decision.
type CheckAuthorizer interface {
	TunnelAccount(name string) (auth.Principal, bool, error)
	Rights(p auth.Principal) auth.Rights
	SourceIn(r auth.Rights, repo string) (auth.Level, string)
	TunnelAllowed(p auth.Principal, repo *config.Repo, client netip.Addr) string
}

// CheckError is a question Explain cannot answer as asked: a target that is
// not a host name and a port, or an --as that names no account. The admin
// API answers it 400 and the CLI exits 2, as for a usage error.
type CheckError struct{ Msg string }

func (e *CheckError) Error() string { return e.Msg }

// Explanation is `kissmirror tunnel check` (tunnel spec §9.4): the decision
// of §6.1 for an account from an address, taken without connecting
// anywhere. Verdict is allowed, refused or undecided: undecided when the
// grants were not consulted (the admin socket was unreachable), or when the
// answer hangs on a repo's clients and no address was given. Result is
// Decide's result for a decided verdict ("" when allowed, Repo then naming
// the repo the tunnel is attributed to), and Reason the verdict line of the
// text. Note, when allowed for an account, says what the check does not
// see: it answers for the account, and a token of it scoped away from every
// allowed candidate (hosted spec §7.2) is still refused.
type Explanation struct {
	Host            string         `json:"host"`
	Port            int            `json:"port"`
	As              string         `json:"as"`
	From            string         `json:"from,omitempty"`
	Candidates      []CandidateDoc `json:"candidates"`
	GrantsConsulted bool           `json:"grants_consulted"`
	Verdict         string         `json:"verdict"`
	Result          string         `json:"result"`
	Repo            string         `json:"repo,omitempty"`
	Reason          string         `json:"reason"`
	Note            string         `json:"note,omitempty"`
}

// CandidateDoc is one repo whose hosts cover the target. ClientMatch is nil
// when the repo sets no clients or no address was given; Grant is a group
// whose grant by name gives read, the one SourceIn reports and not every
// one that does, "" when none does; Allowed is nil
// when the grants were not consulted. Result is TunnelAllowed's for the
// repo, and Reason its line of the text.
type CandidateDoc struct {
	Repo        string   `json:"repo"`
	Clients     []string `json:"clients"`
	ClientMatch *bool    `json:"client_match"`
	Grant       string   `json:"grant"`
	Allowed     *bool    `json:"allowed"`
	Result      string   `json:"result"`
	Reason      string   `json:"reason"`
}

// Explain answers for hostport (name or name:port, 443 by default), the
// account as ("" is anonymous, a CONNECT without credentials) and the
// address from (invalid: not given). az nil is the admin socket unreachable:
// the candidates and their clients come from cfg alone.
//
// The candidates and the verdict over them are Decide's own (Candidates,
// verdict), and each repo's answer is TunnelAllowed's, so that the check
// tells an operator what the listener would do: §18.3 and root's refusal
// included. What Explain adds is the reason, read from the grants.
//
// Explain connects nowhere (§9.4): it takes no Dialer and no resolver, and
// reads only cfg and az. A host is explained whether or not it resolves.
func Explain(cfg *config.Config, az CheckAuthorizer, hostport, as string, from netip.Addr) (Explanation, error) {
	h, err := config.ParseTunnelHost(hostport)
	if err != nil || h.Wildcard {
		return Explanation{}, &CheckError{Msg: fmt.Sprintf("%q is not a host name, or a host name and a port", hostport)}
	}
	if as == "" {
		as = auth.AnonymousName
	}
	// Only a name reaches a line of the answer: what is not one is quoted
	// in the error, so that the CLI prints one line whatever was typed. A
	// token id has the grammar of a name, and authz tells it apart.
	if as != auth.AnonymousName && as != auth.RootName && !auth.ValidName(as) {
		return Explanation{}, &CheckError{Msg: fmt.Sprintf("no user or service account named %q", as)}
	}
	from = from.Unmap()
	e := Explanation{Host: h.Name, Port: h.Port, As: as, Candidates: []CandidateDoc{}}
	if from.IsValid() {
		e.From = from.String()
	}
	target := h.Name + ":" + strconv.Itoa(h.Port)
	cands := Candidates(cfg, h.Name, h.Port)
	if len(cands) == 0 {
		e.Verdict, e.Result = "refused", "denied_host"
		e.Reason = "refused (denied_host): " + target + " is not in any tunnel repo of this instance"
		return e, nil
	}
	for _, r := range cands {
		c := CandidateDoc{Repo: r.Name, Clients: append([]string{}, r.Clients...)}
		if r.HasClients() && from.IsValid() {
			m := r.ClientAllowed(from)
			c.ClientMatch = &m
		}
		e.Candidates = append(e.Candidates, c)
	}
	if az == nil {
		for i, r := range cands {
			e.Candidates[i].Reason = clientsLine(r, from) + "; grants not consulted"
		}
		e.Verdict = "undecided"
		e.Reason = "undecided: the admin socket is unreachable: grants were not consulted"
		return e, nil
	}

	p, disabled, err := az.TunnelAccount(as)
	if err != nil {
		return Explanation{}, &CheckError{Msg: err.Error()}
	}
	e.GrantsConsulted = true
	rights := az.Rights(p)
	results := make([]string, len(cands))
	for i, r := range cands {
		res := az.TunnelAllowed(p, r, from)
		results[i] = res
		c := &e.Candidates[i]
		if lvl, group := az.SourceIn(rights, r.Name); lvl >= auth.Read {
			c.Grant = group
		}
		ok := res == "" && !disabled
		c.Allowed, c.Result = &ok, res
		c.Reason = candidateLine(p, rights, r, c.Grant, from, res)
		if disabled {
			c.Reason += "; but " + as + " is disabled"
		}
	}

	allowed, result, deniedClient := verdict(cands, results)
	switch {
	case disabled:
		// Authenticate refuses the tokens of a disabled account before any
		// grant is read (§6.2, auth_failed).
		e.Verdict, e.Result = "refused", "auth_failed"
		e.Reason = "refused (auth_failed): " + as + " is disabled: the listener refuses its tokens (407)"
	case result == "":
		e.Verdict, e.Repo = "allowed", allowed.Name
		e.Reason = "allowed, through " + allowed.Name + " (the first allowed candidate in name order)"
		if p.Kind == auth.KindUser || p.Kind == auth.KindServiceAccount {
			var names []string
			for i, r := range cands {
				if results[i] == "" {
					names = append(names, r.Name)
				}
			}
			e.Note = "a token of " + as + " whose repos include none of " + strings.Join(names, ", ") +
				" is still refused (denied_actor)"
		}
	case !from.IsValid() && hasResult(results, "denied_client"):
		// The listener decides with the TCP peer's address, which the check
		// does not have: a repo that sets clients could still allow it.
		e.Verdict = "undecided"
		e.Reason = "undecided: the answer depends on the client's address: pass --from"
	default:
		e.Verdict, e.Result = "refused", result
		switch result {
		case "auth_required":
			e.Reason = "refused (auth_required, 407): a CONNECT without credentials opens none of these repos"
		case "denied_client":
			e.Reason = "refused (denied_client): " + e.From + " is not in the clients of " + deniedClient.Name
		default:
			e.Reason = "refused (denied_actor): " + as + " may not open tunnels to " + target
		}
	}
	return e, nil
}

// candidateLine says why TunnelAllowed answered res for p on r, naming the
// rule when one is what refused: root never opens a tunnel, §18.3 for a
// grant of the anonymous group on a repo without clients, and a '*' grant
// never covers a tunnel repo.
func candidateLine(p auth.Principal, rights auth.Rights, r *config.Repo, grant string, from netip.Addr, res string) string {
	switch res {
	case "":
		return "allowed: read granted by group " + grant + "; " + clientsLine(r, from)
	case "denied_client":
		return "read granted by group " + grant + ", but " + clientsLine(r, from)
	}
	switch {
	case p.Kind == auth.KindRoot:
		return "root never opens a tunnel (ruling 10): it holds every right, but no token"
	case !r.HasClients() && rights.NamedLevel(r.Name) >= auth.Read:
		return "the anonymous group's grant on " + r.Name + " counts for nobody: " + r.Name +
			" sets no clients (§6.3, §18.3)"
	case func() bool { l, _ := rights.Source(r.Name, false); return l >= auth.Read }():
		return "a '*' grant never covers a tunnel repo; grant " + r.Name + " by name"
	case p.Kind == auth.KindAnonymous:
		return "anonymous is not granted " + r.Name + ": credentials are required (407)"
	}
	return "no group of " + p.Name + " grants " + r.Name + " by name"
}

// clientsLine is what a repo's clients say of the address.
func clientsLine(r *config.Repo, from netip.Addr) string {
	switch {
	case !r.HasClients():
		return "it sets no clients: any address"
	case !from.IsValid():
		return "it sets clients (" + strings.Join(r.Clients, ", ") + "): pass --from to match an address"
	case r.ClientAllowed(from):
		return from.String() + " is in its clients (" + strings.Join(r.Clients, ", ") + ")"
	}
	return from.String() + " is not in its clients (" + strings.Join(r.Clients, ", ") + ")"
}

func hasResult(results []string, want string) bool {
	for _, r := range results {
		if r == want {
			return true
		}
	}
	return false
}

// Text is the explanation as `tunnel check` prints it: the question, one
// line per candidate, then the verdict.
func (e Explanation) Text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s:%d as %s", e.Host, e.Port, e.As)
	if e.From != "" {
		fmt.Fprintf(&b, " from %s", e.From)
	}
	b.WriteString("\n")
	for _, c := range e.Candidates {
		fmt.Fprintf(&b, "  %s: %s\n", c.Repo, c.Reason)
	}
	b.WriteString(e.Reason + "\n")
	if e.Note != "" {
		b.WriteString("note: " + e.Note + "\n")
	}
	return b.String()
}
