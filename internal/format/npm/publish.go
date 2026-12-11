package npm

import (
	"bufio"
	"bytes"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"strings"

	"github.com/zone33hq/kissmirror/internal/upstream"
)

// The bounds of a PUT /<name> body (Plan R ruling R15, survey §5). The body
// is a client's, as hostile as upstream data: each of these bounds what one
// request can make the server read, hold or do.
const (
	// MaxPublishJSON is the most bytes of a publish body's JSON held in
	// memory: all of it but the attachment's data, which is streamed.
	MaxPublishJSON = 8 << 20
	// MaxMetaPut is the largest metadata PUT (a deprecate or an unpublish),
	// whose body is a packument the client read from the server and sends
	// back: the largest packument the server renders (upstream.MaxPage,
	// 64 MiB).
	MaxMetaPut = upstream.MaxPage
	// MaxJSONString is the longest string of the body, its escapes
	// included, but for the attachment's data: a readme may be one.
	MaxJSONString = 1 << 20
	// maxJSONDepth is how deep the body may nest objects and arrays.
	maxJSONDepth = 64
	// maxJSONMembers is the most members of one of the body's objects: the
	// versions of a package, and the time of a packument sent back, which
	// has two members more than it has versions.
	maxJSONMembers = maxPackageVersions + 16
	// publishOverhead is what a publish body may hold besides the base64 of
	// its tarball.
	publishOverhead = 16 << 20
)

// MaxPublishBody is the largest publish body for a repo whose max_upload
// is maxUpload (ruling R15): the base64 of a tarball of maxUpload bytes,
// and publishOverhead for the rest.
func MaxPublishBody(maxUpload int64) int64 {
	return (maxUpload+2)/3*4 + publishOverhead
}

// MaxPutBody is the largest body a PUT /<name> may declare before it is
// read: a publish, or a metadata PUT, which cannot be told apart before
// the body is read.
func MaxPutBody(maxUpload int64) int64 { return max(MaxPublishBody(maxUpload), MaxMetaPut) }

// ErrTarballWrite wraps an error of the writer ReadPut decodes the tarball
// into: neither a refusal nor the body's failure.
var ErrTarballWrite = errors.New("npm: writing the tarball")

// Put is the body of a PUT /<name> as ReadPut read it: a publish, or a
// metadata PUT (npm deprecate, undeprecate and unpublish send the
// packument back without _attachments, survey §3.4, §3.5).
type Put struct {
	// Publish is the publish the body is; nil for a metadata PUT.
	Publish *Publish
	// Doc is the body's JSON, valid, with the attachment's data left out
	// ("" in its place) and the space between its tokens dropped: for a
	// metadata PUT, what ParseMetaPut reads.
	Doc []byte
}

// Publish is a publish body, checked (ruling R15): one version of one
// package, one dist-tag naming it, one tarball, which went to the writer
// ReadPut was given.
type Publish struct {
	// Name is the package: the URL's, the body's name and _id, and the
	// version manifest's name, all one; valid for a new package.
	Name string
	// Version is the one version, strict and canonical semver without
	// build metadata.
	Version string
	// Tag is the one dist-tag, which the body sets to Version.
	Tag string
	// Access is the body's access: "", "public" or "restricted". The
	// server does not act on it (a hosted repo's reads are its own).
	Access string
	// Manifest is the version manifest as sent, a JSON object whose
	// members have unique names.
	Manifest []byte
	// Readme is the version's readme, else the body's (yarn sends it
	// there), else "".
	Readme string
	// Attachment is the attachment's name as sent. It is not the key: the
	// server names the tarball itself (ruling R1).
	Attachment string
	// Size and the digests are the decoded tarball's, which the version
	// manifest's dist.integrity and dist.shasum were checked against.
	Size                 int64
	SHA1, SHA256, SHA512 string
}

