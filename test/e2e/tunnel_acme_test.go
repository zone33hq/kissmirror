//go:build e2e

package e2e

import (
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tunnelfix "github.com/zone33hq/kissmirror/test/e2e/fixture/tunnel"
)

// The acme rows of tunnel spec §14, criterion 6: an ACME client with no
// other route obtains a certificate through a tunnel repo that lists the
// directory's host. The directory is Pebble, in a container published on a
// port of this host; KissMirror reaches it as pebble.tunnel.test, which the
// fixture resolver maps to the host's address. Pebble runs with
// PEBBLE_VA_ALWAYS_VALID=1 and validates nothing (Plan W ruling W3): the CA
// reaching the client is not what a tunnel carries (§10's guide says so),
// the client's calls to the directory are.
//
// The client's container is on an internal Docker network, which has no
// gateway: its only other member is a relay that forwards the tunnel
// listener's port to the instance, and host.docker.internal names that
// relay. The relay is a TCP forwarder and nothing else: what reaches Pebble
// still goes through a CONNECT, which KissMirror decides.

// pebbleListen is the port Pebble listens on inside its container.
const pebbleListen = "14000"

// pebble is the running directory.
type pebble struct {
	// hostPort is how the acme repo lists it and the client asks for it:
	// pebble.tunnel.test and the published port. addr is the host address
	// and that port, which a container off the internal network reaches.
	hostPort, addr string
}

// fixtureRef is a fixture image of the matrix, by digest.
func (m *Matrix) fixtureRef(t *testing.T, name string) string {
	t.Helper()
	f := m.Fixtures[name]
	if f == nil {
		t.Fatalf("matrix.yaml has no fixture %q", name)
	}
	return f.Ref + "@" + f.Digest
}

