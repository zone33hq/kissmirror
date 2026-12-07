package tunnel

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/authz"
	"github.com/zone33hq/kissmirror/internal/config"
)

// checkWorld is a real authz.Service over a configuration of four tunnel
// repos, so that Explain and Decide are compared on the decision point
// itself rather than on a table that could agree with either:
//
//   - payments (api.stripe.com), granted by name to the pay group;
//   - b-pay (api.stripe.com too), granted to nobody: a second candidate;
//   - object-storage (s3.example.com), clients 10.1.0.0/16, granted to pay
//     and to the anonymous group;
//   - dead (dead.example.com), no clients, granted to the anonymous group
//     only: a grant that counts for nobody (§18.3).
//
// Service accounts: ci reads '*', pay is in pay, idle is in no group, gone
// is in pay but disabled. tokens holds a secret for each, made before gone
// was disabled.
type checkWorld struct {
	cfg    *config.Config
	az     *authz.Service
	tokens map[string]string
}

func newCheckWorld(t *testing.T) *checkWorld {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "kissmirror.yaml")
	const y = `data: /d
tunnel: { listen: "127.0.0.1:3128" }
repos:
  payments: { format: tunnel, hosts: ["api.stripe.com"] }
  b-pay: { format: tunnel, hosts: ["api.stripe.com"] }
  object-storage: { format: tunnel, hosts: ["s3.example.com"], clients: ["10.1.0.0/16"] }
  dead: { format: tunnel, hosts: ["dead.example.com"] }
`
	if err := os.WriteFile(path, []byte(y), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(config.Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	store, err := auth.OpenFileStore(filepath.Join(dir, "auth"), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	log, err := audit.Open(filepath.Join(dir, "audit"), audit.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { log.Close() })
	az := authz.New(authz.Options{Store: store, Audit: log, Config: cfg, PasswordIterations: 1})
	ctx := context.Background()
	if err := az.Bootstrap(ctx); err != nil {
		t.Fatal(err)
	}
	root := authz.Caller{Principal: auth.Root, Via: audit.ViaCLI}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(az.CreateGroup(ctx, root, "ci", ""))
	must(az.Grant(ctx, root, "ci", auth.AllRepos, auth.Read))
	must(az.CreateGroup(ctx, root, "pay", ""))
	must(az.Grant(ctx, root, "pay", "payments", auth.Read))
	must(az.Grant(ctx, root, "pay", "object-storage", auth.Read))
	must(az.Grant(ctx, root, auth.AnonymousGroup, "object-storage", auth.Read))
	must(az.Grant(ctx, root, auth.AnonymousGroup, "dead", auth.Read))
	w := &checkWorld{cfg: cfg, az: az, tokens: map[string]string{}}
	for name, groups := range map[string][]string{"ci": {"ci"}, "pay": {"pay"}, "idle": nil, "gone": {"pay"}} {
		must(az.CreateServiceAccount(ctx, root, name, "", "", groups))
		secret, _, err := az.CreateToken(ctx, root, name, authz.TokenSpec{Name: "t"})
		must(err)
		w.tokens[name] = secret
	}
	must(az.DisableServiceAccount(ctx, root, "gone"))
	return w
}

func (w *checkWorld) explain(t *testing.T, hostport, as, from string) Explanation {
	t.Helper()
	var a netip.Addr
	if from != "" {
		a = netip.MustParseAddr(from)
	}
	e, err := Explain(w.cfg, w.az, hostport, as, a)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func candidate(t *testing.T, e Explanation, repo string) CandidateDoc {
	t.Helper()
	for _, c := range e.Candidates {
		if c.Repo == repo {
			return c
		}
	}
	t.Fatalf("no candidate %s in %+v", repo, e.Candidates)
	return CandidateDoc{}
}

func isFalse(b *bool) bool { return b != nil && !*b }
func isTrue(b *bool) bool  { return b != nil && *b }

func TestExplainNoCandidate(t *testing.T) {
	w := newCheckWorld(t)
	e := w.explain(t, "evil.test", "ci", "")
	if e.Verdict != "refused" || e.Result != "denied_host" || len(e.Candidates) != 0 {
		t.Fatalf("%+v", e)
	}
	if e.Host != "evil.test" || e.Port != 443 {
		t.Fatalf("%s:%d", e.Host, e.Port)
	}
	if !strings.Contains(e.Text(), "evil.test:443 is not in any tunnel repo") {
		t.Fatal(e.Text())
	}
}

func TestExplainGrantMissing(t *testing.T) {
	w := newCheckWorld(t)
	e := w.explain(t, "api.stripe.com", "ci", "")
	c := candidate(t, e, "payments")
	if c.Grant != "" || !isFalse(c.Allowed) || e.Result != "denied_actor" || e.Verdict != "refused" || !e.GrantsConsulted {
		t.Fatalf("%+v %+v", c, e)
	}
	if txt := e.Text(); !strings.Contains(txt, "a '*' grant never covers a tunnel repo; grant payments by name") {
		t.Fatal(txt)
	}
	// Candidates in name order, as §6.1 rule 4 takes them.
	if e.Candidates[0].Repo != "b-pay" || e.Candidates[1].Repo != "payments" {
		t.Fatalf("%+v", e.Candidates)
	}
}

func TestExplainAllowed(t *testing.T) {
	w := newCheckWorld(t)
	e := w.explain(t, "api.stripe.com:443", "pay", "192.0.2.1")
	c := candidate(t, e, "payments")
	if c.Grant != "pay" || !isTrue(c.Allowed) || e.Verdict != "allowed" || e.Result != "" || e.Repo != "payments" {
		t.Fatalf("%+v %+v", c, e)
	}
	if txt := e.Text(); !strings.Contains(txt, "allowed, through payments") {
		t.Fatal(txt)
	}
	// The check answers for the account; a token of it scoped away from
	// every allowed candidate is still refused, and the note says so.
	const note = "a token of pay whose repos include none of payments is still refused (denied_actor)"
	if e.Note != note || !strings.Contains(e.Text(), "note: "+note) {
		t.Fatalf("note %q\n%s", e.Note, e.Text())
	}
	root := authz.Caller{Principal: auth.Root, Via: audit.ViaCLI}
	scoped, _, err := w.az.CreateToken(context.Background(), root, "pay", authz.TokenSpec{Name: "s", Repos: []string{"object-storage"}})
	if err != nil {
		t.Fatal(err)
	}
	d := Decide(context.Background(), w.cfg, w.az, Request{Host: "api.stripe.com", Port: 443,
		ProxyAuthorization: []string{"Bearer " + scoped}, Client: netip.MustParseAddr("192.0.2.1")})
	if d.Result != "denied_actor" {
		t.Fatalf("the scoped token: %q", d.Result)
	}
	// Nothing to note for anonymous, which sends no token, nor for a refusal.
	if e := w.explain(t, "s3.example.com", "", "10.1.2.3"); e.Verdict != "allowed" || e.Note != "" {
		t.Fatalf("%+v", e)
	}
	if e := w.explain(t, "api.stripe.com", "ci", ""); e.Note != "" {
		t.Fatalf("%+v", e)
	}
}

func TestExplainClients(t *testing.T) {
	w := newCheckWorld(t)
	e := w.explain(t, "s3.example.com", "pay", "10.9.9.9")
	c := candidate(t, e, "object-storage")
	if !isFalse(c.ClientMatch) || c.Grant == "" || e.Result != "denied_client" || len(c.Clients) != 1 {
		t.Fatalf("%+v %+v", c, e)
	}
	if txt := e.Text(); !strings.Contains(txt, "10.9.9.9 is not in its clients (10.1.0.0/16)") {
		t.Fatal(txt)
	}
	e = w.explain(t, "s3.example.com", "pay", "10.1.2.3")
	if c := candidate(t, e, "object-storage"); !isTrue(c.ClientMatch) || e.Verdict != "allowed" {
		t.Fatalf("%+v %+v", c, e)
	}
}

// Without --from, a repo that sets clients cannot be decided: the address
// is the TCP peer's, which the check does not have.
func TestExplainNoFrom(t *testing.T) {
	w := newCheckWorld(t)
	e := w.explain(t, "s3.example.com", "pay", "")
	if c := candidate(t, e, "object-storage"); c.ClientMatch != nil || e.Verdict != "undecided" {
		t.Fatalf("%+v %+v", c, e)
	}
	if !strings.Contains(e.Text(), "pass --from") {
		t.Fatal(e.Text())
	}
}

// §18.3: anonymous's grant on a repo without clients counts for nobody, and
// the line names that rule rather than "no grant".
func TestExplainAnonymousGrantWithoutClients(t *testing.T) {
	w := newCheckWorld(t)
	e := w.explain(t, "dead.example.com", "idle", "192.0.2.1")
	if e.Result != "denied_actor" {
		t.Fatalf("%+v", e)
	}
	if txt := e.Text(); !strings.Contains(txt, "the anonymous group's grant on dead counts for nobody: dead sets no clients") {
		t.Fatal(txt)
	}
	e = w.explain(t, "dead.example.com", "", "192.0.2.1")
	if e.Result != "auth_required" || !strings.Contains(e.Text(), "counts for nobody") {
		t.Fatalf("%+v\n%s", e, e.Text())
	}
}

// Ruling 10: root holds every right and still opens no tunnel.
func TestExplainRoot(t *testing.T) {
	w := newCheckWorld(t)
	e := w.explain(t, "api.stripe.com", "root", "")
	if e.Result != "denied_actor" || !strings.Contains(e.Text(), "root never opens a tunnel") {
		t.Fatalf("%+v\n%s", e, e.Text())
	}
}

func TestExplainDisabled(t *testing.T) {
	w := newCheckWorld(t)
	e := w.explain(t, "api.stripe.com", "gone", "")
	if e.Result != "auth_failed" || e.Verdict != "refused" || !strings.Contains(e.Text(), "gone is disabled") {
		t.Fatalf("%+v\n%s", e, e.Text())
	}
}

func TestExplainOffline(t *testing.T) {
	w := newCheckWorld(t)
	e, err := Explain(w.cfg, nil, "s3.example.com", "pay", netip.MustParseAddr("10.9.9.9"))
	if err != nil {
		t.Fatal(err)
	}
	c := candidate(t, e, "object-storage")
	if e.GrantsConsulted || c.Allowed != nil || !isFalse(c.ClientMatch) || e.Verdict != "undecided" {
		t.Fatalf("%+v %+v", c, e)
	}
	if !strings.Contains(e.Text(), "the admin socket is unreachable: grants were not consulted") {
		t.Fatal(e.Text())
	}
	// A host in no repo is refused whatever the grants say.
	e, err = Explain(w.cfg, nil, "evil.test", "", netip.Addr{})
	if err != nil || e.Result != "denied_host" || e.Verdict != "refused" {
		t.Fatalf("%+v %v", e, err)
	}
}

func TestExplainUnknownPrincipal(t *testing.T) {
	w := newCheckWorld(t)
	_, err := Explain(w.cfg, w.az, "api.stripe.com", "nobody", netip.Addr{})
	var ce *CheckError
	if !errors.As(err, &ce) || err.Error() != `no user or service account named "nobody"` {
		t.Fatalf("%T %v", err, err)
	}
	// What is not a name is refused as one, quoted, online and offline, so
	// that no input reaches a line as written.
	for _, az := range []CheckAuthorizer{w.az, nil} {
		_, err = Explain(w.cfg, az, "api.stripe.com", "a\nb", netip.Addr{})
		if !errors.As(err, &ce) || err.Error() != `no user or service account named "a\nb"` {
			t.Fatalf("%v: %T %v", az != nil, err, err)
		}
	}
	// A token id is not a name: the check takes accounts, as the listener
	// takes a token's owner.
	id := auth.TokenID(w.tokens["ci"])
	_, err = Explain(w.cfg, w.az, "api.stripe.com", id, netip.Addr{})
	if !errors.As(err, &ce) || !strings.Contains(err.Error(), "is a token id") {
		t.Fatalf("%T %v", err, err)
	}
	for _, bad := range []string{"*.stripe.com", "10.0.0.1", "api.stripe.com:0", "a b"} {
		if _, err := Explain(w.cfg, w.az, bad, "", netip.Addr{}); !errors.As(err, &ce) {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

// TestExplainMatchesDecide pins the two to one rule set (§9.4, §19.3): for
// every host, account and address of the table, Explain's Result is the one
// Decide gives the account's token from that address, on the same
// authz.Service.
func TestExplainMatchesDecide(t *testing.T) {
	w := newCheckWorld(t)
	hosts := []string{"api.stripe.com", "s3.example.com", "dead.example.com", "evil.test"}
	accounts := []string{"", "ci", "pay", "idle", "gone"}
	froms := []string{"10.1.2.3", "10.9.9.9", "192.0.2.1"}
	for _, h := range hosts {
		for _, as := range accounts {
			for _, from := range froms {
				var hdr []string
				if as != "" {
					hdr = []string{"Bearer " + w.tokens[as]}
				}
				d := Decide(context.Background(), w.cfg, w.az, Request{
					Host: h, Port: 443, ProxyAuthorization: hdr, Client: netip.MustParseAddr(from)})
				e := w.explain(t, h, as, from)
				if e.Verdict == "undecided" || e.Result != d.Result {
					t.Errorf("%s as %q from %s: Explain %s %q, Decide %q", h, as, from, e.Verdict, e.Result, d.Result)
				}
				if d.Repo != nil && e.Repo != d.Repo.Name {
					t.Errorf("%s as %q from %s: Explain's repo %q, Decide's %q", h, as, from, e.Repo, d.Repo.Name)
				}
			}
		}
	}
}
