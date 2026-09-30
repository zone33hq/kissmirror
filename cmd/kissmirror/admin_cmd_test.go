package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/zone33hq/kissmirror/internal/index"
)

// adminRun runs `kissmirror admin …` against a running instance.
func adminRun(t *testing.T, in *instance, args ...string) (int, string, string) {
	t.Helper()
	return runCLI(append([]string{"admin", "--admin", "http://" + in.adminAddr}, args...)...)
}

// The whole of §11.2 against a real instance: the CLI is a client of the
// admin API, and the API is the running instance's own engine, index and
// store.
func TestAdminAgainstARunningInstance(t *testing.T) {
	up := upstreamServing(t, map[string]string{
		"/dist/a-1.0.tgz": "aaaa",
		"/dist/a-2.0.tgz": "bbbbb",
		"/notes/read.txt": "c",
	})
	in := startServe(t, t.TempDir(), up.URL)
	for _, p := range []string{"/tools/dist/a-1.0.tgz", "/tools/dist/a-2.0.tgz", "/tools/notes/read.txt"} {
		if resp, _ := in.get(p); resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: %d", p, resp.StatusCode)
		}
	}
	// The objects are committed and indexed by the time `ls` sees all three.
	var listing string
	eventually(t, "the objects to be indexed", func() bool {
		code, out, _ := adminRun(t, in, "ls", "tools")
		listing = out
		return code == 0 && strings.Count(out, "tools") >= 3
	})
	for _, want := range []string{"REPO", "dist/a-1.0.tgz", "notes/read.txt", "3 objects"} {
		if !strings.Contains(listing, want) {
			t.Errorf("ls: no %q in\n%s", want, listing)
		}
	}

	// A glob narrows it.
	code, out, errs := adminRun(t, in, "ls", "tools", "dist/*")
	if code != 0 || !strings.Contains(out, "2 objects") || strings.Contains(out, "read.txt") {
		t.Fatalf("ls glob: code %d\n%s\n%s", code, out, errs)
	}

	// search finds by key.
	if code, out, _ := adminRun(t, in, "search", "read"); code != 0 || !strings.Contains(out, "notes/read.txt") {
		t.Fatalf("search: code %d\n%s", code, out)
	}

	// status prints the /_status document, indented.
	code, out, errs = adminRun(t, in, "status")
	if code != 0 {
		t.Fatalf("status: code %d\n%s", code, errs)
	}
	var doc struct {
		V     int `json:"v"`
		Repos []struct {
			Name string `json:"name"`
		} `json:"repos"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("status is not JSON: %v\n%s", err, out)
	}
	if doc.V != 1 || len(doc.Repos) != 1 || doc.Repos[0].Name != "tools" {
		t.Errorf("status: %+v", doc)
	}

	// invalidate keeps the bytes; the file is still served.
	if code, out, _ := adminRun(t, in, "invalidate", "tools", "dist/*"); code != 0 || !strings.Contains(out, "2 objects") {
		t.Fatalf("invalidate: code %d\n%s", code, out)
	}
	if resp, body := in.get("/tools/dist/a-1.0.tgz"); resp.StatusCode != http.StatusOK || body != "aaaa" {
		t.Fatalf("after invalidate: status %d, body %q", resp.StatusCode, body)
	}

	// cleanup runs a pass now and prints its report. The report is part of
	// the API's contract, so it is snake_case like everything else it
	// answers, not the spelling of a Go struct.
	code, out, errs = adminRun(t, in, "cleanup")
	if code != 0 || !strings.Contains(out, `"reason": "admin"`) {
		t.Fatalf("cleanup: code %d\n%s\n%s", code, out, errs)
	}
	for _, bad := range []string{`"Reason"`, `"Deleted"`, `"ByRule"`, `"Failed"`} {
		if strings.Contains(out, bad) {
			t.Errorf("the cleanup report carries a Go field name %s:\n%s", bad, out)
		}
	}

	// purge deletes; what it deleted is gone from the listing.
	code, out, errs = adminRun(t, in, "purge", "tools", "dist/*")
	if code != 0 || !strings.Contains(out, "2 objects deleted") {
		t.Fatalf("purge: code %d\n%s\n%s", code, out, errs)
	}
	if code, out, _ := adminRun(t, in, "ls", "tools"); code != 0 || strings.Contains(out, "dist/") {
		t.Fatalf("after purge: code %d\n%s", code, out)
	}
	// And the file is fetched again rather than served from a hole.
	if resp, body := in.get("/tools/dist/a-1.0.tgz"); resp.StatusCode != http.StatusOK || body != "aaaa" {
		t.Fatalf("after purge: status %d, body %q", resp.StatusCode, body)
	}
}

// --all is spelled out; a purge with neither a glob nor --all is a usage
// error, not an emptied repo.
func TestAdminPurgeAll(t *testing.T) {
	up := upstreamServing(t, map[string]string{"/a.txt": "x"})
	in := startServe(t, t.TempDir(), up.URL)
	in.get("/tools/a.txt")
	eventually(t, "the object to be indexed", func() bool {
		_, out, _ := adminRun(t, in, "ls", "tools")
		return strings.Contains(out, "a.txt")
	})
	if code, _, _ := adminRun(t, in, "purge", "tools"); code != 2 {
		t.Fatalf("purge without a glob: code %d, want a usage error", code)
	}
	if code, out, _ := adminRun(t, in, "purge", "tools", "--all"); code != 0 || !strings.Contains(out, "1 objects deleted") {
		t.Fatalf("purge --all: code %d\n%s", code, out)
	}
}

// The admin URL comes from the configuration when --admin is not given, so
// that the command works with no flags on the machine that runs the instance.
func TestAdminReadsAdminListenFromTheConfiguration(t *testing.T) {
	up := upstreamServing(t, nil)
	in := startServe(t, t.TempDir(), up.URL)
	// The instance bound port 0, so the configuration's admin_listen names a
	// port nothing is on: the call must fail at the connection, which proves
	// that the address came from the file and not from a default.
	code, _, errs := runCLI("admin", "--config", in.configPath, "status")
	if code != 1 || !strings.Contains(errs, "127.0.0.1:0") {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
}

func TestAdminUsage(t *testing.T) {
	for _, args := range [][]string{
		{"admin"},
		{"admin", "nope"},
		{"admin", "status", "extra"},
		{"admin", "ls"},
		{"admin", "search"},
		{"admin", "invalidate"},
		{"admin", "--nope"},
	} {
		if code, _, _ := runCLI(args...); code != 2 {
			t.Errorf("%v: code %d, want 2", args, code)
		}
	}
	// The two things about the flags that are not obvious from their names:
	// --walk does nothing for cleanup, and `ls` is bounded by default.
	_, _, usage := runCLI("admin")
	for _, want := range []string{"cleanup ignores it", "default 1000", "0 lists every row"} {
		if !strings.Contains(usage, want) {
			t.Errorf("the usage text does not say %q:\n%s", want, usage)
		}
	}
}

// `admin ls` is bounded by default: a repo of a million objects must not be
// printed whole because the operator typed two words.
func TestAdminLsIsBoundedByDefault(t *testing.T) {
	var asked []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.Query().Get("limit"))
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"source":"index","count":0,"objects":[]}`))
	}))
	defer api.Close()

	if code, _, errs := runCLI("admin", "--admin", api.URL, "ls", "tools"); code != 0 {
		t.Fatalf("code %d: %s", code, errs)
	}
	if code, _, errs := runCLI("admin", "--admin", api.URL, "ls", "tools", "--limit", "0"); code != 0 {
		t.Fatalf("code %d: %s", code, errs)
	}
	// The second call asks for no limit at all: 0 is "every row".
	if len(asked) != 2 || asked[0] != strconv.Itoa(defaultRows) || asked[1] != "" {
		t.Errorf("the limits asked for were %q, want %d then none", asked, defaultRows)
	}
}

