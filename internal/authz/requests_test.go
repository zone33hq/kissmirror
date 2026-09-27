package authz

import (
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/audit"
	"github.com/jonhicks/kissmirror/internal/auth"
)

// The first start's built-in groups are audited once, by system (ruling 13).
func TestBootstrapAuditsTheBuiltinGroups(t *testing.T) {
	h := newHarness(t)
	recs := h.records(t)
	if len(recs) != 2 {
		t.Fatalf("%d records", len(recs))
	}
	// In the order the store wrote them, anonymous first (final review).
	checkRecord(t, recs[0], "system", audit.ActionGroupCreate, "group:anonymous", audit.ResultOK)
	checkRecord(t, recs[1], "system", audit.ActionGroupCreate, "group:admins", audit.ResultOK)
	if recs[0].Via != audit.ViaSystem || recs[0].ActorKind != "system" {
		t.Fatalf("via %s, kind %s", recs[0].Via, recs[0].ActorKind)
	}
	// A second call writes nothing.
	must(t, h.s.Bootstrap(ctx))
	if n := len(h.records(t)); n != 2 {
		t.Fatalf("a second bootstrap: %d records", n)
	}
}

func basic(user, pw string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pw))
}

// Authenticate reads the two forms of spec §6.1: Basic with the token as the
// password (the user name ignored) and Bearer. No header is anonymous; a
// header that is there and wrong is invalid, never anonymous.
func TestAuthenticate(t *testing.T) {
	h := newHarness(t)
	h.users(t, map[string][]string{"alice": nil, "dave": nil})
	must(t, h.s.CreateServiceAccount(ctx, root, "ci", "runners", "", nil))
	secret, tok, err := h.s.CreateToken(ctx, root, "ci", TokenSpec{Name: "gitlab runners"})
	must(t, err)
	readOnly, _, err := h.s.CreateToken(ctx, session("alice"), "alice", TokenSpec{Name: "laptop", ReadOnly: true})
	must(t, err)
	daves, _, err := h.s.CreateToken(ctx, root, "dave", TokenSpec{Name: "x"})
	must(t, err)
	revoked, rtok, err := h.s.CreateToken(ctx, root, "ci", TokenSpec{Name: "old"})
	must(t, err)
	must(t, h.s.RevokeToken(ctx, root, rtok.ID))
	expiring, _, err := h.s.CreateToken(ctx, root, "ci", TokenSpec{Name: "short", TTL: 24 * time.Hour})
	must(t, err)
	must(t, h.s.DisableUser(ctx, root, "dave"))
	h.clock.Add(25 * time.Hour)

	p, err := h.s.Authenticate(ctx, "", "10.0.0.1")
	if err != nil || !reflect.DeepEqual(p, auth.Anonymous) {
		t.Fatalf("no header: %+v, %v", p, err)
	}
	for name, header := range map[string]string{
		"basic":            basic("token", secret),
		"basic, any user":  basic("whoever", secret),
		"bearer":           "Bearer " + secret,
		"scheme case":      "bearer " + secret,
		"extra spaces":     "Bearer   " + secret,
		"basic lower case": "basic " + base64.StdEncoding.EncodeToString([]byte("token:"+secret)),
	} {
		p, err := h.s.Authenticate(ctx, header, "10.0.0.1")
		if err != nil || p.Name != "ci" || p.Kind != auth.KindServiceAccount || p.TokenID != tok.ID || p.ReadOnly {
			t.Errorf("%s: %+v, %v", name, p, err)
		}
	}
	p, err = h.s.Authenticate(ctx, "Bearer "+readOnly, "10.0.0.1")
	if err != nil || p.Name != "alice" || !p.ReadOnly {
		t.Fatalf("read-only: %+v, %v", p, err)
	}

	failures := map[string]struct {
		header string
		cause  error
	}{
		"basic, empty":       {basic("token", ""), ErrMalformed},
		"basic, no colon":    {"Basic " + base64.StdEncoding.EncodeToString([]byte(secret)), ErrMalformed},
		"basic, not base64":  {"Basic !!!", ErrMalformed},
		"bearer, nothing":    {"Bearer", ErrMalformed},
		"bearer, empty":      {"Bearer ", ErrMalformed},
		"another scheme":     {"Digest " + secret, ErrMalformed},
		"oversized":          {"Bearer " + strings.Repeat("a", 9000), ErrMalformed},
		"unknown token":      {"Bearer km_ci_" + strings.Repeat("A", 43), auth.ErrInvalidToken},
		"expired":            {"Bearer " + expiring, auth.ErrTokenExpired},
		"revoked":            {"Bearer " + revoked, auth.ErrTokenRevoked},
		"disabled owner":     {"Bearer " + daves, auth.ErrOwnerDisabled},
		"a token in a token": {"Bearer Bearer " + secret, ErrMalformed},
	}
	// A well-formed header whose credential is not token-shaped, a Nexus
	// password or another tool's token, is ErrNotToken (auth spec §6.1 as
	// amended, final review): the server serves it as anonymous where
	// anonymous may. Anything that carries km_ was meant as a token, and a
	// header that does not parse is malformed: both stay 401.
	notTokens := map[string]string{
		"a user's password":     basic("alice", "alice-password-long"),
		"a Nexus password":      basic("deploy", "nexus-password"),
		"another tool's bearer": "Bearer npm_0123456789abcdef",
	}
	for name, header := range notTokens {
		failures[name] = struct {
			header string
			cause  error
		}{header, ErrNotToken}
	}
	for name, f := range failures {
		p, err := h.s.Authenticate(ctx, f.header, "10.0.0.1")
		if !errors.Is(err, ErrInvalidCredentials) || !errors.Is(err, f.cause) || !reflect.DeepEqual(p, auth.Anonymous) {
			t.Errorf("%s: %+v, %v", name, p, err)
		}
		if _, listed := notTokens[name]; !listed && errors.Is(err, ErrNotToken) {
			t.Errorf("%s: ErrNotToken, want a 401 whatever anonymous may do", name)
		}
	}
	// The public id of a token that failed is known, for the audit record.
	_, err = h.s.Authenticate(ctx, "Bearer "+revoked, "10.0.0.1")
	var ce *CredentialError
	if !errors.As(err, &ce) || ce.TokenID != rtok.ID {
		t.Fatalf("the failed token's id: %v", err)
	}

	// Each accepted token's last use is noted, and written by the flush.
	must(t, h.store.FlushTokenUses(ctx))
	got, _ := h.s.Snapshot().Token(tok.ID)
	if !got.LastUsedAt.Equal(h.clock.Now()) || got.LastUsedIP != "10.0.0.1" {
		t.Fatalf("last use: %v from %q", got.LastUsedAt, got.LastUsedIP)
	}
}