// ReadPut reads the body of a PUT /<name>, name being the package the URL
// names, as a stream (ruling R15), whatever the order of its members: yarn
// sends _attachments before versions (survey §3.2). The attachment's
// base64 data is decoded straight into tarball as it arrives, and hashed
// (sha1, sha256, sha512) on the way; everything else is held, bounded.
//
// A body with an _attachments member is a publish, and is checked as one:
//
//   - the body is at most MaxPublishBody(maxUpload) bytes, its JSON but the
//     data at most MaxPublishJSON, the tarball at most maxUpload (413);
//   - it nests at most 64 deep, its objects hold at most maxJSONMembers
//     members, its strings but the data hold at most MaxJSONString bytes;
//   - it has exactly one attachment, whose name ends in .tgz (a .sigstore
//     one is provenance, which is not supported), whose data is standard
//     base64 with its padding, with no escape but "\/", and whose length
//     is the size decoded;
//   - its name and _id are the URL's name, which is valid for a new
//     package (CheckNewName); it has exactly one version, which
//     CheckPublishVersion accepts, whose manifest names the package and the
//     version (and name@version as its _id, when it has one) and has no
//     member twice; exactly one dist-tag, which CheckTagName accepts,
//     naming that version; an access that is null, public or restricted;
//   - the manifest's dist.integrity has a sha512 and dist.shasum a sha1,
//     each the decoded tarball's (hosted spec §8.3).
//
// A body without one is a metadata PUT, of at most MaxMetaPut bytes, with
// the same bounds on its nesting, members and strings: ReadPut returns
// its Doc for ParseMetaPut.
//
// Every refusal is a *Refusal (ErrRefused). An error that is not is the
// body's own (a client that went away mid-body, an idle timeout), or the
// tarball writer's, which wraps ErrTarballWrite.
func ReadPut(body io.Reader, name string, tarball io.Writer, maxUpload int64) (*Put, error) {
	p := &putReader{
		r:         bufio.NewReaderSize(body, 64<<10),
		limit:     MaxPutBody(maxUpload),
		docLimit:  MaxMetaPut,
		maxUpload: maxUpload,
		tarball:   tarball,
		sha1:      sha1.New(),
		sha256:    sha256.New(),
		sha512:    sha512.New(),
	}
	if err := p.document(); err != nil {
		return nil, err
	}
	if !json.Valid(p.doc) {
		return nil, badRequest("the body is not valid JSON")
	}
	put := &Put{Doc: p.doc}
	if !p.publishing {
		return put, nil
	}
	pub, err := p.publish(name)
	if err != nil {
		return nil, err
	}
	put.Publish = pub
	return put, nil
}

// putReader is the state of ReadPut.
type putReader struct {
	r        *bufio.Reader
	n        int64 // the body's bytes read
	limit    int64 // the most the body may hold
	doc      []byte
	docLimit int
	// publishing is set once the body has an _attachments member: the
	// bounds of a publish apply from then on.
	publishing bool
	maxUpload  int64
	tarball    io.Writer
	// names are the attachments' names, streams the data strings streamed,
	// size the bytes decoded.
	names   []string
	streams int
	size    int64

	sha1, sha256, sha512 hash.Hash
}

// errEnd is a body that ended inside its JSON.
func errEnd() error { return badRequest("the body is not valid JSON: it ends too soon") }

// next reads one byte of the body.
func (p *putReader) next() (byte, error) {
	c, err := p.r.ReadByte()
	if err != nil {
		return 0, p.bodyErr(err)
	}
	if p.n++; p.n > p.limit {
		return 0, p.tooLong()
	}
	return c, nil
}

// back gives back the byte next read last.
func (p *putReader) back() {
	_ = p.r.UnreadByte()
	p.n--
}

// bodyErr is err, from reading the body: a clean end is a body whose JSON
// is cut short (its declared length was all there was), any other error
// is the body's.
func (p *putReader) bodyErr(err error) error {
	if err == io.EOF {
		return errEnd()
	}
	return fmt.Errorf("npm: reading the body: %w", err)
}

// tooLong is the refusal of a body longer than it may be.
func (p *putReader) tooLong() error {
	if p.publishing {
		return tooLarge("the publish body is larger than %d bytes, for a max_upload of %d", p.limit, p.maxUpload)
	}
	return tooLarge("the body is larger than %d bytes", p.limit)
}

// emit appends b to the document held.
func (p *putReader) emit(b ...byte) error {
	if p.doc = append(p.doc, b...); len(p.doc) > p.docLimit {
		return p.docTooLarge()
	}
	return nil
}