// startPebble runs Pebble with a certificate for pebble.tunnel.test from
// ca, waits until its directory answers, and checks that a container on
// Docker's default network reaches it directly: the acme rows' own failure
// to is then their isolation, not a directory that is not there.
func startPebble(t *testing.T, m *Matrix, host netip.Addr, ca *tunnelfix.CA) *pebble {
	t.Helper()
	ref, relay := m.fixtureRef(t, "pebble"), m.fixtureRef(t, "relay")
	pull(t, "pebble", ref)
	pull(t, "pebble", relay)

	dir := t.TempDir()
	cert, key := ca.Issue(t, tunnelfix.PebbleName)
	cfg, _ := json.Marshal(map[string]any{"pebble": map[string]any{
		"listenAddress":           "0.0.0.0:" + pebbleListen,
		"managementListenAddress": "0.0.0.0:15000",
		"certificate":             "/km/cert.pem",
		"privateKey":              "/km/key.pem",
		"httpPort":                5002,
		"tlsPort":                 5001,
		"keyAlgorithm":            "ecdsa",
		"profiles": map[string]any{"default": map[string]any{
			"description": "the e2e profile", "validityPeriod": 7776000,
		}},
	}})
	for name, body := range map[string][]byte{"cert.pem": cert, "key.pem": key, "pebble-config.json": cfg} {
		if err := os.WriteFile(filepath.Join(dir, name), body, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	name := fmt.Sprintf("km-e2e-pebble-%d", os.Getpid())
	// Published on every address with a port Docker picks: the port is the
	// suite's rule (port 0 everywhere), and OrbStack does not forward a port
	// published on one LAN address to connections from the host itself.
	if out, code := docker(t, "pebble", "", "create", "--name", name,
		"-e", "PEBBLE_VA_ALWAYS_VALID=1", "-e", "PEBBLE_VA_NOSLEEP=1",
		"-p", pebbleListen, ref, "-config", "/km/pebble-config.json"); code != 0 {
		t.Fatalf("docker create %s (%d):\n%s", name, code, out)
	}
	t.Cleanup(func() { docker(t, "pebble", "", "rm", "-f", name) })
	// Copied rather than mounted, so that no file sharing setting of the
	// Docker host matters.
	for _, args := range [][]string{{"cp", dir + "/.", name + ":/km"}, {"start", name}} {
		if out, code := docker(t, "pebble", "", args...); code != 0 {
			t.Fatalf("docker %s (%d):\n%s", strings.Join(args, " "), code, out)
		}
	}
	out, code := docker(t, "pebble", "", "port", name, pebbleListen+"/tcp")
	if code != 0 {
		t.Fatalf("docker port %s (%d):\n%s", name, code, out)
	}
	first, _, _ := strings.Cut(strings.TrimSpace(out), "\n")
	_, port, err := net.SplitHostPort(strings.TrimSpace(first))
	if err != nil {
		t.Fatalf("docker port %s printed %q: %v", name, out, err)
	}
	p := &pebble{hostPort: net.JoinHostPort(tunnelfix.PebbleName, port), addr: net.JoinHostPort(host.String(), port)}

	// The directory, as KissMirror will reach it: the host's address, the
	// name the certificate carries.
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: ca.Pool(), ServerName: tunnelfix.PebbleName},
	}}
	deadline := time.Now().Add(30 * time.Second)
	for {
		resp, err := client.Get("https://" + p.addr + "/dir")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
			err = fmt.Errorf("status %s", resp.Status)
		}
		if time.Now().After(deadline) {
			t.Fatalf("Pebble's directory at %s never answered: %v", p.addr, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if out, code := docker(t, "pebble", "", "run", "--rm", "--entrypoint", "nc", relay,
		"-z", "-w", "5", host.String(), port); code != 0 {
		t.Fatalf("a container on the default network does not reach Pebble at %s (%d): the no_route rows' check would prove nothing\n%s", p.addr, code, out)
	}
	t.Logf("Pebble %s at %s", p.hostPort, p.addr)
	return p
}

// noRoute is the internal network of the no_route rows and one tunnel
// instance's relay on it.
type noRoute struct {
	network, relay string // the network's name, the relay's address on it
}

// hostFor is how a no_route row's container reaches in: by the name
// host.docker.internal, which is the relay's address on the internal
// network alone. Only the tunnel listener's port is relayed.
func (n *noRoute) hostFor(in *instance) (string, []string) {
	if n == nil {
		panic("a no_route row runs against an instance without an internal network: startTunnels did not isolate it")
	}
	scheme, _, _ := strings.Cut(in.host, "://")
	_, port, _ := net.SplitHostPort(in.addr)
	return scheme + "://host.docker.internal:" + port,
		[]string{"--network", n.network, "--add-host=host.docker.internal:" + n.relay}
}

// isolate makes the internal network and, for each tunnel instance, a
// relay on it and on the default network that forwards the tunnel
// listener's port to the instance (busybox nc, one process per connection).
// On Linux the instances' rows share the host's network, which a container
// on another network cannot: the relay reaches the host through the host
// gateway, as a privileged row does (hostFor).
func (tu *tunnels) isolate(t *testing.T, m *Matrix) {
	t.Helper()
	relay := m.fixtureRef(t, "relay")
	pull(t, "relay", relay)
	network := fmt.Sprintf("km-e2e-noroute-%d", os.Getpid())
	if out, code := docker(t, "relay", "", "network", "create", "--internal", network); code != 0 {
		t.Fatalf("docker network create --internal %s (%d):\n%s", network, code, out)
	}
	t.Cleanup(func() { docker(t, "relay", "", "network", "rm", network) })
	for _, in := range []*instance{tu.plain, tu.tls} {
		name := network + "-" + in.tunnelPort
		if out, code := docker(t, "relay", "", "run", "-d", "--name", name,
			"--add-host=host.docker.internal:host-gateway", "--entrypoint", "nc", relay,
			"-lk", "-p", in.tunnelPort, "-e", "nc", "host.docker.internal", in.tunnelPort); code != 0 {
			t.Fatalf("docker run %s (%d):\n%s", name, code, out)
		}
		// Registered after the network's, so run before it.
		t.Cleanup(func() { docker(t, "relay", "", "rm", "-f", name) })
		if out, code := docker(t, "relay", "", "network", "connect", network, name); code != 0 {
			t.Fatalf("docker network connect %s %s (%d):\n%s", network, name, code, out)
		}
		out, code := docker(t, "relay", "", "inspect", "-f",
			fmt.Sprintf(`{{(index .NetworkSettings.Networks %q).IPAddress}}`, network), name)
		ip, err := netip.ParseAddr(strings.TrimSpace(out))
		if code != 0 || err != nil {
			t.Fatalf("the address of %s on %s (%d): %q", name, network, code, out)
		}
		in.noRoute = &noRoute{network: network, relay: ip.String()}
		t.Logf("relay %s: port %s on %s, at %s", name, in.tunnelPort, network, ip)
	}
}