// Whatever the header, parsing never panics, and what it accepts is a token.
func FuzzParseAuthorization(f *testing.F) {
	for _, s := range []string{"", "Bearer x", "Basic dG9rZW46eA==", "Basic", "basic !!", "Bearer km_a_" + strings.Repeat("A", 43)} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, header string) {
		secret, err := parseAuthorization(header)
		if err != nil {
			return
		}
		if _, ok := auth.ParseToken(secret); !ok {
			t.Fatalf("accepted %q from %q", secret, header)
		}
	})
}

// Allowed and Rights answer from the current snapshot.
func TestAllowed(t *testing.T) {
	h := newHarness(t)
	must(t, h.s.CreateGroup(ctx, root, "dev", "developers"))
	must(t, h.s.Grant(ctx, root, "dev", "pypi", auth.Write))
	h.users(t, map[string][]string{"alice": {"dev"}})
	alice := session("alice").Principal
	cases := []struct {
		p    auth.Principal
		repo string
		lvl  auth.Level
		want bool
	}{
		{alice, "pypi", auth.Write, true},
		{alice, "pypi", auth.Delete, false},
		{alice, "npm", auth.Read, true},
		{auth.Anonymous, "npm", auth.Read, true},
		{auth.Anonymous, "npm", auth.Write, false},
		{auth.Root, "npm", auth.Delete, true},
	}
	for _, c := range cases {
		if got := h.s.Allowed(c.p, c.repo, c.lvl); got != c.want {
			t.Errorf("%s %s %s: %v", c.p.Name, c.lvl, c.repo, got)
		}
	}
	// Closing the anonymous group takes effect on the next check.
	must(t, h.s.RevokeGrant(ctx, root, auth.AnonymousGroup, auth.AllRepos))
	if h.s.Allowed(auth.Anonymous, "npm", auth.Read) || h.s.Allowed(alice, "npm", auth.Read) {
		t.Fatal("anonymous still reads")
	}
}