func (p *putReader) docTooLarge() error {
	if p.publishing {
		return tooLarge("the publish body's JSON, its tarball left out, is larger than %d bytes", p.docLimit)
	}
	return tooLarge("the body is larger than %d bytes", p.docLimit)
}

// space reads past JSON whitespace and returns the byte after it.
func (p *putReader) space() (byte, error) {
	for {
		c, err := p.next()
		if err != nil {
			return 0, err
		}
		switch c {
		case ' ', '\t', '\n', '\r':
		default:
			return c, nil
		}
	}
}

// document reads the whole body: one object, then nothing but space.
func (p *putReader) document() error {
	c, err := p.space()
	if err != nil {
		return err
	}
	if c != '{' {
		return badRequest("the body is not a JSON object")
	}
	if err := p.object(1, func(key []byte, c byte) error {
		if keyIs(key, "_attachments") {
			return p.attachments(c)
		}
		return p.value(c, 1)
	}); err != nil {
		return err
	}
	for {
		c, err := p.r.ReadByte()
		switch {
		case err == io.EOF:
			return nil
		case err != nil:
			return p.bodyErr(err)
		}
		if p.n++; p.n > p.limit {
			return p.tooLong()
		}
		switch c {
		case ' ', '\t', '\n', '\r':
		default:
			return badRequest("the body has more after its JSON object")
		}
	}
}

// value reads the value that starts with c, at depth: the depth of the
// object or array holding it.
func (p *putReader) value(c byte, depth int) error {
	switch c {
	case '{':
		return p.object(depth+1, func(_ []byte, c byte) error { return p.value(c, depth+1) })
	case '[':
		return p.array(depth + 1)
	case '"':
		return p.str()
	}
	return p.scalar(c)
}

// object reads an object whose '{' was read, at depth; member reads the
// value of each member from its first byte, c, given its key as written.
func (p *putReader) object(depth int, member func(key []byte, c byte) error) error {
	if depth > maxJSONDepth {
		return badRequest("the body nests more than %d levels deep", maxJSONDepth)
	}
	if err := p.emit('{'); err != nil {
		return err
	}
	c, err := p.space()
	if err != nil {
		return err
	}
	if c == '}' {
		return p.emit('}')
	}
	for n := 1; ; n++ {
		if n > maxJSONMembers {
			return badRequest("an object of the body has more than %d members", maxJSONMembers)
		}
		if c != '"' {
			return badRequest("the body is not valid JSON")
		}
		at := len(p.doc)
		if err := p.str(); err != nil {
			return err
		}
		key := p.doc[at:]
		if c, err = p.space(); err != nil {
			return err
		}
		if c != ':' {
			return badRequest("the body is not valid JSON")
		}
		if err := p.emit(':'); err != nil {
			return err
		}
		if c, err = p.space(); err != nil {
			return err
		}
		// key is a slice of the document, which member's appends may move:
		// a copy is what member reads.
		if err := member(bytes.Clone(key), c); err != nil {
			return err
		}
		if c, err = p.space(); err != nil {
			return err
		}
		switch c {
		case ',':
			if err := p.emit(','); err != nil {
				return err
			}
			if c, err = p.space(); err != nil {
				return err
			}
		case '}':
			return p.emit('}')
		default:
			return badRequest("the body is not valid JSON")
		}
	}
}

// array reads an array whose '[' was read, at depth.
func (p *putReader) array(depth int) error {
	if depth > maxJSONDepth {
		return badRequest("the body nests more than %d levels deep", maxJSONDepth)
	}
	if err := p.emit('['); err != nil {
		return err
	}
	c, err := p.space()
	if err != nil {
		return err
	}
	if c == ']' {
		return p.emit(']')
	}
	for {
		if err := p.value(c, depth); err != nil {
			return err
		}
		if c, err = p.space(); err != nil {
			return err
		}
		switch c {
		case ',':
			if err := p.emit(','); err != nil {
				return err
			}
			if c, err = p.space(); err != nil {
				return err
			}
		case ']':
			return p.emit(']')
		default:
			return badRequest("the body is not valid JSON")
		}
	}
}

