//go:build e2e

package e2e

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/admin"
	"github.com/zone33hq/kissmirror/test/e2e/fixture"
)

// The oci rows of OCI spec §10. What a client made KissMirror ask the fixture
// registries is counted over the row's own family (its app, base and
// one-segment images), and what the store holds is read through the admin
// API, the way an operator reads it with `kissmirror admin blobs`.

// hostFor is how a row's container reaches the instance, and the arguments
// that make it so. A row that starts a daemon of its own inside
// its container is never on the host's network, even on Linux: a dockerd
// that shares the host's network namespace would take over the host's own
// bridge and firewall rules. It reaches the instance through the host
// gateway instead, which is what every row does on macOS.
//
// On Linux that gateway is named by its address, not by host.docker.internal:
// the name exists only in the row's own /etc/hosts, and the containers the
// row's daemon starts in turn (the BuildKit container of `buildx create
// --driver docker-container`) ask DNS for it and fail. An address needs no
// name at any depth. On macOS Docker Desktop resolves the name everywhere.
//
// A no_route row's container is on the internal network alone, where
// host.docker.internal names its instance's relay (tunnel_acme_test.go).
func (in *instance) hostFor(r *Row) (string, []string) {
	if r.NoRoute {
		return in.noRoute.hostFor(in)
	}
	if runtime.GOOS == "linux" && r.Privileged {
		_, port, _ := net.SplitHostPort(in.addr)
		if gw := bridgeGateway(); gw != "" {
			return "http://" + net.JoinHostPort(gw, port), nil
		}
		return "http://host.docker.internal:" + port, []string{"--add-host=host.docker.internal:host-gateway"}
	}
	return in.host, in.netArgs
}

// bridgeGateway is the address of Docker's default bridge on the host, the
// one host-gateway stands for; "" when Docker does not say.
var bridgeGateway = sync.OnceValue(func() string {
	out, err := exec.Command("docker", "network", "inspect", "bridge",
		"--format", "{{range .IPAM.Config}}{{.Gateway}} {{end}}").Output()
	if err != nil {
		return ""
	}
	for _, f := range strings.Fields(string(out)) {
		if ip := net.ParseIP(f); ip != nil && ip.To4() != nil {
			return f
		}
	}
	return ""
})

// nativePlatform is the host's own platform, which is what a client pulls
// when it is not told otherwise; otherPlatform is the other one every
// fixture image carries.
func nativePlatform() string { return "linux/" + runtime.GOARCH }

func otherPlatform() string {
	for _, p := range fixture.Platforms {
		if p != nativePlatform() {
			return p
		}
	}
	return ""
}

// snapshotter is a fixture whose requests a row counts.
type snapshotter interface{ Snapshot() fixture.Counts }

// countsFor is the fixture a row's assertions are counted on.
func (in *instance) countsFor(r *Row) snapshotter {
	switch r.Format {
	case "oci":
		return in.registries[r.Registry]
	case "npm":
		return in.npmFor(r)
	case "apt":
		return in.apt
	case "apk":
		return in.apk
	case "rpm":
		return in.rpm
	case "maven":
		return in.maven
	case "hf":
		return hubFamily{in.hub, r.Family}
	case "tunnel":
		return noCounts{}
	}
	return in.fixtureFor(r)
}

// ecrConfig is the ecr-public repo on registry 3, ECR Public as the preset
// knows it.
func (in *instance) ecrConfig() string {
	return fmt.Sprintf(`  ecr-public:
    format: oci
    upstreams:
      - preset: public.ecr.aws
        url: %q
        ttl: 10m
`, in.registries["3"].URL())
}

// otherRegistry is the registry an oci row's assertions are not about.
func (in *instance) otherRegistry(r *Row) *fixture.Registry {
	if r.OtherRegistry != "" {
		return in.registries[r.OtherRegistry]
	}
	if r.Registry == "1" {
		return in.registries["2"]
	}
	return in.registries["1"]
}

