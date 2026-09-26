package apk

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
)

// entry is what a table keeps of one package an index lists (apk spec
// §4.3): what the verifier checks the file against, and the package's name
// and architecture, which PackageName and the firewall step read (§6).
type entry struct {
	name, arch string
	size       int64
	sum        [20]byte // the SHA-1 of the control member (Q1)
}

// table maps the file name of each package an index lists, <P>-<V>.apk, to
// its entry.
type table map[string]entry

// entryCost is what an entry costs the LRU besides its strings: its size
// and its checksum.
const entryCost = 8 + 20

// errNoAPKINDEX is an index file with no APKINDEX in any of its members.
var errNoAPKINDEX = errors.New("apk: no APKINDEX in the index file")

// errIndexTextBound is an index that inflates past its bound (§4.3).
var errIndexTextBound = errors.New("apk: the index inflates past its bound")

// parseIndex reads an APKINDEX.tar.gz into a table, starting from cost and
// within budget (apk spec §4.3).
//
// The file is a concatenation of gzip members: a signature, then the tar of
// DESCRIPTION and APKINDEX. The members are read one at a time, each as its
// own tar, until the one that holds APKINDEX, so that an unsigned index
// (one member) reads too, and a signature tar ending with or without its
// end-of-archive blocks makes no difference.
//
// Inflation is bounded at indexTextBound(budget) bytes over every member: an
// index past it is not a lookup source (errIndexTextBound), whatever it
// lists before. Entries are added while the table costs no more than
// budget; once an entry causes the cost to exceed the budget, it is still
// added, and no further one is. The table is then larger than the whole
// LRU, so lookups.put does not keep it: it remembers the index as oversize
// instead, and every package it lists, not only the ones past that point,
// is proxied as unlisted from the next miss on, since a remembered oversize
// index answers straight from that memory, without parsing it again
// (lookups.load), rather than a huge or hostile index being held whole in
// memory or re-inflated on every miss.
//
// unusable counts the stanzas kept out of the table: no S, a C that is not
// a Q1, no P or no V.
func parseIndex(rd io.Reader, cost, budget int64) (t table, total int64, unusable int, err error) {
	br := bufio.NewReader(rd)
	zr, err := gzip.NewReader(br)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("apk: the index is not gzip: %w", err)
	}
	text := &boundedText{left: indexTextBound(budget)}
	for {
		zr.Multistream(false)
		text.r = zr
		tr := tar.NewReader(text)
		for {
			hdr, err := tr.Next()
			if errors.Is(err, errIndexTextBound) {
				return nil, 0, 0, err
			}
			if err != nil {
				// The member's tar has ended, with or without its
				// end-of-archive blocks, or is not a tar: the next member
				// may hold APKINDEX.
				break
			}
			if hdr.Name == "APKINDEX" {
				// Reject sparse entries with fabricated sizes past the bound
				// (apk spec §4.3). Go's archive/tar synthesizes their zeros
				// without consuming the gzip stream, so boundedText's count
				// says nothing about what reads see.
				if hdr.Size > text.left {
					return nil, 0, 0, errIndexTextBound
				}
				return parseStanzas(io.LimitReader(tr, text.left), cost, budget)
			}
		}
		// Drain what is left of the member, so that the next one starts
		// where it ends.
		if _, err := io.Copy(io.Discard, text); err != nil {
			if errors.Is(err, errIndexTextBound) {
				return nil, 0, 0, err
			}
			return nil, 0, 0, fmt.Errorf("apk: the index does not inflate: %w", err)
		}
		switch err := zr.Reset(br); {
		case errors.Is(err, io.EOF):
			return nil, 0, 0, errNoAPKINDEX
		case err != nil:
			return nil, 0, 0, fmt.Errorf("apk: the index does not inflate: %w", err)
		}
	}
}

// stanza is the fields of one package the reader keeps.
type stanza struct {
	p, v, a, c string
	s          int64
	hasS       bool
}

