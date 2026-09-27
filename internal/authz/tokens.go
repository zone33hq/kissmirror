package authz

import (
	"context"
	"fmt"
	"time"

	"github.com/jonhicks/kissmirror/internal/audit"
	"github.com/jonhicks/kissmirror/internal/auth"
)

// Tokens (spec §4.3): every user creates, lists and revokes their own; an
// admin any, service accounts' included. A token never manages tokens.

const day = 24 * time.Hour

// TokenSpec is what a new token is: its name (free text), whether it is
// read-only, how long it lives (0 is auth.token_default_days), and its repos
// scope (hosted spec §7.2; none is every repo of its owner).
type TokenSpec struct {
	Name     string
	ReadOnly bool
	TTL      time.Duration
	Repos    []string
}

// CreateToken makes a token for owner and returns its secret, which exists
// nowhere else: the store keeps its hash, the record its public id. A TTL of
// 0 is auth.token_default_days; more than auth.token_max_days is refused,
// since expiry is mandatory. The repos are sorted and deduplicated
// (auth.TokenRepos); one that is not configured is kept, dormant, like a
// group's grant (auth spec §4.2), and Dormant tells the caller which. The
// Token returned has no hash: nothing outside the store needs it.
func (s *Service) CreateToken(ctx context.Context, c Caller, owner string, spec TokenSpec) (string, auth.Token, error) {
	name, readOnly, ttl := spec.Name, spec.ReadOnly, spec.TTL
	s.mu.Lock()
	defer s.mu.Unlock()
	snap := s.store.Snapshot()
	o := op{action: audit.ActionTokenCreate, target: userTarget(owner)}
	if _, ok := snap.ServiceAccount(owner); ok {
		o.target = saTarget(owner)
	}
	if err := s.mayManageTokensOf(ctx, c, owner, o); err != nil {
		return "", auth.Token{}, err
	}
	p, ok := snap.PrincipalOf(owner)
	if !ok {
		return "", auth.Token{}, s.refuse(ctx, c, o.action, o.target, nil, notFound("there is no user or service account %q", owner))
	}
	if disabled(snap, p) {
		return "", auth.Token{}, s.refuse(ctx, c, o.action, o.target, nil, invalid("%s is disabled; enable it before giving it a token", owner))
	}
	defDays, maxDays := s.cfg.Auth.TokenDefaultDays, s.cfg.Auth.TokenMaxDays
	if defDays == 0 {
		defDays, maxDays = 90, 365
	}
	switch {
	case ttl == 0:
		ttl = time.Duration(defDays) * day
	case ttl < 0 || ttl > time.Duration(maxDays)*day:
		return "", auth.Token{}, s.refuse(ctx, c, o.action, o.target, nil, invalid("a token lives 1 to %d days (auth.token_max_days)", maxDays))
	}
	if !auth.ValidText(name, auth.MaxTokenName) {
		return "", auth.Token{}, s.refuse(ctx, c, o.action, o.target, nil,
			invalid("a token's name is at most %d characters, without control characters", auth.MaxTokenName))
	}
	repos, err := auth.TokenRepos(spec.Repos)
	if err != nil {
		return "", auth.Token{}, s.refuse(ctx, c, o.action, o.target, nil, storeError(err))
	}
	secret, id, hash, err := auth.NewToken(owner)
	if err != nil {
		return "", auth.Token{}, err
	}
	if _, taken := snap.Token(id); taken {
		// Two tokens whose sha256 share 48 bits: a new one is cheaper than
		// a rule.
		if secret, id, hash, err = auth.NewToken(owner); err != nil {
			return "", auth.Token{}, err
		}
	}
	now := s.now().UTC()
	tok := auth.Token{ID: id, Hash: hash, Owner: owner, Name: name, ReadOnly: readOnly, Repos: repos,
		CreatedAt: now, CreatedBy: c.Principal.Name, ExpiresAt: now.Add(ttl)}
	o.target += "/token:" + id
	o.detail = map[string]any{"name": name, "read_only": readOnly, "expires": tok.ExpiresAt.Format(time.DateOnly)}
	if repos != nil {
		// The scope is part of what was granted (hosted spec §7.2).
		o.detail["repos"] = repos
	}
	o.change.PutTokens = []auth.Token{tok}
	if err := s.apply(ctx, c, o); err != nil {
		return "", auth.Token{}, err
	}
	tok.Hash = ""
	return secret, tok, nil
}

// Dormant lists the repos of names that the configuration does not
// have, in their order: a token scope's or a grant's dormant repos, which a
// page or the CLI shows as such (auth spec §4.2).
func (s *Service) Dormant(names []string) []string {
	var out []string
	for _, n := range names {
		if n != auth.AllRepos && s.cfg.Repo(n) == nil {
			out = append(out, n)
		}
	}
	return out
}

// disabled reports whether a principal is disabled.
func disabled(snap *auth.Snapshot, p auth.Principal) bool {
	if u, ok := snap.User(p.Name); ok {
		return u.Disabled
	}
	a, _ := snap.ServiceAccount(p.Name)
	return a.Disabled
}

