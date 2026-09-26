package main

import (
	"encoding/json"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// publishedFamilies is the registry itself, not a copy of it: `serve` builds
// one through the constructors of internal/{cache,upstream,workers,index} and
// registerBuildInfo, and /_metrics is that registry's WriteText, so the
// `# TYPE kissmirror_…` lines are every family this binary publishes. Both
// dashboard tests below read their list from here rather than from a
// hand-written one, so a family added to the code is a failing test instead of
// a panel nobody noticed was missing (spec §11.4).
func publishedFamilies(t *testing.T) map[string]bool {
	t.Helper()
	up := upstreamServing(t, nil)
	in := startServe(t, t.TempDir(), up.URL)
	resp, body := in.get("/_metrics")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("metrics: status %d", resp.StatusCode)
	}
	families := map[string]bool{}
	for _, line := range strings.Split(body, "\n") {
		if !strings.HasPrefix(line, "# TYPE kissmirror_") {
			continue
		}
		if f := strings.Fields(line); len(f) >= 3 {
			families[f[2]] = true
		}
	}
	// A floor, not a list: the names are the registry's, but a coverage test
	// whose list came back nearly empty would pass without checking anything.
	// Spec §11.4 has 22 families; more is fine, fewer is a family that went
	// away and a dashboard panel that now draws nothing.
	if len(families) < 22 {
		t.Fatalf("the registry published %d families, spec §11.4 lists 22:\n%s", len(families), body)
	}
	return families
}

// The packaged Grafana dashboard is only useful if it asks for metrics this
// binary actually publishes. A renamed family would otherwise be found by an
// operator staring at an empty graph, months later (spec §11.4, §11.6).
func TestGrafanaDashboardNamesOnlyRealMetrics(t *testing.T) {
	published := publishedFamilies(t)

	b, err := os.ReadFile("../../contrib/grafana/kissmirror.json")
	if err != nil {
		t.Fatal(err)
	}
	// A histogram is published as one family and queried with the _bucket,
	// _sum and _count series Prometheus derives from it.
	suffixes := []string{"_bucket", "_sum", "_count"}
	var missing []string
	seen := map[string]bool{}
	for _, m := range regexp.MustCompile(`kissmirror_[a-z0-9_]+`).FindAllString(string(b), -1) {
		name := m
		for _, s := range suffixes {
			if strings.HasSuffix(name, s) && published[strings.TrimSuffix(name, s)] {
				name = strings.TrimSuffix(name, s)
				break
			}
		}
		if published[name] || seen[m] {
			continue
		}
		seen[m] = true
		missing = append(missing, m)
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		names := make([]string, 0, len(published))
		for n := range published {
			names = append(names, n)
		}
		sort.Strings(names)
		t.Fatalf("the Grafana dashboard names metrics this binary does not publish: %v\npublished: %v", missing, names)
	}
}

// Every family of spec §11.4 should be on the dashboard: one that is
// published and graphed nowhere is a figure nobody will look at. The list is
// the registry's, so adding a family to the code and no panel for it fails
// here rather than being discovered by whoever goes looking for the graph.
func TestGrafanaDashboardCoversEveryFamily(t *testing.T) {
	b, err := os.ReadFile("../../contrib/grafana/kissmirror.json")
	if err != nil {
		t.Fatal(err)
	}
	json := string(b)
	families := make([]string, 0, 32)
	for family := range publishedFamilies(t) {
		families = append(families, family)
	}
	sort.Strings(families)
	for _, family := range families {
		if !strings.Contains(json, family) {
			t.Errorf("the Grafana dashboard graphs nothing from %s", family)
		}
	}
}

// The step-2 figures are published and have their panels (OCI spec §7.3,
// §9): what dedup saves, and Docker Hub's pull budget, which is what an
// operator behind one NAT address watches. The coverage test above demands a
// panel for every published family; this one names the three, so that a
// family that stopped being registered is caught here as well, and not only
// as a panel the first test finds asking for nothing.
func TestGrafanaDashboardGraphsTheImageFigures(t *testing.T) {
	b, err := os.ReadFile("../../contrib/grafana/kissmirror.json")
	if err != nil {
		t.Fatal(err)
	}
	published := publishedFamilies(t)
	for _, family := range []string{
		"kissmirror_blob_dedup_saved_bytes",
		"kissmirror_upstream_ratelimit_limit",
		"kissmirror_upstream_ratelimit_remaining",
	} {
		if !published[family] {
			t.Errorf("this binary does not publish %s", family)
		}
		if !strings.Contains(string(b), family) {
			t.Errorf("the Grafana dashboard graphs nothing from %s", family)
		}
	}
}