// moveTag is the tag-freshness step of OCI spec §6.3: the registry points
// the tag at another index, and the mirror's copy of the tag is invalidated
// through the admin API so that the next pull revalidates it now rather than
// at the end of its ttl.
func (in *instance) moveTag(t *testing.T, r *Row) {
	t.Helper()
	reg := in.registries[r.Registry]
	name := r.Family + "/" + r.MoveTag.Image
	to := reg.Image(name, r.MoveTag.To)
	if to == nil {
		t.Fatalf("row %s: the registry has no %s:%s to move %s to", r.ID, name, r.MoveTag.To, r.MoveTag.Tag)
	}
	if err := reg.MoveTag(name, r.MoveTag.Tag, to.Index.Digest); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	// The tag object's key: tags/<name>/-/<tag>, the "-" keeping a longer
	// image name from ever colliding with a tag's file (OCI spec §6.3 as
	// amended).
	res, err := admin.New(in.admin).Invalidate(ctx, admin.InvalidateRequest{
		Repo: registryRepos[r.Registry], Glob: "tags/" + name + "/-/" + r.MoveTag.Tag,
	}, true)
	if err != nil {
		t.Fatalf("invalidating %s:%s: %v", name, r.MoveTag.Tag, err)
	}
	if res.Invalidated != 1 {
		t.Fatalf("invalidating %s:%s touched %d objects, want the one tag", name, r.MoveTag.Tag, res.Invalidated)
	}
	t.Logf("moved %s:%s to %s and invalidated the mirror's tag", name, r.MoveTag.Tag, to.Index.Digest)
}

// family is what one registry serves of a row's family, indexed for the
// assertions.
type family struct {
	names     []string          // app, base, the one-segment and the docker/ images, as served
	platforms map[string]string // platform manifest digest -> os/arch
	indexes   map[string]bool   // index digests
	sizes     map[string]int    // blob digest -> size
}

func familyOf(reg *fixture.Registry, f string) family {
	fam := family{
		names:     []string{fixture.AppName(f), fixture.BaseName(f), reg.SingleName(f), fixture.DockerNamespaceName(f)},
		platforms: map[string]string{}, indexes: map[string]bool{}, sizes: map[string]int{},
	}
	for _, name := range fam.names {
		for _, tag := range []string{"latest", "1.0", "2.0"} {
			im := reg.Image(name, tag)
			if im == nil {
				continue
			}
			fam.indexes[im.Index.Digest] = true
			for _, p := range im.Platforms {
				fam.platforms[p.Manifest.Digest] = p.Platform
				for _, b := range p.Blobs() {
					fam.sizes[b.Digest] = len(b.Bytes)
				}
			}
		}
	}
	return fam
}

// route splits a count's key into its method and the name, kind and
// reference of a distribution path of the family; ok is false for a key
// that is not one (a refusal, a token, another family).
func (fam family) route(key string) (method, name, kind, ref string, ok bool) {
	method = http.MethodGet
	if rest, found := strings.CutPrefix(key, "HEAD "); found {
		method, key = http.MethodHead, rest
	}
	for _, n := range fam.names {
		rest, found := strings.CutPrefix(key, "/v2/"+n+"/")
		if !found {
			continue
		}
		kind, ref, _ = strings.Cut(rest, "/")
		// The one-segment name is a prefix of two others ("f/" of
		// "f/app/…"): the kind is what tells them apart.
		switch kind {
		case "manifests", "blobs", "tags":
			return method, n, kind, ref, true
		}
	}
	return "", "", "", "", false
}

// requests is how many requests of the family a registry answered, HEADs
// included and refusals for want of a token not.
func (fam family) requests(c fixture.Counts) int {
	n := 0
	for k, v := range c {
		if _, _, _, _, ok := fam.route(k); ok {
			n += v
		}
	}
	return n
}

// blobGets is how many times each blob of the family was downloaded.
func (fam family) blobGets(c fixture.Counts) map[string]int {
	out := map[string]int{}
	for k, v := range c {
		if method, _, kind, ref, ok := fam.route(k); ok && method == http.MethodGet && kind == "blobs" {
			out[ref] += v
		}
	}
	return out
}

