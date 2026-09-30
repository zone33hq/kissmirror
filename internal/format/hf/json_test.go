package hf

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// A tree page of the Hub, captured 2026-09-28, loses its xetHash members
// and nothing else (AI spec §5.3, U24).
func TestStripXetTreePage(t *testing.T) {
	in := `[{"type":"file","oid":"602b71f15d40ed68c5f96330e3f3175a76a32126","size":445,"path":".gitattributes"},` +
		`{"type":"file","oid":"9507868d1d16957af2283d2e1f170208941c2c59","size":540217,"lfs":{"oid":"9922e8996d0c7e24c7f4e7a5d9c5b7303549f4ee94de0f1138b103014b51be13","size":540217,"pointerSize":131},"xetHash":"75402e74462600f62ca4a08b91c9218f36075860d5f6d7eb07f4c29ed7fa4ad6","path":"pytorch_model.bin"},` +
		`{"type":"directory","oid":"d03ec5ec179df58241d27d55f92a674f5f44197f","size":0,"path":"onnx"}]`
	want := strings.Replace(in, `"xetHash":"75402e74462600f62ca4a08b91c9218f36075860d5f6d7eb07f4c29ed7fa4ad6",`, "", 1)
	got, err := stripXet([]byte(in))
	if err != nil || string(got) != want {
		t.Fatalf("got %s, %v\nwant %s", got, err, want)
	}
}

