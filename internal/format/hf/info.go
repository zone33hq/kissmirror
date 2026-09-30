package hf

import (
	"container/list"
	"encoding/json"
	"fmt"
	"path"
	"sync"
)

// infoBytes bounds the parsed infos held in memory (survey U17, ruled a
// constant): 64 MiB of entries, counted in bytes. A parsed info is what
// answers every HEAD, every file's hash and size and every EntryNotFound
// of a commit without an upstream request (survey U1); a repo of 28 000
// files, the largest met on the Hub, is about 5 MiB of it.
const infoBytes = 64 << 20

// infoEntries bounds their number as well: a thousand small repos cost
// little, and the bound keeps the map small whatever they weigh.
const infoEntries = 4096

// entry is one file of a commit (survey U1): what the entry object of AI
// spec §6.1 held, read from the info the Hub gives with blobs=true.
type entry struct {
	oid    string // the git blob sha1
	size   int64
	sha256 string // the LFS or Xet file's sha256, "" for another file
}

// lfs reports whether the file is an LFS or Xet file.
func (e entry) lfs() bool { return e.sha256 != "" }

// info is a commit's info, parsed: its canonical id and commit, whether the
// repo was gated at that commit, and its files and directories.
type info struct {
	id, sha string
	gated   bool
	files   map[string]entry
	dirs    map[string]bool // every directory holding a file, "" excluded
	weight  int64
}

// rawInfo is what the mirror reads of the Hub's info. Everything else is
// served as the Hub wrote it and read by nobody here.
type rawInfo struct {
	ID       string          `json:"id"`
	SHA      string          `json:"sha"`
	Gated    json.RawMessage `json:"gated"`
	Siblings []struct {
		Name   string `json:"rfilename"`
		BlobID string `json:"blobId"`
		Size   *int64 `json:"size"`
		LFS    *struct {
			SHA256 string `json:"sha256"`
			Size   *int64 `json:"size"`
		} `json:"lfs"`
	} `json:"siblings"`
}

// parseInfo reads an info fetched with blobs=true. A sibling whose name
// could not be asked for, or whose hash or size is missing, is left out:
// a file the mirror cannot verify is a file it does not serve, and a 404 is
// the safe answer for it. An info that names no valid id or commit is not
// an info.
func parseInfo(body []byte) (*info, error) {
	var raw rawInfo
	if err := json.Unmarshal(body, &raw); err != nil || !validID(raw.ID) || !isCommit(raw.SHA) {
		return nil, fmt.Errorf("%w: an info must name a repo id and a commit", errJSON)
	}
	in := &info{id: raw.ID, sha: raw.SHA, gated: gatedValue(raw.Gated), files: map[string]entry{}, dirs: map[string]bool{}}
	in.weight = int64(len(raw.ID) + len(raw.SHA) + 128)
	for _, s := range raw.Siblings {
		if !validPath(s.Name) || !isHex(s.BlobID, 40) || s.Size == nil || *s.Size < 0 {
			continue
		}
		e := entry{oid: s.BlobID, size: *s.Size}
		if s.LFS != nil {
			if !isHex(s.LFS.SHA256, 64) || s.LFS.Size == nil || *s.LFS.Size < 0 {
				continue
			}
			e.sha256, e.size = s.LFS.SHA256, *s.LFS.Size
		}
		if _, dup := in.files[s.Name]; dup {
			continue
		}
		in.files[s.Name] = e
		in.weight += int64(len(s.Name)) + 160
		for d := path.Dir(s.Name); d != "." && !in.dirs[d]; d = path.Dir(d) {
			in.dirs[d] = true
			in.weight += int64(len(d)) + 48
		}
	}
	return in, nil
}

// infoID names a parsed info in the cache: the stored object it was read
// from. The object is immutable (a commit's info), so its key is enough.
type infoID struct{ repo, upstream, key string }

// infoCache holds parsed infos, least recently used first out, bounded by
// infoEntries and infoBytes. An info heavier than the whole budget is not
// kept: it is parsed again for each request, which is slow and correct.
type infoCache struct {
	mu    sync.Mutex
	bytes int64
	order *list.List // front is the most recently used
	items map[infoID]*list.Element
	// flights are the parses in progress (load).
	flights map[infoID]*parseFlight
}

type infoItem struct {
	id infoID
	in *info
}

func newInfoCache() *infoCache {
	return &infoCache{order: list.New(), items: map[infoID]*list.Element{}, flights: map[infoID]*parseFlight{}}
}

func (c *infoCache) get(id infoID) (*info, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[id]
	if !ok {
		return nil, false
	}
	c.order.MoveToFront(el)
	return el.Value.(*infoItem).in, true
}

func (c *infoCache) put(id infoID, in *info) {
	if in.weight > infoBytes {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[id]; ok {
		c.order.MoveToFront(el)
		return // the same immutable object, parsed twice
	}
	c.items[id] = c.order.PushFront(&infoItem{id: id, in: in})
	c.bytes += in.weight
	for c.order.Len() > infoEntries || c.bytes > infoBytes {
		last := c.order.Back()
		it := last.Value.(*infoItem)
		c.order.Remove(last)
		delete(c.items, it.id)
		c.bytes -= it.in.weight
	}
}

// held is what the cache holds, in bytes.
func (c *infoCache) held() (int, int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.order.Len(), c.bytes
}

// load is the parsed info id names: the one held, or the one read gives,
// which it keeps in the cache when read says so. Concurrent callers for one
// id share one read (the review of Plan U, U-I4): an info too heavy to stay
// held beside another is parsed once per flight, not once per request, so
// that requests alternating between two such repos cost one parse each at
// a time, not a parse of up to 64 MiB per request. The byte bound is
// unchanged; the flights last as long as a parse and are keyed by the
// stored objects the requests name, so they are few.
//
// A read that panics closes its flight all the same (the re-review of Plan
// U, R-M1): the callers that waited for it get an error, and the caller
// that ran it panics on, which the server's recoverer logs with its stack
// and answers as it does any handler's panic. Left open, the flight would
// block every later request for the info for good.
func (c *infoCache) load(id infoID, read func() (in *info, keep bool, err error)) (*info, error) {
	c.mu.Lock()
	if el, ok := c.items[id]; ok {
		c.order.MoveToFront(el)
		c.mu.Unlock()
		return el.Value.(*infoItem).in, nil
	}
	if fl, ok := c.flights[id]; ok {
		fl.waiters++
		c.mu.Unlock()
		<-fl.done
		return fl.in, fl.err
	}
	fl := &parseFlight{done: make(chan struct{})}
	c.flights[id] = fl
	c.mu.Unlock()
	defer func() {
		if v := recover(); v != nil {
			fl.in, fl.err = nil, fmt.Errorf("hf: parsing the info panicked: %v", v)
			c.release(id, fl)
			panic(v)
		}
		c.release(id, fl)
	}()

	in, keep, err := read()
	if err == nil && keep {
		c.put(id, in)
	}
	fl.in, fl.err = in, err
	return in, err
}

// release ends a flight: later callers read the cache or start their own,
// and the ones waiting get what the flight got.
func (c *infoCache) release(id infoID, fl *parseFlight) {
	c.mu.Lock()
	delete(c.flights, id)
	c.mu.Unlock()
	close(fl.done)
}

// parseFlight is one parse of an info, shared by the callers that asked
// for it while it ran. Tests read waiters to detect when all concurrent
// callers have joined the flight.
type parseFlight struct {
	done    chan struct{}
	in      *info
	err     error
	waiters int // incremented when a caller joins, read by tests
}
