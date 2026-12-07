package main

import (
	"fmt"
	"io"
	"net/http"
	"text/tabwriter"

	"github.com/zone33hq/kissmirror/internal/admin/authapi"
)

// The command of tunnel repos' operators (tunnel spec §9.4): `tunnel ls`,
// through the admin socket. Revoking a token or removing a grant does not
// close a tunnel already open (§8.4), so this is how an operator sees what is
// still relaying, by whom and to where.

func init() {
	register("tunnel", "list open tunnels or explain a tunnel decision (ls, check)", runTunnel)
}

const tunnelUsage = `Usage: kissmirror tunnel <command> [flags]

Commands:
  ls               every open tunnel: its repo, host, actor, client, age and bytes
                   each way (IN is client to destination, OUT the reverse)

A revoked token or a removed grant does not close a tunnel already open; a
restart does.` + socketFlags

func runTunnel(args []string, stdout, stderr io.Writer) int {
	c := newCLI("tunnel", tunnelUsage, stdout, stderr)
	pos, ok := c.parse(args)
	if !ok {
		return 2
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
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", t.Repo, t.Host, t.Actor, t.Client,
				tunnelAge(t.AgeSeconds), humanBytes(t.BytesIn), humanBytes(t.BytesOut))
		}
		tw.Flush()
	}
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
