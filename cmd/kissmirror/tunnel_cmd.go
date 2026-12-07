package main

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"text/tabwriter"

	"github.com/zone33hq/kissmirror/internal/admin"
	"github.com/zone33hq/kissmirror/internal/admin/authapi"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/tunnel"
)

// The command of tunnel repos' operators (tunnel spec §9.4): `tunnel ls`,
// through the admin socket. Revoking a token or removing a grant does not
// close a tunnel already open (§8.4), so this is how an operator sees what is
// still relaying, by whom and to where. `tunnel check` explains the decision
// of §6.1 for an account and an address, without connecting anywhere.

func init() {
	register("tunnel", "list open tunnels or explain a tunnel decision (ls, check)", runTunnel)
}

const tunnelUsage = `Usage: kissmirror tunnel <command> [flags]

Commands:
  ls               every open tunnel: its repo, host, actor, client, age and bytes
                   each way (IN is client to destination, OUT the reverse)
  check <host[:port]>
                   explain, without connecting, whether the listener would open
                   a tunnel to host (port 443 by default): the candidate repos,
                   the grant found or missing, the clients match

Flags of check:
  --as name        the user or service account to answer for (default:
                   anonymous, a CONNECT without credentials); a token of it
                   scoped to other repos is still refused, which a note says
  --from address   the client's address, matched against the repos' clients

With the admin socket unreachable, check reads the configuration (--config)
alone and says that grants were not consulted.

A revoked token or a removed grant does not close a tunnel already open; a
restart does.` + socketFlags

func runTunnel(args []string, stdout, stderr io.Writer) int {
	c := newCLI("tunnel", tunnelUsage, stdout, stderr)
	as := c.fs.String("as", "", "the account to answer for (check)")
	from := c.fs.String("from", "", "the client's address (check)")
	pos, ok := c.parse(args)
	if !ok {
		return 2
	}
	if len(pos) == 2 && pos[0] == "check" {
		return tunnelCheck(c, pos[1], *as, *from)
	}
	if len(pos) != 1 || pos[0] != "ls" {
		return c.usageError()
	}
	var res authapi.TunnelsResult
	if err := c.call(http.MethodGet, authapi.PathTunnels, nil, nil, &res); err != nil {
		return c.finish(err)
	}
	switch {
	case !res.Listener:
		fmt.Fprintln(stdout, "no tunnel listener is configured")
	case len(res.Tunnels) == 0:
		fmt.Fprintln(stdout, "no open tunnel")
	default:
		tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "REPO\tHOST\tACTOR\tCLIENT\tAGE\tIN\tOUT")
		for _, t := range res.Tunnels {
			// host:port, as the admin UI's page writes the target: a repo may
			// list one host on several ports.
			fmt.Fprintf(tw, "%s\t%s:%d\t%s\t%s\t%s\t%s\t%s\n", t.Repo, t.Host, t.Port, t.Actor, t.Client,
				tunnelAge(t.AgeSeconds), humanBytes(t.BytesIn), humanBytes(t.BytesOut))
		}
		tw.Flush()
	}
	return 0
}

// tunnelCheck asks the socket, which has the grants. A question it cannot
// answer (an --as that names no account, a token id among them, or a target
// that is not a host) is the operator's to fix: one line and exit 2, as a
// usage error. When the socket cannot be reached at all, the configuration
// alone still says which repos are candidates and what their clients say of
// the address.
func tunnelCheck(c *cli, host, as, from string) int {
	var addr netip.Addr
	if from != "" {
		var err error
		if addr, err = netip.ParseAddr(from); err != nil {
			fmt.Fprintf(c.stderr, "kissmirror: --from %q is not an IP address\n", from)
			return 2
		}
	}
	var e tunnel.Explanation
	err := c.post(authapi.PathTunnelCheck, authapi.TunnelCheckRequest{Host: host, As: as, From: from}, &e)
	var apiErr *admin.Error
	var netErr *url.Error
	switch {
	case errors.As(err, &apiErr) && apiErr.Status == http.StatusBadRequest:
		fmt.Fprintln(c.stderr, "kissmirror:", strings.TrimPrefix(apiErr.Message, "admin: "))
		return 2
	case errors.As(err, &netErr):
		cfg, cerr := config.Load(config.Options{Path: *c.cfgPath, DataOptional: true})
		if cerr != nil {
			// Both, on one line: the socket's failure says why the
			// configuration was needed, the configuration's why it did not
			// help.
			msg := strings.ReplaceAll(cerr.Error(), "\n", "; ")
			return c.finish(fmt.Errorf("%v; and without the socket the configuration cannot be read: %s", err, msg))
		}
		if e, err = tunnel.Explain(cfg, nil, host, as, addr); err != nil {
			fmt.Fprintln(c.stderr, "kissmirror:", err)
			return 2
		}
	case err != nil:
		return c.finish(err)
	}
	fmt.Fprint(c.stdout, e.Text())
	return 0
}

// tunnelAge writes a duration as an operator reads it: 5s, 3m20s, 1h2m. Under
// an hour seconds still matter; past it they do not.
func tunnelAge(sec int64) string {
	switch {
	case sec < 60:
		return fmt.Sprintf("%ds", max(sec, 0))
	case sec < 3600:
		return fmt.Sprintf("%dm%ds", sec/60, sec%60)
	}
	return fmt.Sprintf("%dh%dm", sec/3600, sec%3600/60)
}