// maxLine is how much of a line the reader looks at. The fields it keeps are
// short; a longer line (a D: of many dependencies) is read past, not held.
const maxLine = 4 << 10

// parseStanzas reads the APKINDEX text: stanzas separated by a blank line,
// one <letter>:<value> per line, CRLF or LF.
func parseStanzas(r io.Reader, cost, budget int64) (table, int64, int, error) {
	t := table{}
	unusable := 0
	full := false
	archs := map[string]string{} // one string per architecture, not one per entry
	var s stanza
	add := func() {
		defer func() { s = stanza{} }()
		if s == (stanza{}) || full {
			return
		}
		sum, ok := parseQ1(s.c)
		if !ok || !s.hasS || s.p == "" || s.v == "" {
			unusable++
			return
		}
		name := s.p + "-" + s.v + ".apk"
		if _, dup := t[name]; !dup {
			cost += int64(len(name)+len(s.p)+len(s.a)) + entryCost
		}
		a, ok := archs[s.a]
		if !ok {
			a = s.a
			archs[a] = a
		}
		t[name] = entry{name: s.p, arch: a, size: s.s, sum: sum}
		full = cost > budget
	}
	br := bufio.NewReaderSize(r, maxLine)
	for {
		line, err := readLine(br)
		if len(line) == 0 && err == nil {
			add()
			continue
		}
		if len(line) >= 2 && line[1] == ':' {
			val := string(line[2:])
			switch line[0] {
			case 'P':
				s.p = val
			case 'V':
				s.v = val
			case 'A':
				s.a = val
			case 'C':
				s.c = val
			case 'S':
				n, perr := strconv.ParseInt(val, 10, 64)
				s.s, s.hasS = n, perr == nil && n >= 0
			}
		}
		switch {
		case errors.Is(err, io.EOF):
			add()
			return t, max(cost, 0), unusable, nil
		case errors.Is(err, errIndexTextBound):
			return nil, 0, 0, err
		case err != nil:
			return nil, 0, 0, fmt.Errorf("apk: the index does not inflate: %w", err)
		}
	}
}

// readLine returns the next line without its end, CR included, and at most
// maxLine bytes of it. At the end of the text it returns what is left, with
// io.EOF.
func readLine(br *bufio.Reader) ([]byte, error) {
	line, err := br.ReadSlice('\n')
	if errors.Is(err, bufio.ErrBufferFull) {
		// A long line: its start is kept, the rest read past.
		line = bytes.Clone(line)
		for errors.Is(err, bufio.ErrBufferFull) {
			_, err = br.ReadSlice('\n')
		}
	}
	line = bytes.TrimSuffix(line, []byte("\n"))
	line = bytes.TrimSuffix(line, []byte("\r"))
	return line, err
}

// indexTextBound is how much an index inflates to for a table of budget
// bytes (apk spec §4.3): 16 times it, 1 GiB at the default apk.index_cache,
// and at least 1 MiB. Wolfi's APKINDEX, the largest of the presets,
// inflates to about 40 MB for a table of about 10 MB.
func indexTextBound(budget int64) int64 {
	if budget > math.MaxInt64/16 {
		return math.MaxInt64
	}
	return max(16*budget, 1<<20)
}

// boundedText reads inflated bytes up to left, over every member. Once they
// are read, a byte past them fails with errIndexTextBound; a text that ends
// exactly at the bound ends as it would unbounded.
type boundedText struct {
	r    io.Reader
	left int64
}

func (b *boundedText) Read(p []byte) (int, error) {
	if b.left <= 0 {
		var one [1]byte
		if n, err := io.ReadFull(b.r, one[:]); n == 0 {
			return 0, err
		}
		return 0, errIndexTextBound
	}
	if int64(len(p)) > b.left {
		p = p[:b.left]
	}
	n, err := b.r.Read(p)
	b.left -= int64(n)
	return n, err
}