// Refusals and failed credentials go to the aggregated records of spec §8.3.
func TestRefusedAndAuthFailed(t *testing.T) {
	h := newHarness(t)
	h.users(t, map[string][]string{"alice": nil})
	_, tok, err := h.s.CreateToken(ctx, session("alice"), "alice", TokenSpec{Name: "t"})
	must(t, err)
	c := Caller{Principal: auth.Principal{Name: "alice", Kind: auth.KindUser, TokenID: tok.ID}, Via: audit.ViaAPI, IP: "10.0.0.5"}
	before := len(h.records(t))
	for range 5 {
		h.s.Refused(c, "pypi", auth.Delete)
	}
	_, ferr := h.s.Authenticate(ctx, "Bearer km_alice_"+strings.Repeat("B", 43), "10.0.0.6")
	anon := Caller{Principal: auth.Anonymous, Via: audit.ViaAPI, IP: "10.0.0.6"}
	for range 3 {
		h.s.AuthFailed(anon, "npm", ferr)
	}
	recs := h.records(t)[before:]
	if len(recs) != 2 {
		t.Fatalf("%d records: %+v", len(recs), recs)
	}
	checkRecord(t, recs[0], "alice", audit.ActionAuthRefused, "repo:pypi", audit.ResultRefused)
	if recs[0].Count != 1 || recs[0].Detail["level"] != "delete" || recs[0].Detail["token"] != tok.ID || recs[0].IP != "10.0.0.5" {
		t.Fatalf("refused: %+v", recs[0])
	}
	checkRecord(t, recs[1], "anonymous", audit.ActionAuthFailed, "repo:npm", audit.ResultFailed)
	if recs[1].Detail["reason"] != "invalid token" || recs[1].Detail["token"] != auth.TokenID("km_alice_"+strings.Repeat("B", 43)) {
		t.Fatalf("failed: %+v", recs[1])
	}
	// Tokens that do not exist are one key whatever their ids (fix wave
	// I3): a client inventing them writes no line per attempt. A token that
	// exists, revoked here, keeps its id in the key.
	for i := range 4 {
		_, err := h.s.Authenticate(ctx, fmt.Sprintf("Bearer km_alice_%043d", i), "10.0.0.6")
		h.s.AuthFailed(anon, "npm", err)
	}
	_, err = h.s.Authenticate(ctx, "Basic "+base64.StdEncoding.EncodeToString([]byte("token:a-password")), "10.0.0.6")
	h.s.AuthFailed(anon, "npm", err)
	if recs := h.records(t)[before:]; len(recs) != 3 || recs[2].Detail["reason"] != "malformed" {
		t.Fatalf("four more invented tokens and a password: %+v", recs)
	}
	secret, tok2, err := h.s.CreateToken(ctx, root, "alice", TokenSpec{Name: "revoked"})
	must(t, err)
	must(t, h.s.RevokeToken(ctx, root, tok2.ID))
	before = len(h.records(t))
	for range 2 {
		_, err := h.s.Authenticate(ctx, "Bearer "+secret, "10.0.0.6")
		h.s.AuthFailed(anon, "npm", err)
	}
	if recs := h.records(t)[before:]; len(recs) != 1 || recs[0].Detail["token"] != tok2.ID || recs[0].Detail["reason"] != "token revoked" {
		t.Fatalf("a revoked token: %+v", recs)
	}
	// The minute's rest is written when it ends.
	h.clock.Add(time.Minute)
	h.log.Close()
	var counts = map[string]int{}
	for _, r := range h.records(t) {
		if r.Action == audit.ActionAuthFailed || r.Action == audit.ActionAuthRefused {
			counts[r.Action+" "+fmt.Sprint(r.Detail["reason"])] += r.Count
		}
	}
	want := map[string]int{"auth.refused <nil>": 5, "auth.failed invalid token": 3 + 4, "auth.failed malformed": 1, "auth.failed token revoked": 2}
	if !maps.Equal(counts, want) {
		t.Fatalf("after the minute: %v, want %v", counts, want)
	}
}

// The caller travels in the context, from the server to the UI and MCP.
func TestCallerInContext(t *testing.T) {
	if _, ok := CallerFrom(ctx); ok {
		t.Fatal("a caller in an empty context")
	}
	c := session("alice")
	got, ok := CallerFrom(WithCaller(ctx, c))
	if !ok || !reflect.DeepEqual(got, c) {
		t.Fatalf("%+v, %v", got, ok)
	}
}