func TestHumanBytesOfTheCLI(t *testing.T) {
	for _, tc := range []struct {
		n    int64
		want string
	}{{0, "0 B"}, {1024, "1.0 KiB"}, {100 << 20, "100 MiB"}, {3 << 30, "3.0 GiB"}} {
		if got := humanBytes(tc.n); got != tc.want {
			t.Errorf("humanBytes(%d) = %q, want %q", tc.n, got, tc.want)
		}
	}
}

// An instance whose index cannot be opened serves every request as usual and
// refuses every administrative enumeration with one 503 and one sentence —
// `cleanup` included, which is the pass that would otherwise evict by an
// index that describes a fraction of the store. The message the command adds
// names its own flag: the instance says "walk=1", which is a query parameter
// nobody types.
func TestAdminReportsAnIndexThatIsBeingRebuilt(t *testing.T) {
	up := upstreamServing(t, map[string]string{"/a.txt": "x"})
	data := t.TempDir()
	// One run makes the data directory, so that the store accepts it; then a
	// directory is left where the index file was. It cannot be opened, and it
	// is not the unreadable-file case the index repairs by itself.
	startServe(t, data, up.URL).stop()
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.RemoveAll(filepath.Join(data, index.FileName+suffix)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(data, index.FileName), 0o755); err != nil {
		t.Fatal(err)
	}
	in := startServe(t, data, up.URL)
	if resp, body := in.get("/tools/a.txt"); resp.StatusCode != http.StatusOK || body != "x" {
		t.Fatalf("serving must not depend on the index: %d %q", resp.StatusCode, body)
	}
	for _, args := range [][]string{{"cleanup"}, {"ls", "tools"}, {"purge", "tools", "--all"}} {
		code, _, errs := adminRun(t, in, args...)
		if code != 1 {
			t.Errorf("admin %v: code %d, want 1\n%s", args, code, errs)
		}
		if !strings.Contains(errs, "rebuilt") {
			t.Errorf("admin %v: %q does not say the index is being rebuilt", args, errs)
		}
		if !strings.Contains(errs, "--walk") {
			t.Errorf("admin %v: %q does not name the command's own flag", args, errs)
		}
	}
}