// str reads a string whose opening quote was read, as written. Whether its
// escapes are valid is json.Valid's question, once the body is read.
func (p *putReader) str() error {
	if err := p.emit('"'); err != nil {
		return err
	}
	for n := 0; ; n++ {
		if n > MaxJSONString {
			return tooLarge("a string of the body is longer than %d bytes", MaxJSONString)
		}
		c, err := p.next()
		if err != nil {
			return err
		}
		if err := p.emit(c); err != nil {
			return err
		}
		switch c {
		case '"':
			return nil
		case '\\':
			c, err := p.next()
			if err != nil {
				return err
			}
			if err := p.emit(c); err != nil {
				return err
			}
			n++
		}
	}
}

// scalar reads a number, true, false or null that starts with c, up to the
// byte that ends it, which it gives back.
func (p *putReader) scalar(c byte) error {
	for {
		switch {
		case c == ',' || c == '}' || c == ']' || c == ' ' || c == '\t' || c == '\n' || c == '\r':
			p.back()
			return nil
		case 'a' <= c && c <= 'z', '0' <= c && c <= '9', c == '-', c == '+', c == '.', c == 'E':
		default:
			return badRequest("the body is not valid JSON")
		}
		if err := p.emit(c); err != nil {
			return err
		}
		var err error
		if c, err = p.next(); err != nil {
			return err
		}
	}
}

// attachments reads the value of _attachments, which starts with c. From
// here on the body is a publish, and a publish's bounds apply.
func (p *putReader) attachments(c byte) error {
	if !p.publishing {
		p.publishing = true
		p.docLimit = MaxPublishJSON
		if len(p.doc) > p.docLimit {
			return p.docTooLarge()
		}
		if p.limit = MaxPublishBody(p.maxUpload); p.n > p.limit {
			return p.tooLong()
		}
	}
	if c != '{' {
		return p.value(c, 1)
	}
	return p.object(2, func(key []byte, c byte) error {
		name := keyText(key)
		switch {
		case strings.HasSuffix(name, ".sigstore"):
			return badRequest("provenance is not supported: the publish carries %.100q", name)
		case len(p.names) > 0:
			return badRequest("a publish carries exactly one attachment, its tarball: this one has %.100q and %.100q", p.names[0], name)
		case !strings.HasSuffix(name, ".tgz"):
			return badRequest("the attachment %.100q is not a .tgz tarball", name)
		}
		p.names = append(p.names, name)
		if c != '{' {
			return p.value(c, 2)
		}
		return p.object(3, func(key []byte, c byte) error {
			if c == '"' && keyIs(key, "data") {
				return p.data()
			}
			return p.value(c, 3)
		})
	})
}

// dataChunk is how many base64 characters data decodes at once: a multiple
// of 4.
const dataChunk = 64 << 10

// base64Std is the alphabet of standard base64.
var base64Std = func() (t [256]bool) {
	for _, c := range []byte("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/") {
		t[c] = true
	}
	return t
}()

// data reads the attachment's data, a string whose opening quote was read,
// decoding its base64 into the tarball writer and the hashes as it
// arrives, in chunks: what it holds is one chunk, whatever the tarball's
// size. The document gets "" in its place. The only escape it allows is
// "\/", which JSON may write for a "/" and base64 has; padding is allowed
// only at the end, and required.
func (p *putReader) data() error {
	if p.streams++; p.streams > 1 {
		return badRequest("the attachment has more than one data member")
	}
	if err := p.emit('"', '"'); err != nil {
		return err
	}
	pending := make([]byte, 0, dataChunk)
	out := make([]byte, base64.StdEncoding.DecodedLen(dataChunk))
	sink := io.MultiWriter(p.sha1, p.sha256, p.sha512)
	padded, escaped := false, false
	flush := func() error {
		if len(pending) == 0 {
			return nil
		}
		if padded {
			return badRequest("the attachment's data has more after its base64 padding")
		}
		n, err := base64.StdEncoding.Strict().Decode(out, pending)
		if err != nil {
			return badRequest("the attachment's data is not standard base64: %v", err)
		}
		padded = pending[len(pending)-1] == '='
		pending = pending[:0]
		if p.size+int64(n) > p.maxUpload {
			return tooLarge("the tarball is larger than the repo's max_upload, %d bytes", p.maxUpload)
		}
		p.size += int64(n)
		_, _ = sink.Write(out[:n]) // a hash never fails
		if _, err := p.tarball.Write(out[:n]); err != nil {
			return fmt.Errorf("%w: %w", ErrTarballWrite, err)
		}
		return nil
	}
	for {
		chunk, err := p.r.ReadSlice('"')
		if p.n += int64(len(chunk)); p.n > p.limit {
			return p.tooLong()
		}
		end := err == nil
		switch {
		case end:
			chunk = chunk[:len(chunk)-1]
		case err != bufio.ErrBufferFull:
			return p.bodyErr(err)
		}
		for _, c := range chunk {
			if escaped {
				if c != '/' {
					return badRequest("the attachment's data has an escape other than \\/")
				}
				escaped = false
			} else if c == '\\' {
				escaped = true
				continue
			} else if !base64Std[c] && c != '=' {
				return badRequest("the attachment's data is not standard base64: it has %q", c)
			}
			pending = append(pending, c)
			if len(pending) == dataChunk {
				if err := flush(); err != nil {
					return err
				}
			}
		}
		if !end {
			continue
		}
		if escaped {
			return badRequest("the attachment's data has an escape other than \\/")
		}
		if len(pending)%4 != 0 {
			return badRequest("the attachment's data is not standard base64 with its padding")
		}
		return flush()
	}
}

