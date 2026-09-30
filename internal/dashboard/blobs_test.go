package dashboard

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/index"
)

// withImages adds an oci repo to the fixture: a store that holds image layers
// shared between repos, and manifests of two platforms.
func withImages(t *testing.T) (Deps, *fakeSource) {
	t.Helper()
	deps, src := testDeps(t)
	deps.Config.Repos = append(deps.Config.Repos, &config.Repo{
		Name: "docker", Format: "oci", Upstreams: []*config.Upstream{{Name: "docker.io", URL: "https://registry-1.docker.io/"}},
	})
	src.snap.Blobs = index.BlobFigures{Blobs: 42, Bytes: 5 << 30, References: 57, SavedBytes: 2 << 30}
	src.snap.Repos = append(src.snap.Repos, RepoFigures{
		Repo: "docker", Configured: true, Bytes: 7 << 30, Objects: 90,
		Platforms: map[string]int64{"linux/amd64": 12, "linux/arm64/v8": 3},
	})
	return deps, src
}

// /_status stays v 1: the dedup figures and the platforms are fields added,
// none renamed (OCI spec §9).
func TestTheDocumentCarriesTheBlobFiguresAndThePlatforms(t *testing.T) {
	deps, _ := withImages(t)
	doc := Build(deps)
	if doc.V != 1 {
		t.Errorf("v = %d: adding fields does not change the version", doc.V)
	}
	want := StoreDoc{
		Bytes: 3 << 30, MaxBytes: 100 << 30, DiskFreeBytes: 40 << 30, DiskTotalBytes: 200 << 30,
		Blobs: 42, BlobBytes: 5 << 30, BlobReferences: 57, BlobSavedBytes: 2 << 30,
	}
	if doc.Store != want {
		t.Errorf("store = %+v\nwant %+v", doc.Store, want)
	}
	var docker RepoDoc
	for _, rd := range doc.Repos {
		if rd.Name == "docker" {
			docker = rd
		}
	}
	if docker.Platforms["linux/amd64"] != 12 || docker.Platforms["linux/arm64/v8"] != 3 {
		t.Errorf("platforms = %v", docker.Platforms)
	}

	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"blobs":42`, `"blob_bytes":`, `"blob_references":57`, `"blob_saved_bytes":`, `"platforms":{"linux/amd64":12`} {
		if !strings.Contains(string(b), field) {
			t.Errorf("the document has no %s", field)
		}
	}
	// A repo that holds no manifest has no platforms line to show, and the
	// document does not carry an empty one.
	if strings.Count(string(b), `"platforms"`) != 1 {
		t.Errorf("platforms appear on repos that have none:\n%s", b)
	}
}

// The page says what dedup holds and saves under the store line, and that the
// store figure counts a blob once while each repo counts it per reference
// (OCI spec §6.1, §9); and it names the platforms a repo serves (§8).
func TestThePageShowsTheDedupLineAndThePlatforms(t *testing.T) {
	deps, _ := withImages(t)
	body := render(t, deps).Body.String()
	for _, want := range []string{
		"42 blobs, 5.0 GiB, referenced 57 times, 2.0 GiB saved",
		"the store size counts each blob once",
		"linux/amd64 (12)",
		"linux/arm64/v8 (3)",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the page does not contain %q", want)
		}
	}
	// The most common platform comes first.
	if strings.Index(body, "linux/amd64 (12)") > strings.Index(body, "linux/arm64/v8 (3)") {
		t.Error("the platforms are not ordered by count")
	}
}

// An instance that serves no image says nothing about blobs or platforms: a
// line of zeroes would be noise on every pypi mirror.
func TestThePageSaysNothingAboutBlobsWithoutAny(t *testing.T) {
	deps, _ := testDeps(t)
	body := render(t, deps).Body.String()
	for _, absent := range []string{"blobs,", "referenced", "platforms"} {
		if strings.Contains(body, absent) {
			t.Errorf("the page mentions %q with no blob held", absent)
		}
	}
}