// usedNames are the family's names the registry answered anything for.
func (fam family) usedNames(c fixture.Counts) []string {
	seen := map[string]bool{}
	for k := range c {
		if _, name, _, _, ok := fam.route(k); ok {
			seen[name] = true
		}
	}
	out := make([]string, 0, len(seen))
	for n := range seen {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// assertRegistry checks what an oci row made the fixture registries serve
// and what the store holds afterwards.
func (in *instance) assertRegistry(t *testing.T, r *Row, first, last, total, otherTotal fixture.Counts) {
	t.Helper()
	a := r.Assert.Registry
	reg := in.registries[r.Registry]
	fam := familyOf(reg, r.Family)

	if n := fam.requests(first); n < a.RequestsFirstMin {
		t.Errorf("the first run made registry %s answer %d requests of the family, want at least %d (%v)",
			r.Registry, n, a.RequestsFirstMin, first.Paths())
	}
	if a.RequestsLast != nil {
		if n := fam.requests(last); n != *a.RequestsLast {
			t.Errorf("the last run made registry %s answer %d requests of the family, want %d (%v)",
				r.Registry, n, *a.RequestsLast, last.Paths())
		}
	}
	gets := fam.blobGets(total)
	if a.BlobRequestsPerLayer > 0 {
		if len(gets) == 0 {
			t.Errorf("registry %s served no blob of the family at all (%v)", r.Registry, total.Paths())
		}
		for d, n := range gets {
			if n != a.BlobRequestsPerLayer {
				t.Errorf("blob %s was downloaded %d times from registry %s, want %d", d, n, r.Registry, a.BlobRequestsPerLayer)
			}
		}
	}

	// Platform manifests are counted per name: the same bytes under two
	// names are two objects of the mirror, each downloaded once.
	type manifestRef struct{ name, digest string }
	manifests, indexes, heads := map[manifestRef]int{}, 0, 0
	for k, v := range total {
		method, name, kind, ref, ok := fam.route(k)
		if !ok || kind != "manifests" {
			continue
		}
		byDigest := strings.HasPrefix(ref, "sha256:")
		switch {
		case method == http.MethodHead && !byDigest:
			heads += v
		case method != http.MethodGet:
		case !byDigest || fam.indexes[ref]:
			indexes += v
		default:
			manifests[manifestRef{name, ref}] += v
		}
	}
	if len(a.Platforms) > 0 {
		want := make([]string, 0, len(a.Platforms))
		for _, p := range a.Platforms {
			switch p {
			case "native":
				p = nativePlatform()
			case "other":
				p = otherPlatform()
			}
			want = append(want, p)
		}
		var got []string
		for m, n := range manifests {
			p := fam.platforms[m.digest]
			if !slices.Contains(got, p) {
				got = append(got, p)
			}
			if n != 1 {
				t.Errorf("the %s manifest %s@%s was downloaded %d times, want once: it is immutable", p, m.name, m.digest, n)
			}
		}
		sort.Strings(want)
		sort.Strings(got)
		if !slices.Equal(got, want) {
			t.Errorf("registry %s served the platform manifests of %v, want exactly %v: the mirror never picks a platform",
				r.Registry, got, want)
		}
	}
	if a.IndexRequests != nil && indexes != *a.IndexRequests {
		t.Errorf("an index of the family was downloaded %d times, want %d (%v)", indexes, *a.IndexRequests, total.Paths())
	}
	if a.HeadRevalidations != nil && heads != *a.HeadRevalidations {
		t.Errorf("registry %s answered %d HEADs of a tag, want %d (%v)", r.Registry, heads, *a.HeadRevalidations, total.Paths())
	}
	if a.TokenRequests != nil {
		for _, name := range fam.usedNames(total) {
			if n := total[fixture.TokenKey(fixture.Scope(name))]; n != *a.TokenRequests {
				t.Errorf("the token realm issued %d tokens for %s, want %d: tokens are cached per scope",
					n, fixture.Scope(name), *a.TokenRequests)
			}
		}
	}
	if a.CDNSawAuth != nil {
		if got := in.registries["1"].CDNSawAuth(); got != *a.CDNSawAuth {
			t.Errorf("the blob CDN saw an Authorization header: %v, want %v", got, *a.CDNSawAuth)
		}
	}
	if a.OtherRegistryBlobs != nil {
		other := familyOf(in.otherRegistry(r), r.Family)
		n := 0
		for _, v := range other.blobGets(otherTotal) {
			n += v
		}
		if n != *a.OtherRegistryBlobs {
			t.Errorf("the other registry served %d blobs of the family, want %d (%v)", n, *a.OtherRegistryBlobs, otherTotal.Paths())
		}
	}
	if a.OtherRegistryBlobsLikeFirst {
		// Every blob the row's registry served, the other served once too:
		// the second repo downloaded instead of linking (auth spec §18).
		other := familyOf(in.otherRegistry(r), r.Family).blobGets(otherTotal)
		if len(other) != len(gets) || len(gets) == 0 {
			t.Errorf("the other registry served %d blobs of the family, the row's %d (%v)", len(other), len(gets), otherTotal.Paths())
		}
		for d, n := range other {
			if n != 1 {
				t.Errorf("blob %s was downloaded %d times from the other registry, want once", d, n)
			}
		}
	}
	if a.References > 0 {
		in.assertReferences(t, gets, fam.sizes, a.References)
	}
}

// assertReferences reads `admin blobs` until every blob the row downloaded
// has the references it should: the index is written behind the requests,
// so the answer is waited for rather than read once. Each blob is also one
// file of the shared tree, of its own size (OCI spec §6.1).
func (in *instance) assertReferences(t *testing.T, downloaded map[string]int, sizes map[string]int, want int) {
	t.Helper()
	var got map[string]admin.Blob
	deadline := time.Now().Add(30 * time.Second)
	for {
		got = in.adminBlobs(t)
		ready := true
		for d := range downloaded {
			if got[strings.TrimPrefix(d, "sha256:")].References != int64(want) {
				ready = false
			}
		}
		if ready || time.Now().After(deadline) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	for d := range downloaded {
		hex := strings.TrimPrefix(d, "sha256:")
		b, ok := got[hex]
		switch {
		case !ok:
			t.Errorf("admin blobs does not list %s", hex)
		case b.References != int64(want):
			t.Errorf("admin blobs gives %s %d references, want %d", hex, b.References, want)
		}
		fi, err := os.Stat(filepath.Join(in.data, "blobs", "sha256", hex))
		switch {
		case err != nil:
			t.Errorf("blob %s is not in the shared tree: %v", hex, err)
		case fi.Size() != int64(sizes[d]):
			t.Errorf("blob %s is %d bytes in the shared tree, the registry served %d", hex, fi.Size(), sizes[d])
		}
	}
}

// adminBlobs is every page of `admin blobs`, by digest.
func (in *instance) adminBlobs(t *testing.T) map[string]admin.Blob {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	c := admin.New(in.admin)
	out := map[string]admin.Blob{}
	after := ""
	for {
		res, err := c.Blobs(ctx, after, 1000, false)
		var ae *admin.Error
		if errors.As(err, &ae) && ae.NotReady() {
			// The index is still being filled; the walk answers meanwhile.
			res, err = c.Blobs(ctx, after, 1000, true)
		}
		if err != nil {
			t.Fatalf("admin blobs: %v", err)
		}
		for _, b := range res.Blobs {
			out[b.Hex] = b
			after = b.Hex
		}
		if len(res.Blobs) < 1000 {
			return out
		}
	}
}

// assertMetrics checks the /_metrics series a row names.
func (in *instance) assertMetrics(t *testing.T, r *Row) {
	t.Helper()
	if len(r.Assert.Metrics) == 0 {
		return
	}
	req, err := http.NewRequest(http.MethodGet, "http://"+in.addr+"/_metrics", nil)
	if err != nil {
		t.Fatal(err)
	}
	if in.token != "" {
		// The closed instance's metrics need a token that reads `*` (auth
		// spec §6.5), which the matrix's is.
		req.Header.Set("Authorization", "Bearer "+in.token)
	} else if in.metricsToken != "" {
		// The open instance's too, once a repo is hosted (hosted_test.go).
		req.Header.Set("Authorization", "Bearer "+in.metricsToken)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range r.Assert.Metrics {
		var matched []string
		sum := 0.0
		for _, line := range strings.Split(string(body), "\n") {
			series, value, ok := strings.Cut(strings.TrimSpace(line), " ")
			if !ok || strings.HasPrefix(series, "#") ||
				(series != want.Name && !strings.HasPrefix(series, want.Name+"{")) {
				continue
			}
			if !containsAll(series, want.Labels) {
				continue
			}
			v, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
			if err != nil {
				continue
			}
			matched = append(matched, series)
			sum += v
		}
		if len(matched) == 0 {
			t.Errorf("/_metrics has no series %s with %v", want.Name, want.Labels)
			continue
		}
		if sum != want.Value {
			t.Errorf("%v = %g, want %g", matched, sum, want.Value)
		}
	}
}

func containsAll(s string, parts []string) bool {
	for _, p := range parts {
		if !strings.Contains(s, p) {
			return false
		}
	}
	return true
}