// mayManageTokensOf refuses a caller who is neither the owner, signed in,
// nor an admin; any caller holding a token; and a user whose password must
// change, for their own tokens too.
func (s *Service) mayManageTokensOf(ctx context.Context, c Caller, owner string, o op) error {
	if self(c, owner) {
		if s.mustChange(c) {
			return s.refuse(ctx, c, o.action, o.target, nil, forbidden("change your password first"))
		}
		return nil
	}
	return s.requireAdmin(ctx, c, o.action, o.target)
}

// RevokeToken revokes a token: the owner's own, or any for an admin. A token
// already revoked is left as it is, and nothing is recorded.
func (s *Service) RevokeToken(ctx context.Context, c Caller, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	snap := s.store.Snapshot()
	tok, ok := snap.Token(id)
	o := op{action: audit.ActionTokenRevoke, target: "token:" + id}
	if !ok {
		// Whether an id exists is for those who may revoke something.
		if !self(c, c.Principal.Name) {
			if err := s.requireAdmin(ctx, c, o.action, o.target); err != nil {
				return err
			}
		}
		return s.refuse(ctx, c, o.action, o.target, nil, notFound("there is no token %q", id))
	}
	o.target = tokenTarget(snap, tok)
	if err := s.mayManageTokensOf(ctx, c, tok.Owner, o); err != nil {
		return err
	}
	if !tok.RevokedAt.IsZero() {
		return nil
	}
	// tok is the snapshot's copy: a last use flushed since is kept by the
	// store, which never takes a token's last use back.
	tok.RevokedAt, tok.RevokedBy = s.now().UTC(), c.Principal.Name
	o.change.PutTokens = []auth.Token{tok}
	o.removes = true
	return s.apply(ctx, c, o)
}

// The filters of the Tokens page (spec §7.2) beside the states of
// auth.Token.State: FilterUnused is a live token not used for 30 days.
const (
	FilterUnused = "unused"
	unusedFor    = 30 * day
)

// TokenFilter selects tokens: an owner ("" for every one an admin may see,
// or the caller's own), and a state (auth.TokenActive, TokenExpiring,
// TokenExpired, TokenRevoked, FilterUnused; "" for all).
type TokenFilter struct {
	Owner string
	State string
}

// ListTokens lists tokens without their hashes, sorted by owner then newest
// first. A user sees their own; an admin sees any.
func (s *Service) ListTokens(c Caller, f TokenFilter) ([]auth.Token, error) {
	admin := s.Rights(c.Principal).Admin()
	switch {
	case admin:
	case c.Principal.Kind != auth.KindUser:
		return nil, forbidden("only a user or an admin lists tokens")
	case f.Owner == "":
		f.Owner = c.Principal.Name
	case f.Owner != c.Principal.Name:
		return nil, forbidden("%s may list only their own tokens", c.Principal.Name)
	}
	switch f.State {
	case "", auth.TokenActive, auth.TokenExpiring, auth.TokenExpired, auth.TokenRevoked, FilterUnused:
	default:
		return nil, invalid("%q is not a token filter (active, expiring, expired, revoked, unused)", f.State)
	}
	now := s.now()
	out := []auth.Token{}
	for _, t := range s.store.Snapshot().Tokens() {
		if f.Owner != "" && t.Owner != f.Owner || !matchState(t, f.State, now) {
			continue
		}
		t.Hash = ""
		out = append(out, t)
	}
	return out, nil
}

func matchState(t auth.Token, state string, now time.Time) bool {
	switch state {
	case "":
		return true
	case FilterUnused:
		st := t.State(now)
		if st == auth.TokenRevoked || st == auth.TokenExpired {
			return false
		}
		last := t.LastUsedAt
		if last.IsZero() {
			last = t.CreatedAt
		}
		return now.Sub(last) >= unusedFor
	}
	return t.State(now) == state
}

// expiryWarning is how close to its expiry a token raises the dashboard's
// event (spec §4.3).
const expiryWarning = 7 * day

// ExpireTokens is the workers' pass: it writes token.expire once for each
// token that has crossed its expiry since the last pass (the record carries
// the mark, so a restart does not repeat it), and returns the live tokens
// that expire within seven days, without hashes, for the dashboard's events.
// A token whose record cannot be written is left for the next pass.
func (s *Service) ExpireTokens(ctx context.Context) ([]auth.Token, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sys := Caller{Principal: auth.System, Via: audit.ViaSystem}
	now := s.now()
	var soon []auth.Token
	var firstErr error
	for _, t := range s.store.Snapshot().Tokens() {
		switch t.State(now) {
		case auth.TokenExpired:
			if t.ExpiryAudited {
				continue
			}
			snap := s.store.Snapshot()
			marked := t
			marked.ExpiryAudited = true
			o := op{action: audit.ActionTokenExpire, target: tokenTarget(snap, t),
				detail: map[string]any{"expired": t.ExpiresAt.UTC().Format(time.RFC3339)}, change: auth.Change{PutTokens: []auth.Token{marked}}}
			if err := s.apply(ctx, sys, o); err != nil && firstErr == nil {
				firstErr = fmt.Errorf("authz: token %s: %w", t.ID, err)
			}
		case auth.TokenActive, auth.TokenExpiring:
			if t.ExpiresAt.Sub(now) <= expiryWarning {
				t.Hash = ""
				soon = append(soon, t)
			}
		}
	}
	return soon, firstErr
}
