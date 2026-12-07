package authz

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/admin"
	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/config"
)

// withTunnel adds a tunnel repo to the harness's configuration. clients may
// be nil.
func withTunnel(t *testing.T, h *harness, name string, clients ...string) *config.Repo {
	t.Helper()
	r := &config.Repo{Name: name, Format: config.FormatTunnel}
	if err := r.SetTunnel([]string{name + ".example.com"}, clients); err != nil {
		t.Fatal(err)
	}
	h.cfg.Repos = append(h.cfg.Repos, r)
	return r
}

// grantTunnelGroups makes groups: ci reads '*', pay reads payments, admins
// delete '*' (the built-in one), and returns after creating the users.
func grantTunnelGroups(t *testing.T, h *harness) {
	t.Helper()
	must(t, h.s.CreateGroup(ctx, root, "ci", ""))
	must(t, h.s.Grant(ctx, root, "ci", auth.AllRepos, auth.Read))
	must(t, h.s.CreateGroup(ctx, root, "pay", ""))
	must(t, h.s.Grant(ctx, root, "pay", "payments", auth.Read))
	h.users(t, map[string][]string{"cia": {"ci"}, "paula": {"pay"}, "adam": {auth.AdminsGroup}, "nobody": nil})
}

func princ(name string) auth.Principal { return auth.Principal{Name: name, Kind: auth.KindUser} }

// A tunnel repo is routed through the named grant, so that every consumer of
// LevelIn inherits it: Allowed, the Access report, MCP, the dashboard.
func TestTunnelLevelRouting(t *testing.T) {
	h := newHarness(t)
	withTunnel(t, h, "payments")
	grantTunnelGroups(t, h)

	if !h.s.Tunnel("payments") || h.s.Tunnel("pypi") || h.s.Tunnel("nope") {
		t.Fatal("Tunnel")
	}
	rights := h.s.Rights(princ("cia"))
	if got := h.s.LevelIn(rights, "pypi"); got != auth.Read {
		t.Errorf("pypi: %v", got)
	}
	if got := h.s.LevelIn(rights, "payments"); got != auth.None {
		t.Errorf("payments through '*': %v", got)
	}
	if lvl, group := h.s.SourceIn(rights, "payments"); lvl != auth.None || group != "" {
		t.Errorf("source: %v %q", lvl, group)
	}
	if got := h.s.Level(princ("adam"), "payments"); got != auth.None {
		t.Errorf("admins' '*': %v", got)
	}
	if got := h.s.Level(princ("paula"), "payments"); got != auth.Read {
		t.Errorf("the named grant: %v", got)
	}
	if h.s.Allowed(auth.Root, "payments", auth.Read) {
		t.Error("root reaches a tunnel repo")
	}
	if !h.s.Allowed(auth.Root, "pypi", auth.Delete) {
		t.Error("root lost a proxy repo")
	}
	rep, err := h.s.Access(root, "cia")
	must(t, err)
	found := false
	for _, ra := range rep.Repos {
		if ra.Repo == "payments" {
			found = true
			if ra.Level != auth.None || ra.Group != "" {
				t.Errorf("access row: %+v", ra)
			}
		}
	}
	if !found {
		t.Error("the Access report does not list payments")
	}
}