// publish checks the document of a publish body against the URL's name,
// and builds its Publish (ReadPut's rules).
func (p *putReader) publish(name string) (*Publish, error) {
	doc := p.doc
	top, err := uniqueMembers(doc, skipSpace(doc, 0), "the body")
	if err != nil {
		return nil, err
	}
	if len(p.names) != 1 {
		return nil, badRequest("a publish carries exactly one attachment, its tarball: this one has none")
	}
	if p.streams != 1 {
		return nil, badRequest("the attachment %.100q has no data", p.names[0])
	}
	if p.size == 0 {
		return nil, badRequest("the tarball is empty")
	}
	if err := p.checkLength(doc, top["_attachments"]); err != nil {
		return nil, err
	}

	got, ok := stringText(raw(doc, top["name"]))
	switch {
	case !ok:
		return nil, badRequest("the body has no name")
	case got != name:
		return nil, badRequest("the body's name %.220q is not the package of the URL, %s", got, name)
	}
	if m, ok := top["_id"]; ok {
		if id, _ := stringText(raw(doc, m)); id != name {
			return nil, badRequest("the body's _id %.220q is not its name, %s", raw(doc, m), name)
		}
	}
	if err := CheckNewName(name); err != nil {
		return nil, err
	}

	versions, ok := top["versions"]
	if !ok || doc[versions.start] != '{' {
		return nil, badRequest("the body has no versions object")
	}
	vs := members(doc, versions.start)
	if len(vs) != 1 {
		return nil, badRequest("a publish carries exactly one version: this one has %d", len(vs))
	}
	version := keyText(vs[0].key)
	if err := CheckPublishVersion(version); err != nil {
		return nil, err
	}
	manifest := doc[vs[0].start:vs[0].end]
	if manifest[0] != '{' {
		return nil, badRequest("version %s is not an object", version)
	}
	fields, err := uniqueMembers(manifest, 0, "version "+version)
	if err != nil {
		return nil, err
	}
	if s, _ := stringText(raw(manifest, fields["name"])); s != name {
		return nil, badRequest("version %s names package %.220q, not %s", version, raw(manifest, fields["name"]), name)
	}
	if s, _ := stringText(raw(manifest, fields["version"])); s != version {
		return nil, badRequest("version %s says it is version %.80q", version, raw(manifest, fields["version"]))
	}
	if m, ok := fields["_id"]; ok {
		if s, _ := stringText(raw(manifest, m)); s != name+"@"+version {
			return nil, badRequest("version %s has _id %.220q, not %s@%s", version, raw(manifest, m), name, version)
		}
	}

	tags, ok := top["dist-tags"]
	if !ok || doc[tags.start] != '{' {
		return nil, badRequest("the body has no dist-tags object")
	}
	ts := members(doc, tags.start)
	if len(ts) != 1 {
		return nil, badRequest("a publish sets exactly one dist-tag: this one sets %d", len(ts))
	}
	tag := keyText(ts[0].key)
	if err := CheckTagName(tag); err != nil {
		return nil, err
	}
	if s, _ := stringText(doc[ts[0].start:ts[0].end]); s != version {
		return nil, badRequest("the dist-tag %s names %.80q, not the version published, %s", tag, doc[ts[0].start:ts[0].end], version)
	}

	pub := &Publish{
		Name: name, Version: version, Tag: tag, Manifest: manifest, Attachment: p.names[0], Size: p.size,
		SHA1:   hex.EncodeToString(p.sha1.Sum(nil)),
		SHA256: hex.EncodeToString(p.sha256.Sum(nil)),
		SHA512: hex.EncodeToString(p.sha512.Sum(nil)),
	}
	if m, ok := top["access"]; ok && string(raw(doc, m)) != "null" {
		pub.Access, _ = stringText(raw(doc, m))
		if pub.Access != "public" && pub.Access != "restricted" {
			return nil, badRequest("the body's access %.80q is not public or restricted", raw(doc, m))
		}
	}
	if s, ok := stringText(raw(manifest, fields["readme"])); ok {
		pub.Readme = s
	} else if s, ok := stringText(raw(doc, top["readme"])); ok {
		pub.Readme = s
	}
	if err := pub.checkDist(manifest, fields["dist"]); err != nil {
		return nil, err
	}
	return pub, nil
}