// The dashboard is 1 200 lines of JSON that nothing else reads: a panel whose
// query was lost in an edit (or in a transcription of this file into a plan)
// imports cleanly and draws an empty graph. This is the structural check the
// two tests above cannot make from the text alone.
func TestGrafanaDashboardIsWellFormed(t *testing.T) {
	b, err := os.ReadFile("../../contrib/grafana/kissmirror.json")
	if err != nil {
		t.Fatal(err)
	}
	var dash struct {
		UID           string `json:"uid"`
		Title         string `json:"title"`
		SchemaVersion int    `json:"schemaVersion"`
		Panels        []struct {
			ID      int    `json:"id"`
			Type    string `json:"type"`
			Title   string `json:"title"`
			GridPos struct {
				H, W int
			} `json:"gridPos"`
			Targets []struct {
				Expr string `json:"expr"`
			} `json:"targets"`
		} `json:"panels"`
	}
	if err := json.Unmarshal(b, &dash); err != nil {
		t.Fatalf("contrib/grafana/kissmirror.json is not valid JSON: %v", err)
	}
	if dash.UID == "" || dash.Title == "" || dash.SchemaVersion == 0 {
		t.Errorf("the dashboard has no uid, title or schemaVersion: %q %q %d", dash.UID, dash.Title, dash.SchemaVersion)
	}
	if len(dash.Panels) < 15 {
		t.Fatalf("the dashboard holds %d panels", len(dash.Panels))
	}
	ids := map[int]bool{}
	for _, p := range dash.Panels {
		if ids[p.ID] {
			t.Errorf("two panels share the id %d", p.ID)
		}
		ids[p.ID] = true
		if p.Title == "" {
			t.Errorf("panel %d has no title", p.ID)
		}
		if p.GridPos.H == 0 || p.GridPos.W == 0 {
			t.Errorf("panel %q has no gridPos", p.Title)
		}
		if p.Type == "row" {
			continue // a row is a heading: it carries no query
		}
		if len(p.Targets) == 0 {
			t.Errorf("panel %q asks for nothing", p.Title)
		}
		for i, target := range p.Targets {
			if strings.TrimSpace(target.Expr) == "" {
				t.Errorf("panel %q: target %d has an empty expr", p.Title, i)
			}
		}
	}
}

// The unit file has to outlast the shutdown it asks for, or systemd kills the
// process in the middle of a download (spec §11.1: drain, then a 30-second
// grace).
func TestSystemdUnitOutlastsTheShutdown(t *testing.T) {
	b, err := os.ReadFile("../../contrib/systemd/kissmirror.service")
	if err != nil {
		t.Fatal(err)
	}
	unit := string(b)
	for _, want := range []string{
		"User=kissmirror",
		"--data /var/lib/kissmirror",
		"Restart=on-failure",
		"LimitNOFILE=65536",
		"KillSignal=SIGTERM",
		"TimeoutStopSec=50s", // 10s drain + 30s grace + 10s of margin
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("the unit file has no %q", want)
		}
	}
}

// `serve` handles SIGINT and SIGTERM and nothing else; SIGHUP's default action
// terminates a Go process, so an ExecReload built on it would make
// `systemctl reload kissmirror` a crash followed by Restart=on-failure. And the
// unit must start on a machine where nobody wrote a configuration file: the
// built-in defaults are the product's first run.
func TestSystemdUnitHasNoReloadAndStartsWithoutAConfigFile(t *testing.T) {
	b, err := os.ReadFile("../../contrib/systemd/kissmirror.service")
	if err != nil {
		t.Fatal(err)
	}
	var execStart []string
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "ExecReload=") {
			t.Errorf("the unit has %q: SIGHUP kills the process, it does not reload it", line)
		}
		if strings.HasPrefix(line, "ExecStart=") {
			execStart = append(execStart, line)
		}
	}
	if len(execStart) != 1 {
		t.Fatalf("the unit has %d ExecStart lines: %v", len(execStart), execStart)
	}
	if strings.Contains(execStart[0], "--config") {
		t.Errorf("%q names a configuration file that a fresh install does not have; "+
			"the unit runs on the defaults and a drop-in adds --config", execStart[0])
	}
	// And the comment says where such a file goes, so the operator is not left
	// to guess after this change.
	if !strings.Contains(string(b), "/etc/kissmirror/kissmirror.yaml") {
		t.Error("the unit says nothing about where a configuration file goes")
	}
}

// A scratch image with no CA bundle cannot reach an HTTPS upstream, and one
// without a volume throws the cache away on every new image (spec §11.6).
func TestDockerfileIsAStaticScratchImageWithAVolume(t *testing.T) {
	b, err := os.ReadFile("../../contrib/docker/Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	f := string(b)
	for _, want := range []string{
		"FROM golang:",
		"FROM scratch",
		"CGO_ENABLED=0",
		"ca-certificates.crt",
		`VOLUME ["/data"]`,
		"EXPOSE 8080",
		"buildinfo.Version=",
	} {
		if !strings.Contains(f, want) {
			t.Errorf("the Dockerfile has no %q", want)
		}
	}

	// The volume has to be writable by the runtime user. Docker seeds a new
	// named volume from what the image holds at the mount point, ownership
	// included; a VOLUME over a path the image does not hold is created
	// root-owned and USER 65532 then cannot write its own store. The image
	// therefore carries /data, chown'd, copied in before VOLUME.
	copyAt := strings.Index(f, "COPY --from=build --chown=65532:65532 /data /data")
	if copyAt < 0 {
		t.Error("the Dockerfile never copies a /data owned by 65532:65532 into the image: " +
			"the data volume is root-owned and the container cannot write to it")
	}
	if volumeAt := strings.Index(f, `VOLUME ["/data"]`); copyAt >= 0 && volumeAt >= 0 && copyAt > volumeAt {
		t.Error("the /data copy comes after VOLUME: a volume is seeded from the image as it was before the VOLUME line")
	}
	if !strings.Contains(f, "chown 65532:65532 /data") {
		t.Error("the build stage never creates /data for the runtime user")
	}
}

// The offline commands open the data directory themselves: run as root, they
// leave root-owned files in it (the index, a new day's audit file) that serve,
// as its own user, then cannot write. Both packagings say whose user to run
// them as (fix wave, ops).
func TestContribRunsOfflineCommandsAsTheServiceUser(t *testing.T) {
	for _, path := range []string{"../../contrib/systemd/kissmirror.service", "../../contrib/docker/Dockerfile"} {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"index rebuild, audit verify, auth check", "root-owned files"} {
			if !strings.Contains(strings.Join(strings.Fields(strings.ReplaceAll(string(b), "#", "")), " "), want) {
				t.Errorf("%s has no %q", path, want)
			}
		}
	}
}