// Every depth, every spelling of the key, and the last member of an object.
func TestStripXetEverywhere(t *testing.T) {
	for in, want := range map[string]string{
		`{"xetHash":"a"}`:                           `{}`,
		`{"a":1,"xetHash":"a"}`:                     `{"a":1}`,
		`{"a":{"b":[{"xetHash":{"x":[1]},"c":2}]}}`: `{"a":{"b":[{"c":2}]}}`,
		`{"xetHash":"a","k":"<&>"}`:                 `{"k":"<&>"}`,
		`[1.50,-0,1e400,"é",true,null]`:             `[1.50,-0,1e400,"é",true,null]`,
		` {"a" : [ ] } `:                            ` {"a" : [ ] } `, // nothing to strip: byte for byte
		`{"xethash":"kept"}`:                        `{"xethash":"kept"}`,
	} {
		got, err := stripXet([]byte(in))
		if err != nil || string(got) != want {
			t.Errorf("%s: got %s, %v; want %s", in, got, err, want)
		}
	}
	for _, bad := range []string{``, `{`, `{"a":1}{}`, `{"xetHash":}`, strings.Repeat(`[`, 70) + `{"xetHash":1}` + strings.Repeat(`]`, 70), `{"a":1} x`, `{"xet":1`} {
		if _, err := stripXet([]byte(bad)); !errors.Is(err, errJSON) {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

// The captured Link of a tree page gives its cursor; the stored page keeps
// it beside the entries (U11).
func TestTreePage(t *testing.T) {
	link, err := os.ReadFile(filepath.Join("testdata", "tree_link.txt"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := newTreePage([]byte(`[{"type":"file","oid":"x","size":1,"path":"a","xetHash":"h"}]`), strings.TrimSpace(string(link)))
	if err != nil {
		t.Fatal(err)
	}
	p, err := readTreePage(b)
	if err != nil {
		t.Fatal(err)
	}
	if string(p.Entries) != `[{"type":"file","oid":"x","size":1,"path":"a"}]` || !strings.HasPrefix(p.Next, "ZXlKbWFXeGxYMjVoYldV") {
		t.Errorf("page %s, next %q", p.Entries, p.Next)
	}
	if last, _ := newTreePage([]byte(`[]`), ""); !strings.Contains(string(last), `"next":""`) {
		t.Errorf("the last page: %s", last)
	}
	for _, c := range []struct{ body, link string }{
		{`{"error":"x"}`, ""},
		{`[]`, `<https://huggingface.co/api/models/a/b/tree/x?limit=2>; rel="next"`},
		{`[]`, `<https://huggingface.co/api/models/a/b/tree/x?cursor=%3Cbad%3E>; rel="next"`},
	} {
		if _, err := newTreePage([]byte(c.body), c.link); err == nil {
			t.Errorf("%s %s: accepted", c.body, c.link)
		}
	}
	if c, err := nextCursor(`<https://x/a?cursor=abc>; rel="prev", <https://x/a?cursor=def>; rel="next"`); err != nil || c != "def" {
		t.Errorf("two links: %q %v", c, err)
	}
	// Every spelling of the next relation is read, and one that cannot be
	// read fails instead of ending the listing (the final review of Plan U).
	for _, l := range []string{
		`<https://x/a?cursor=def>; rel=next`,
		`<https://x/a?cursor=def>; REL="NEXT"`,
		`<https://x/a?cursor=def>;rel=Next`,
		`  <https://x/a?cursor=def> ; title="p"; rel="next" ; type="x"`,
		`<https://x/a?cursor=def>; rel="next last"`,
		`<https://x/a?cursor=abc>; rel="prev", <https://x/a?cursor=def>; rel=next`,
	} {
		if c, err := nextCursor(l); err != nil || c != "def" {
			t.Errorf("%s: %q %v", l, c, err)
		}
	}
	for _, l := range []string{
		`<https://x/a?limit=2>; rel=next`,
		`<https://x/a?cursor=%3Cbad%3E>; REL=NEXT`,
		`<%zz>; rel=next`,
		`https://x/a?cursor=def; rel=next`,
		`<https://x/a?cursor=abc>; rel="prev", <https://x/a>; rel="Next"`,
	} {
		if c, err := nextCursor(l); !errors.Is(err, errJSON) {
			t.Errorf("%s: %q %v, want errJSON", l, c, err)
		}
	}
	if c, err := nextCursor(`<https://x/a?cursor=abc>; rel="prev"`); err != nil || c != "" {
		t.Errorf("only prev: %q %v", c, err)
	}
}

func TestReadRef(t *testing.T) {
	r, err := readRef([]byte(`{"_id":"66944f1fe0c5c2e493a804f5","id":"meta-llama/Llama-3.1-8B","sha":"d04e592bb4f6aa9cfee91e2e20afa771667e1d4b","gated":"manual"}`))
	if err != nil || r.ID != "meta-llama/Llama-3.1-8B" || !gatedValue(r.Gated) {
		t.Errorf("%+v %v", r, err)
	}
	for _, bad := range []string{`{}`, `{"id":"a/b","sha":"x"}`, `{"id":"../x","sha":"` + sha1Hex + `"}`, `[]`, `{"id":"a/b","sha":"` + strings.ToUpper(sha1Hex) + `"}`} {
		if _, err := readRef([]byte(bad)); err == nil {
			t.Errorf("%s: accepted", bad)
		}
	}
	for v, want := range map[string]bool{`false`: false, ``: false, `null`: false, `"auto"`: true, `"manual"`: true, `true`: true, `"later"`: true} {
		if gatedValue(json.RawMessage(v)) != want {
			t.Errorf("gated %s", v)
		}
	}
}

// A repo is gated when its ref or its info says so (AI spec §8.1, U18):
// a ref that lacks the member, or says false, leaves the decision to the
// info, and the fail-closed reading wins (the review of Plan U, U-I1).
func TestGatedEither(t *testing.T) {
	for _, c := range []struct {
		ref  string
		info bool
		want bool
	}{
		{``, false, false}, {``, true, true},
		{`false`, false, false}, {`false`, true, true},
		{`"auto"`, false, true}, {`"auto"`, true, true},
	} {
		if got := gatedEither(json.RawMessage(c.ref), c.info); got != c.want {
			t.Errorf("ref %q, info %v: %v", c.ref, c.info, got)
		}
	}
}

// The captured info of tiny-random-bert with blobs=true (survey §8.2)
// gives every file's hash and size, the LFS ones by sha256, and its
// directories.
func TestParseInfo(t *testing.T) {
	body, err := os.ReadFile(filepath.Join("testdata", "info_blobs.json"))
	if err != nil {
		t.Fatal(err)
	}
	in, err := parseInfo(body)
	if err != nil {
		t.Fatal(err)
	}
	if in.id != "hf-internal-testing/tiny-random-bert" || in.sha != sha1Hex || in.gated {
		t.Errorf("%s %s %v", in.id, in.sha, in.gated)
	}
	want := map[string]entry{
		"config.json":       {oid: "22ffb3454131a71d4144340befb799c66ad0c670", size: 548},
		"onnx/model.onnx":   {oid: "bd28eaa4d1f8958d46bc9aaaf4b1d399186ae316", size: 449599, sha256: "083459756ab4f6e37a2ebbd0c9ab4cebbda7638d2015958dd2a7ac9047588f93"},
		"pytorch_model.bin": {oid: "9507868d1d16957af2283d2e1f170208941c2c59", size: 540217, sha256: "9922e8996d0c7e24c7f4e7a5d9c5b7303549f4ee94de0f1138b103014b51be13"},
	}
	for p, e := range want {
		if in.files[p] != e {
			t.Errorf("%s: %+v, want %+v", p, in.files[p], e)
		}
	}
	if !in.dirs["onnx"] || in.dirs[""] || in.dirs["config.json"] {
		t.Errorf("dirs %v", in.dirs)
	}
}

// A sibling the mirror could not verify is left out; an info without an id
// or a commit is refused.
func TestParseInfoRefuses(t *testing.T) {
	in, err := parseInfo([]byte(`{"id":"a/b","sha":"` + sha1Hex + `","siblings":[` +
		`{"rfilename":"ok","blobId":"` + sha1Hex + `","size":1},` +
		`{"rfilename":"../x","blobId":"` + sha1Hex + `","size":1},` +
		`{"rfilename":"nosize","blobId":"` + sha1Hex + `"},` +
		`{"rfilename":"badlfs","blobId":"` + sha1Hex + `","size":1,"lfs":{"sha256":"zz","size":1}},` +
		`{"rfilename":"nohash","size":1}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(in.files) != 1 || in.files["ok"].oid != sha1Hex {
		t.Errorf("files %v", in.files)
	}
	for _, bad := range []string{`{}`, `{"id":"a/b"}`, `{"id":"a/b/c","sha":"` + sha1Hex + `"}`, `x`} {
		if _, err := parseInfo([]byte(bad)); err == nil {
			t.Errorf("%s: accepted", bad)
		}
	}
}

// The cache of parsed infos is bounded by bytes (U17): the least recently
// used goes first, and an info heavier than the budget is not kept.
func TestInfoCache(t *testing.T) {
	c := newInfoCache()
	heavy := &info{weight: infoBytes / 3}
	for i := range 4 {
		c.put(infoID{key: string(rune('a' + i))}, heavy)
	}
	if _, ok := c.get(infoID{key: "a"}); ok {
		t.Error("the oldest info is still held past the budget")
	}
	if _, ok := c.get(infoID{key: "d"}); !ok {
		t.Error("the newest info is gone")
	}
	if n, b := c.held(); n != 3 || b > infoBytes {
		t.Errorf("held %d infos, %d bytes", n, b)
	}
	c.put(infoID{key: "huge"}, &info{weight: infoBytes + 1})
	if _, ok := c.get(infoID{key: "huge"}); ok {
		t.Error("an info over the budget is kept")
	}
	if !reflect.DeepEqual(func() int { n, _ := c.held(); return n }(), 3) {
		t.Error("the huge info evicted others")
	}
}

// Two infos too heavy to be held together, asked in turn by many requests
// at once, are parsed once per info at a time, not once per request: the
// requests that find a parse in progress share it (the review of Plan U,
// U-I4). The byte bound is unchanged: the second evicts the first.
func TestInfoParsedOncePerFlight(t *testing.T) {
	c := newInfoCache()
	var reads [2]atomic.Int32
	const callers = 8
	for round := range 3 {
		// A third info, as heavy as the budget, leaves neither held.
		c.put(infoID{key: "z"}, &info{weight: infoBytes})
		var started, done sync.WaitGroup
		started.Add(2 * callers)
		done.Add(2 * callers)
		for i := range 2 * callers {
			k := i % 2
			go func(k int) {
				defer done.Done()
				started.Done()
				in, err := c.load(infoID{key: string(rune('a' + k))}, func() (*info, bool, error) {
					reads[k].Add(1)
					started.Wait()
					// All 2*callers callers have entered load. Wait deterministically for
					// our own flight to have all its waiters joined. The owner isn't counted,
					// so expect callers-1 waiters. Poll with a 5 second deadline.
					deadline := time.Now().Add(5 * time.Second)
					ourID := infoID{key: string(rune('a' + k))}
					for {
						c.mu.Lock()
						fl, ok := c.flights[ourID]
						waitersOK := ok && fl.waiters == callers-1
						c.mu.Unlock()
						if waitersOK {
							break
						}
						if time.Now().After(deadline) {
							t.Errorf("flight %c did not reach expected waiters %d within 5s: exists=%v, waiters=%d",
								rune('a'+k), callers-1, ok, func() int {
									if ok {
										c.mu.Lock()
										defer c.mu.Unlock()
										if fl, ok := c.flights[ourID]; ok {
											return fl.waiters
										}
									}
									return -1
								}())
							return &info{id: "o/m", weight: infoBytes/2 + 1}, true, nil
						}
						runtime.Gosched()
					}
					return &info{id: "o/m", weight: infoBytes/2 + 1}, true, nil
				})
				if err != nil || in.id != "o/m" {
					t.Errorf("load: %v %v", in, err)
				}
			}(k)
		}
		done.Wait()
		for k := range 2 {
			if n := reads[k].Load(); n != int32(round+1) {
				t.Errorf("round %d: info %d parsed %d times in all", round, k, n)
			}
		}
		if _, b := c.held(); b > infoBytes {
			t.Errorf("held %d bytes", b)
		}
	}
}

// The weight the info cache's bound counts is honest (U17): what a parsed
// info of 100 000 files holds in memory is not far above it (the review of
// Plan U measured x1.25).
func TestInfoWeightBoundsItsHeap(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"id":"org/big","sha":"` + sha1Hex + `","gated":false,"siblings":[`)
	const n = 100000
	for i := 0; i < n; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"rfilename":"data/part-%02d/shard-%08d.parquet","blobId":"%040x","size":%d,"lfs":{"sha256":"%064x","size":%d,"pointerSize":134}}`, i%50, i, i, i, i, i)
	}
	b.WriteString("]}")
	doc := []byte(b.String())
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	t0 := time.Now()
	in, err := parseInfo(doc)
	t.Logf("parse took %v", time.Since(t0))
	if err != nil {
		t.Fatal(err)
	}
	runtime.GC()
	runtime.ReadMemStats(&after)
	held := int64(after.HeapAlloc) - int64(before.HeapAlloc)
	t.Logf("%d files: weight %d, heap %d (x%.2f), document %d", len(in.files), in.weight, held, float64(held)/float64(in.weight), len(doc))
	if float64(held) > 1.5*float64(in.weight) {
		t.Errorf("the heap holds %.2f times the weight the bound counts", float64(held)/float64(in.weight))
	}
	runtime.KeepAlive(in)
	runtime.KeepAlive(doc)
}

// stripXet rejects invalid UTF-8 (the Hub always sends valid UTF-8; the
// fast path checks and the slow path re-encodes), and its output is at most
// twice the input (U+2028/U+2029 become 6-byte escape sequences).
func TestStripXetInvalidUTF8(t *testing.T) {
	// Invalid UTF-8 is refused on the fast path.
	bad := []byte{0xFF}
	if _, err := stripXet(bad); !errors.Is(err, errJSON) {
		t.Errorf("fast path: invalid UTF-8 accepted")
	}
	// Invalid UTF-8 is refused on the slow path (contains "xet" but invalid).
	bad2 := []byte(`{"xet":1} ` + string([]byte{0xFF}))
	if _, err := stripXet(bad2); !errors.Is(err, errJSON) {
		t.Errorf("slow path: invalid UTF-8 accepted")
	}
	// A document full of U+2028 with an xetHash member expands (each U+2028
	// becomes  , 6 bytes) but stays within 2x: 1000 bytes → 6000 bytes
	// for the escaping, plus overhead.
	u2028 := strings.Repeat(" ", 100)
	in := `{"xetHash":"x","d":"` + u2028 + `"}`
	out, err := stripXet([]byte(in))
	if err != nil {
		t.Fatalf("valid UTF-8 rejected: %v", err)
	}
	if len(out) > 2*len(in) {
		t.Errorf("output %d bytes, want ≤ 2×input %d", len(out), len(in))
	}
	if strings.Contains(string(out), "xetHash") {
		t.Errorf("xetHash member remains in output: %s", out)
	}
}

// A parse that panics does not leave its flight open (the re-review of Plan
// U, R-M1): the request that ran it panics on, which the server's recoverer
// answers as it does any handler's panic, and every request that waited for
// it, and every later one, is answered instead of blocking for good.
func TestAPanickingParseReleasesItsFlight(t *testing.T) {
	c := newInfoCache()
	id := infoID{key: "p"}
	started := make(chan struct{})
	release := make(chan struct{})
	owner := make(chan any, 1)
	go func() {
		defer func() { owner <- recover() }()
		c.load(id, func() (*info, bool, error) {
			close(started)
			<-release
			panic("a parse on data never fuzzed")
		})
	}()
	<-started
	waited := make(chan error, 1)
	go func() {
		_, err := c.load(id, func() (*info, bool, error) { return nil, false, errors.New("the waiter ran its own parse") })
		waited <- err
	}()
	// Wait deterministically for the waiter to join the flight. The owner's
	// flight is created immediately; the waiter then calls load() and joins
	// it, incrementing its waiters count from 0 to 1. Poll with a 5 second deadline.
	deadline := time.Now().Add(5 * time.Second)
	for {
		c.mu.Lock()
		fl, ok := c.flights[id]
		hasWaiter := ok && fl.waiters == 1
		c.mu.Unlock()
		if hasWaiter {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("waiter did not join the flight within 5s: flight exists=%v, waiters=%d",
				ok, func() int {
					if ok {
						c.mu.Lock()
						defer c.mu.Unlock()
						if fl, ok := c.flights[id]; ok {
							return fl.waiters
						}
					}
					return -1
				}())
		}
		runtime.Gosched()
	}
	close(release)
	select {
	case v := <-owner:
		if v == nil {
			t.Error("the request that ran the parse did not panic")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the request that ran the parse never returned")
	}
	select {
	case err := <-waited:
		if err == nil || !strings.Contains(err.Error(), "panicked") {
			t.Errorf("the waiter: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a waiter of the panicked parse is still blocked")
	}
	done := make(chan error, 1)
	go func() {
		_, err := c.load(id, func() (*info, bool, error) { return &info{id: "o/m"}, true, nil })
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("a later load: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a later load of the id is blocked")
	}
}
