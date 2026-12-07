package tunnel

import (
	"testing"
	"time"
)

// Figures cover the last 24 hours (tunnel spec §9.4, §19.2): an hour that
// has aged out is gone, a refusal that chose no repo counts nowhere, and a
// refusal counts only when it is audited.
func TestTalliesWindow(t *testing.T) {
	now := time.Date(2026, 12, 7, 10, 30, 0, 0, time.UTC)
	t0 := now
	tl := NewTallies(func() time.Time { return now })
	tl.Opened("payments")
	tl.Observe(Record{Repo: "payments", Result: "tunnel", In: 10, Out: 20})
	now = t0.Add(time.Hour)
	tl.Opened("payments")
	tl.Observe(Record{Repo: "payments", Result: "tunnel", In: 1, Out: 2})
	tl.Observe(Record{Repo: "payments", Result: "denied_actor"})
	tl.Observe(Record{Repo: "payments", Result: "client_gone"})
	tl.Observe(Record{Repo: "payments", Result: "shutdown"})
	tl.Observe(Record{Result: "denied_host"})
	tl.Opened("other")
	tl.Observe(Record{Repo: "other", Result: "tunnel", In: 5})

	if got, want := tl.Figures("payments"), (Figures{Opened: 2, Refused: 1, In: 11, Out: 22}); got != want {
		t.Errorf("at t+1h: %+v, want %+v", got, want)
	}
	// Hours, not instants: the first record's hour has left at t+24h, the
	// second's at t+25h.
	now = t0.Add(24 * time.Hour)
	if got, want := tl.Figures("payments"), (Figures{Opened: 1, Refused: 1, In: 1, Out: 2}); got != want {
		t.Errorf("at t+24h: %+v, want %+v", got, want)
	}
	now = t0.Add(25 * time.Hour)
	tl.Opened("payments")
	tl.Observe(Record{Repo: "payments", Result: "tunnel", In: 7})
	if got, want := tl.Figures("payments"), (Figures{Opened: 1, In: 7}); got != want {
		t.Errorf("at t+25h: %+v, want %+v", got, want)
	}
	if got := tl.Figures("nobody"); got != (Figures{}) {
		t.Errorf("unknown repo: %+v", got)
	}
}

// "Opened" counts at admission and bytes when the tunnel ends, each in its
// own hour (tunnel spec §19.2): a tunnel still open is counted opened, and
// one opened 25 hours ago that ends now adds its bytes but not an opening.
func TestTalliesOpenedAtAdmission(t *testing.T) {
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	tl := NewTallies(func() time.Time { return now })
	tl.Opened("p") // the long tunnel opens
	now = now.Add(25 * time.Hour)
	tl.Opened("p") // a tunnel still open
	if got, want := tl.Figures("p"), (Figures{Opened: 1}); got != want {
		t.Errorf("one open: %+v, want %+v", got, want)
	}
	tl.Observe(Record{Repo: "p", Result: "tunnel", In: 3, Out: 4}) // the long one ends
	if got, want := tl.Figures("p"), (Figures{Opened: 1, In: 3, Out: 4}); got != want {
		t.Errorf("after the long one ended: %+v, want %+v", got, want)
	}
}

func TestTalliesCountEveryAuditedRefusal(t *testing.T) {
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	tl := NewTallies(func() time.Time { return now })
	for _, r := range []string{"auth_required", "auth_failed", "denied_actor", "denied_client", "denied_address", "dns_error", "dial_error", "limit", "auth_limited"} {
		tl.Observe(Record{Repo: "p", Result: r})
	}
	if got := tl.Figures("p").Refused; got != 9 {
		t.Errorf("refused %d, want 9", got)
	}
}