// `admin blobs` prints one line per blob with its reference count (OCI spec
// §9), and tells the operator how to ask for the next page when the answer
// filled the one they asked for.
func TestAdminBlobs(t *testing.T) {
	first, second := strings.Repeat("a", 64), strings.Repeat("b", 64)
	var asked []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/blobs" {
			http.NotFound(w, r)
			return
		}
		asked = append(asked, r.URL.RawQuery)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"source":"index","count":2,"blobs":[` +
			`{"hex":"` + first + `","size":31457280,"references":3,"last_access":"2026-09-24T10:00:00Z"},` +
			`{"hex":"` + second + `","size":1024,"references":1,"last_access":"2026-09-23T08:30:00Z"}]}`))
	}))
	defer api.Close()

	code, out, errs := runCLI("admin", "--admin", api.URL, "blobs", "--limit", "2")
	if code != 0 {
		t.Fatalf("code %d: %s", code, errs)
	}
	for _, want := range []string{
		"HEX", "SIZE", "REFS", "LAST ACCESS",
		first, "30.0 MiB", "2026-09-24T10:00:00Z",
		second, "1.0 KiB",
		"2 blobs, 30.0 MiB held once, referenced 4 times, 60.0 MiB saved",
		"--after " + second,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	if line := lineWith(out, first); !strings.Contains(line, " 3 ") {
		t.Errorf("the reference count is not on the blob's line: %q", line)
	}

	if code, _, errs := runCLI("admin", "--admin", api.URL, "blobs", "--after", first, "--walk"); code != 0 {
		t.Fatalf("code %d: %s", code, errs)
	}
	if len(asked) != 2 || asked[0] != "limit=2" || asked[1] != "after="+first+"&limit=1000&walk=1" {
		t.Errorf("the queries were %q", asked)
	}
	if code, _, _ := runCLI("admin", "--admin", api.URL, "blobs", "extra"); code != 2 {
		t.Errorf("blobs with an argument: code %d, want a usage error", code)
	}
	if _, _, usage := runCLI("admin"); !strings.Contains(usage, "blobs") {
		t.Errorf("the usage text does not name blobs:\n%s", usage)
	}
}

// lineWith returns the first line of text that contains s.
func lineWith(text, s string) string {
	for line := range strings.SplitSeq(text, "\n") {
		if strings.Contains(line, s) {
			return line
		}
	}
	return ""
}
