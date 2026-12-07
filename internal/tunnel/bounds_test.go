package tunnel

import (
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestBoundsPerClient(t *testing.T) {
	b := NewBounds(10, 2)
	a1 := netip.MustParseAddr("10.0.0.1")
	a2 := netip.MustParseAddr("10.0.0.2")
	r1, ok := b.Admit(a1)
	if !ok {
		t.Fatal("first refused")
	}
	if _, ok := b.Admit(a1); !ok {
		t.Fatal("second refused")
	}
	if _, ok := b.Admit(a1); ok {
		t.Fatal("third admitted")
	}
	if _, ok := b.Admit(a2); !ok {
		t.Fatal("other client refused")
	}
	r1()
	r1() // idempotent: must not free a second slot
	if _, ok := b.Admit(a1); !ok {
		t.Fatal("not admitted after release")
	}
	if _, ok := b.Admit(a1); ok {
		t.Fatal("double release freed two slots")
	}
}

func TestBoundsInstance(t *testing.T) {
	b := NewBounds(3, 3)
	for _, s := range []string{"10.0.0.1", "10.0.0.2", "10.0.0.3"} {
		if _, ok := b.Admit(netip.MustParseAddr(s)); !ok {
			t.Fatalf("%s refused", s)
		}
	}
	if _, ok := b.Admit(netip.MustParseAddr("10.0.0.4")); ok {
		t.Fatal("fourth admitted")
	}
}

func TestBoundsConcurrent(t *testing.T) {
	b := NewBounds(1000, 50)
	a := netip.MustParseAddr("10.0.0.1")
	var ok atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < 200; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, k := b.Admit(a); k {
				ok.Add(1)
			}
		}()
	}
	wg.Wait()
	if ok.Load() != 50 {
		t.Fatalf("%d admitted, want 50", ok.Load())
	}
}

func TestBoundsList(t *testing.T) {
	b := NewBounds(10, 10)
	c1, c2 := &Counters{}, &Counters{}
	now := time.Now()
	u2 := b.Track(&Open{Repo: "orders", Host: "b", Since: now.Add(time.Second), Counters: c2})
	u1 := b.Track(&Open{Repo: "payments", Host: "a", Since: now, Counters: c1})
	l := b.List()
	if len(l) != 2 || l[0].Host != "a" || l[1].Host != "b" {
		t.Fatalf("list = %+v", l)
	}
	if l[0].ID == 0 || l[0].ID == l[1].ID {
		t.Fatalf("ids not unique and non-zero: %d %d", l[0].ID, l[1].ID)
	}
	c1.In.Add(7)
	if b.List()[0].Counters.In.Load() != 7 {
		t.Fatal("counters are not live")
	}
	if b.Count("payments") != 1 || b.Count("none") != 0 {
		t.Fatal("count wrong")
	}
	u1()
	u1()
	if b.Count("payments") != 0 || len(b.List()) != 1 {
		t.Fatal("not gone after untrack")
	}
	u2()
	if len(b.List()) != 0 {
		t.Fatal("not empty")
	}
}