// checkLength checks the attachment's length member against the size
// decoded.
func (p *putReader) checkLength(doc []byte, attachments member) error {
	var length []byte
	eachMember(doc, attachments.start, func(a member) {
		if doc[a.start] == '{' {
			eachMember(doc, a.start, func(m member) {
				if keyIs(m.key, "length") {
					length = doc[m.start:m.end]
				}
			})
		}
	})
	if string(length) != fmt.Sprint(p.size) {
		return badRequest("the attachment's length %.40q is not the %d bytes its data decodes to", length, p.size)
	}
	return nil
}

// checkDist checks the version manifest's dist against the tarball
// decoded (hosted spec §8.3): its integrity's sha512 and its shasum.
func (pub *Publish) checkDist(manifest []byte, dist member) error {
	d := raw(manifest, dist)
	if len(d) == 0 || d[0] != '{' {
		return badRequest("version %s has no dist", pub.Version)
	}
	var integrity, shasum []byte
	eachMember(d, 0, func(m member) {
		switch {
		case keyIs(m.key, "integrity"):
			integrity = d[m.start:m.end]
		case keyIs(m.key, "shasum"):
			shasum = d[m.start:m.end]
		}
	})
	sri, _ := stringText(integrity)
	h, err := hashOf(sri, "")
	switch {
	case err != nil:
		return badRequest("version %s: %s", pub.Version, strings.TrimPrefix(err.Error(), "npm: "))
	case !strings.HasPrefix(h, "sha512:"):
		return badRequest("version %s has no sha512 in its dist.integrity", pub.Version)
	case h != "sha512:"+pub.SHA512:
		return badRequest("the tarball does not match version %s's dist.integrity", pub.Version)
	}
	sum, _ := stringText(shasum)
	if !strings.EqualFold(sum, pub.SHA1) {
		return badRequest("the tarball does not match version %s's dist.shasum", pub.Version)
	}
	return nil
}

// uniqueMembers are the members of the object at b[i] by name, escapes
// undone; a name written twice is refused (Plan Q's lesson: two spellings
// of one member would let two readers read two values).
func uniqueMembers(b []byte, i int, what string) (map[string]member, error) {
	out := make(map[string]member)
	var err error
	eachMember(b, i, func(m member) {
		k := keyText(m.key)
		if _, dup := out[k]; dup && err == nil {
			err = badRequest("%s has two %.80q members", what, k)
		}
		out[k] = m
	})
	return out, err
}

// raw is a member's value in b; nil for the zero member, which a lookup of
// a missing name gives.
func raw(b []byte, m member) []byte {
	if m.end == 0 {
		return nil
	}
	return b[m.start:m.end]
}

// maxPackageVersions is the most versions a hosted package holds, the
// hosted per-package bound: a packument of more is not rendered (ruling
// R6), and a metadata PUT naming more is refused.
const maxPackageVersions = 10000
