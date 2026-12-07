package adminui

import (
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"time"

	"github.com/zone33hq/kissmirror/internal/dashboard"
)

// The open-tunnel page (tunnel spec §8.4, §9.4): what `kissmirror tunnel ls`
// prints, for admins. A revoked token does not close a tunnel already open,
// so this is where an admin sees what still relays and for whom. The page
// exists once the instance has a tunnel listener, and is linked only then.

// pathTunnels is the page.
const pathTunnels = "/_admin/tunnels"

type tunnelRow struct {
	Repo, Target, Actor, Token, Client, Address, Age, In, Out string
	Anonymous                                                 bool
}

type tunnelsPage struct {
	Rows []tunnelRow
}

// hasTunnels reports whether this instance has a tunnel listener.
func (u *UI) hasTunnels() bool { return u.d.Tunnels != nil }

// tunnels is GET /_admin/tunnels.
func (u *UI) tunnels(w http.ResponseWriter, r *http.Request, v *visit) {
	if !u.hasTunnels() {
		u.fail(w, v, http.StatusNotFound, "Not found", "This instance has no tunnel listener.")
		return
	}
	open := u.d.Tunnels()
	// Oldest first, as `tunnel ls` lists them; the registry's order is not
	// relied on.
	sort.SliceStable(open, func(i, j int) bool {
		if !open[i].Since.Equal(open[j].Since) {
			return open[i].Since.Before(open[j].Since)
		}
		return open[i].ID < open[j].ID
	})
	now := u.now()
	p := tunnelsPage{Rows: make([]tunnelRow, 0, len(open))}
	for _, o := range open {
		row := tunnelRow{Repo: o.Repo, Target: o.Host + ":" + strconv.Itoa(o.Port), Actor: o.Actor, Token: o.Token,
			Client: o.Client.String(), Address: o.Addr.String(), Age: tunnelAge(now.Sub(o.Since)),
			Anonymous: o.Token == ""}
		var in, out int64
		if o.Counters != nil {
			in, out = o.Counters.In.Load(), o.Counters.Out.Load()
		}
		row.In, row.Out = dashboard.HumanBytes(in), dashboard.HumanBytes(out)
		p.Rows = append(p.Rows, row)
	}
	u.render(w, http.StatusOK, "tunnels", view{Title: "Tunnels", Nav: "tunnels", who: v, Page: p})
}

// tunnelAge is 5s, 3m20s or 1h2m, as `tunnel ls` writes it.
func tunnelAge(d time.Duration) string {
	sec := max(int64(d/time.Second), 0)
	switch {
	case sec < 60:
		return fmt.Sprintf("%ds", sec)
	case sec < 3600:
		return fmt.Sprintf("%dm%ds", sec/60, sec%60)
	}
	return fmt.Sprintf("%dh%dm", sec/3600, sec%3600/60)
}