func TestTunnelAllowed(t *testing.T) {
	h := newHarness(t)
	open := withTunnel(t, h, "payments")
	gated := withTunnel(t, h, "object-storage", "10.1.0.0/16")
	grantTunnelGroups(t, h)
	must(t, h.s.Grant(ctx, root, "pay", "object-storage", auth.Read))
	must(t, h.s.Grant(ctx, root, auth.AnonymousGroup, "object-storage", auth.Read))
	// A repo anonymous is granted though it sets no clients (a dead grant
	// for anonymous), and one nobody but pay is granted.
	dead := withTunnel(t, h, "dead")
	must(t, h.s.Grant(ctx, root, auth.AnonymousGroup, "dead", auth.Read))
	private := withTunnel(t, h, "private")
	must(t, h.s.Grant(ctx, root, "pay", "private", auth.Read))

	in, out := netip.MustParseAddr("10.1.2.3"), netip.MustParseAddr("192.0.2.9")
	cases := []struct {
		name string
		p    auth.Principal
		repo *config.Repo
		addr netip.Addr
		want string
	}{
		{"granted user, no clients", princ("paula"), open, out, ""},
		{"ungranted user", princ("nobody"), private, in, "denied_actor"},
		{"a grant of anonymous alone, repo without clients", princ("nobody"), dead, in, "denied_actor"},
		{"a user of another group on a dead anonymous grant", princ("paula"), dead, in, "denied_actor"},
		{"a '*' group is not a grant", princ("cia"), private, in, "denied_actor"},
		{"admins are not a grant", princ("adam"), private, in, "denied_actor"},
		{"root is not a principal of the listener", auth.Root, private, in, "denied_actor"},
		{"granted user, address outside clients", princ("paula"), gated, out, "denied_client"},
		{"granted user, address inside clients", princ("paula"), gated, in, ""},
		{"anonymous granted, repo without clients", auth.Anonymous, dead, in, "auth_required"},
		// Every user carries the anonymous group's grants, a named one
		// included, and the repo's clients still apply to them.
		{"user inheriting anonymous's grant, address in clients", princ("nobody"), gated, in, ""},
		{"user inheriting anonymous's grant, address outside", princ("nobody"), gated, out, "denied_client"},
		{"anonymous granted, address in clients", auth.Anonymous, gated, in, ""},
		{"anonymous granted, address outside", auth.Anonymous, gated, out, "denied_client"},
		{"anonymous not granted", auth.Anonymous, private, in, "auth_required"},
	}
	for _, tc := range cases {
		if got := h.s.TunnelAllowed(tc.p, tc.repo, tc.addr); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}

	// The token's limits hold.
	must(t, h.s.CreateServiceAccount(ctx, root, "gw", "", "", []string{"pay"}))
	for _, tc := range []struct {
		name string
		spec TokenSpec
		want string
	}{
		{"read-only token", TokenSpec{ReadOnly: true}, ""},
		{"token scoped to it", TokenSpec{Repos: []string{"payments"}}, ""},
		{"token scoped elsewhere", TokenSpec{Repos: []string{"pypi"}}, "denied_actor"},
	} {
		secret, _, err := h.s.CreateToken(ctx, root, "gw", tc.spec)
		must(t, err)
		p, err := h.s.Authenticate(ctx, "Bearer "+secret, "")
		must(t, err)
		if got := h.s.TunnelAllowed(p, open, in); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestAnonymousTunnelGrants(t *testing.T) {
	h := newHarness(t)
	withTunnel(t, h, "payments")
	withTunnel(t, h, "object-storage", "10.1.0.0/16")
	withTunnel(t, h, "ungranted")
	if got := h.s.AnonymousTunnelGrants(); len(got) != 0 {
		t.Fatalf("no grant: %v", got)
	}
	must(t, h.s.Grant(ctx, root, auth.AnonymousGroup, "payments", auth.Read))
	must(t, h.s.Grant(ctx, root, auth.AnonymousGroup, "object-storage", auth.Read))
	if got := h.s.AnonymousTunnelGrants(); !slices.Equal(got, []string{"payments"}) {
		t.Fatalf("got %v", got)
	}
}

func TestTunnelRefusedAggregates(t *testing.T) {
	h := newHarness(t)
	repo := withTunnel(t, h, "payments")
	c := Caller{Principal: auth.Principal{Name: "ci", Kind: auth.KindServiceAccount, TokenID: "3f9a0c21b7e4"}, Via: audit.ViaAPI, IP: "10.0.0.5"}
	for range 3 {
		h.s.TunnelRefused(c, repo, "payments.example.com", 443, "denied_client")
	}
	h.s.TunnelRefused(c, repo, "payments.example.com", 443, "denied_actor")
	recs := tunnelRecords(t, h)
	if len(recs) != 2 {
		t.Fatalf("one record per key at first: %+v", recs)
	}
	r := recs[0]
	checkRecord(t, r, "ci", audit.ActionTunnelRefused, "tunnel:payments.example.com:443", audit.ResultRefused)
	if r.Detail["result"] != "denied_client" || r.Detail["repo"] != "payments" || r.Detail["host"] != "payments.example.com:443" ||
		r.Detail["token"] != "3f9a0c21b7e4" || r.Count != 1 {
		t.Errorf("record: %+v", r)
	}
	if got := flushedCounts(t, h); !slices.Equal(got, []int{1, 1, 2}) {
		t.Errorf("counts after the minute: %v, want 1 1 2 (the three repeats are one first record and one aggregate of 2)", got)
	}
}

// What a client invents freely is never part of the grouping (tunnel spec
// §18.7): fifty invented names from one address in one minute are one
// denied_host key under the target "tunnel:", the first name in the detail;
// two names under one wildcard entry are one key, the entry's.
func TestTunnelRefusedGroupsInventedNames(t *testing.T) {
	h := newHarness(t)
	anon := Caller{Principal: auth.Anonymous, Via: audit.ViaAPI, IP: "10.0.0.9"}
	for i := range 50 {
		h.s.TunnelRefused(anon, nil, fmt.Sprintf("n%d.invented.test", i), 443, "denied_host")
	}
	recs := tunnelRecords(t, h)
	if len(recs) != 1 {
		t.Fatalf("records within the minute: %+v", recs)
	}
	checkRecord(t, recs[0], "anonymous", audit.ActionTunnelRefused, "tunnel:", audit.ResultRefused)
	if recs[0].Detail["host"] != "n0.invented.test:443" || recs[0].Detail["result"] != "denied_host" || recs[0].Detail["repo"] != nil {
		t.Errorf("record: %+v", recs[0])
	}
	if got := flushedCounts(t, h); !slices.Equal(got, []int{1, 49}) {
		t.Errorf("counts after the minute: %v, want 1 49", got)
	}

	h = newHarness(t)
	s3 := &config.Repo{Name: "s3", Format: config.FormatTunnel}
	must(t, s3.SetTunnel([]string{"api.example.com", "*.s3.example.com"}, nil))
	h.cfg.Repos = append(h.cfg.Repos, s3)
	c := Caller{Principal: princ("stranger"), Via: audit.ViaAPI, IP: "10.0.0.9"}
	h.s.TunnelRefused(c, s3, "a.s3.example.com", 443, "denied_actor")
	h.s.TunnelRefused(c, s3, "b.c.s3.example.com", 443, "denied_actor")
	recs = tunnelRecords(t, h)
	if len(recs) != 1 {
		t.Fatalf("records within the minute: %+v", recs)
	}
	checkRecord(t, recs[0], "stranger", audit.ActionTunnelRefused, "tunnel:*.s3.example.com:443", audit.ResultRefused)
	if recs[0].Detail["host"] != "a.s3.example.com:443" || recs[0].Detail["repo"] != "s3" {
		t.Errorf("record: %+v", recs[0])
	}
	if got := flushedCounts(t, h); !slices.Equal(got, []int{1, 1}) {
		t.Errorf("counts after the minute: %v, want 1 1", got)
	}
}

func tunnelRecords(t *testing.T, h *harness) []audit.Record {
	t.Helper()
	var out []audit.Record
	for _, r := range h.records(t) {
		if r.Action == audit.ActionTunnelRefused {
			out = append(out, r)
		}
	}
	return out
}

// flushedCounts ends the minute (the next minute's first write flushes the
// counts of the last one) and returns the count of every tunnel.refused
// record.
func flushedCounts(t *testing.T, h *harness) []int {
	t.Helper()
	h.clock.Add(time.Minute)
	must(t, h.log.Write(ctx, audit.Record{Actor: "system", ActorKind: "system", Via: audit.ViaSystem, Action: audit.ActionLogin, Result: audit.ResultOK}))
	var counts []int
	for _, r := range tunnelRecords(t, h) {
		counts = append(counts, r.Count)
	}
	return counts
}

func TestPurgeInvalidateTunnelRefused(t *testing.T) {
	h := newHarness(t)
	withTunnel(t, h, "payments")
	inner := &fakeAdmin{}
	rs := h.s.Admin(inner, root)
	want := "purge does not apply to tunnel repo payments: it holds no object"
	_, err := rs.Purge(ctx, admin.PurgeRequest{Repo: "payments", All: true})
	wantErr(t, err, admin.ErrInvalid)
	if !strings.Contains(err.Error(), want) {
		t.Errorf("purge: %v", err)
	}
	_, err = rs.Invalidate(ctx, admin.InvalidateRequest{Repo: "payments"})
	wantErr(t, err, admin.ErrInvalid)
	if !strings.Contains(err.Error(), "invalidate does not apply to tunnel repo payments: it holds no object") {
		t.Errorf("invalidate: %v", err)
	}
	if len(inner.calls) != 0 {
		t.Fatalf("calls: %v", inner.calls)
	}
	// An administrator reaches the refusal too, whom the named level leaves
	// with none; a caller without the admin right or the level does not.
	h.users(t, map[string][]string{"adam": {auth.AdminsGroup}, "alice": nil})
	_, err = h.s.Admin(inner, session("adam")).Purge(ctx, admin.PurgeRequest{Repo: "payments", All: true})
	wantErr(t, err, admin.ErrInvalid)
	_, err = h.s.Admin(inner, session("alice")).Purge(ctx, admin.PurgeRequest{Repo: "payments", All: true})
	wantErr(t, err, ErrForbidden)
}

// A grant of anonymous to a tunnel repo that sets no clients grants nothing
// to anyone, authenticated principals included, and every consumer of LevelIn
// agrees with the listener (tunnel spec §18.3). A principal's own grant
// on the repo still counts even when anonymous's would have won the tie.
func TestAnonymousGrantWithoutClientsGrantsNothing(t *testing.T) {
	h := newHarness(t)
	withTunnel(t, h, "dead")
	withTunnel(t, h, "gated", "10.1.0.0/16")
	grantTunnelGroups(t, h)
	must(t, h.s.Grant(ctx, root, auth.AnonymousGroup, "dead", auth.Read))
	must(t, h.s.Grant(ctx, root, auth.AnonymousGroup, "gated", auth.Read))
	must(t, h.s.Grant(ctx, root, "pay", "dead", auth.Read))
	for _, tc := range []struct {
		who, repo string
		want      auth.Level
	}{
		{"nobody", "dead", auth.None}, {"nobody", "gated", auth.Read},
		{"paula", "dead", auth.Read}, {"cia", "dead", auth.None},
	} {
		rights := h.s.Rights(princ(tc.who))
		lvl, group := h.s.SourceIn(rights, tc.repo)
		if got := h.s.LevelIn(rights, tc.repo); got != tc.want || lvl != tc.want {
			t.Errorf("%s on %s: %v / %v, want %v", tc.who, tc.repo, got, lvl, tc.want)
		}
		if tc.who == "paula" && group != "pay" {
			t.Errorf("paula's source: %q", group)
		}
		if tc.want == auth.None && group != "" {
			t.Errorf("%s on %s: source %q for no level", tc.who, tc.repo, group)
		}
	}
	if got := h.s.Level(auth.Anonymous, "dead"); got != auth.None {
		t.Errorf("anonymous on a repo without clients: %v", got)
	}
}

// '*' keeps the meaning it has for the hosted repos (tunnel spec §18.5): a
// tunnel repo holds no object, so it changes nothing a search or the Access
// report asks of "every repo". Only /_metrics, whose series name tunnel
// repos, asks more, in internal/server.
func TestAllReposLevelIgnoresTunnelRepos(t *testing.T) {
	h := newHarness(t)
	grantTunnelGroups(t, h)
	rights := h.s.Rights(princ("cia"))
	if got := h.s.LevelIn(rights, auth.AllRepos); got != auth.Read {
		t.Fatalf("no tunnel repo: %v", got)
	}
	withTunnel(t, h, "payments")
	withTunnel(t, h, "second")
	if got := h.s.LevelIn(rights, auth.AllRepos); got != auth.Read {
		t.Errorf("ci with tunnel repos: %v", got)
	}
	if lvl, _ := h.s.SourceIn(rights, auth.AllRepos); lvl != auth.Read {
		t.Errorf("source: %v", lvl)
	}
	if got := h.s.Level(auth.Root, auth.AllRepos); got != auth.Delete {
		t.Errorf("root: %v", got)
	}
	// The tunnel repos themselves are still reached by name only, which
	// ReadsEveryTunnelRepo asks for /_metrics.
	if got := h.s.LevelIn(rights, "payments"); got != auth.None {
		t.Errorf("ci on payments: %v", got)
	}
	if h.s.ReadsEveryTunnelRepo(rights) {
		t.Error("ci reads every tunnel repo")
	}
	h.users(t, map[string][]string{"both": {"ci", "pay"}})
	if h.s.ReadsEveryTunnelRepo(h.s.Rights(princ("both"))) {
		t.Error("one tunnel repo of two")
	}
	must(t, h.s.Grant(ctx, root, "pay", "second", auth.Read))
	if !h.s.ReadsEveryTunnelRepo(h.s.Rights(princ("both"))) {
		t.Error("every tunnel repo by name")
	}
}
