package oci

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"
)

// The manifest a client pushes to a hosted oci repo is read here (hosted
// spec §8.4, Plan S ruling S8): what it references, so that the handler can
// check each reference is in the repo and the index can list it; what it
// is (media type, artifactType, subject), for the record and the referrers
// API. The body is the client's, as hostile as upstream data: every bound
// below is on what one request can make the server hold or do.

// The media types of the manifests a hosted repo accepts: the OCI image
// manifest and index, and Docker's v2 manifest and manifest list (ruling
// S8). Any other is refused, Docker schema 1 included, since the
// references of a manifest of another type cannot be read, and a manifest
// whose references are not checked could name layers of a repo its pusher
// cannot read (survey §9 item 18).
const (
	MediaTypeImageManifest  = "application/vnd.oci.image.manifest.v1+json"
	MediaTypeImageIndex     = "application/vnd.oci.image.index.v1+json"
	MediaTypeDockerManifest = "application/vnd.docker.distribution.manifest.v2+json"
	MediaTypeDockerList     = "application/vnd.docker.distribution.manifest.list.v2+json"
)

// schema1Types are Docker's schema 1 media types, refused by name so that
// the message says why.
var schema1Types = map[string]bool{
	"application/vnd.docker.distribution.manifest.v1+json":      true,
	"application/vnd.docker.distribution.manifest.v1+prettyjws": true,
}

// The bounds of a pushed manifest (ruling S8).
const (
	// MaxManifest is the largest manifest body, the floor the distribution
	// spec asks registries to accept. The handler cuts the read at
	// MaxManifest+1 bytes; ParseManifest refuses a longer body too.
	MaxManifest = 4 << 20
	// MaxDescriptors is the most descriptors of one manifest: its config,
	// layers, index entries and subject together.
	MaxDescriptors = 10000
	// MaxManifestDepth is how deeply the document may nest objects and
	// arrays, in any member, known or not. An OCI manifest nests five deep
	// (an index entry's platform's os.features).
	MaxManifestDepth = 64
	// MaxAnnotations is the most bytes of a manifest's own annotations,
	// keys and values decoded, which the record keeps and the referrers
	// API answers with (ruling S11).
	MaxAnnotations = 16 << 10
)

// IsManifestMediaType reports whether mediaType is one of the four
// manifest media types a hosted repo accepts.
func IsManifestMediaType(mediaType string) bool {
	switch mediaType {
	case MediaTypeImageManifest, MediaTypeImageIndex, MediaTypeDockerManifest, MediaTypeDockerList:
		return true
	}
	return false
}

// nonDistributable reports whether mediaType is a layer that is not to be
// distributed: OCI's nondistributable layers and Docker's foreign layers,
// whose bytes live elsewhere (a Windows base image's). A hosted repo holds
// every blob its manifests name, so such a layer is refused (ruling S8).
func nonDistributable(mediaType string) bool {
	return strings.HasPrefix(mediaType, "application/vnd.oci.image.layer.nondistributable.") ||
		strings.HasPrefix(mediaType, "application/vnd.docker.image.rootfs.foreign.")
}

// Descriptor is one descriptor of a pushed manifest, checked: the parts of
// it the server acts on. Its own annotations, urls (refused when there are
// any) and data (checked against the digest and the size) are not kept.
type Descriptor struct {
	MediaType string
	// Digest is "sha256:<hex>", the one spelling accepted (ParseDigest).
	Digest string
	// Size is the size the descriptor declares; 0 when it declares none,
	// as Docker's clients write a descriptor of the empty blob.
	Size         int64
	ArtifactType string
	// Platform is an index entry's platform as the dashboard reads it,
	// "<os>/<arch>[/<variant>]" lower-cased (platformString); "" when the
	// entry has none, or one the store would not accept.
	Platform string
}

// Hex is the hex of the descriptor's digest.
func (d Descriptor) Hex() string { return strings.TrimPrefix(d.Digest, "sha256:") }

// Manifest is a pushed manifest, checked by ParseManifest.
type Manifest struct {
	// MediaType is the manifest's media type: the one it is stored and
	// served with (ParseManifest says how it is found).
	MediaType string
	// Digest and Size are the body's: "sha256:<hex>" and its length.
	Digest string
	Size   int64
	// ArtifactType is the manifest's own artifactType; "" for none.
	ArtifactType string
	// Config and Layers are an image manifest's; nil for an index.
	Config *Descriptor
	Layers []Descriptor
	// Manifests are an index's entries, in order.
	Manifests []Descriptor
	// Subject is the manifest the manifest refers to (OCI 1.1); nil for
	// none.
	Subject *Descriptor
	// Annotations are the manifest's own, at most MaxAnnotations bytes;
	// nil for none.
	Annotations map[string]string
}

// IsIndex reports whether the manifest is an index (OCI or Docker).
func (m *Manifest) IsIndex() bool {
	return m.MediaType == MediaTypeImageIndex || m.MediaType == MediaTypeDockerList
}

// ReferrerArtifactType is the artifactType the referrers API lists the
// manifest under (OCI distribution spec, "Listing Referrers"): its own
// artifactType, else, for an image manifest, its config's media type.
func (m *Manifest) ReferrerArtifactType() string {
	if m.ArtifactType != "" || m.Config == nil {
		return m.ArtifactType
	}
	return m.Config.MediaType
}

// Blobs are the descriptors whose bytes must be blobs of the repo: an
// image manifest's config and layers, and an index's entries that are not
// manifests (BuildKit's registry cache exported with image-manifest=false
// is an index of layers and of its cache config). Each digest is listed
// once, at its first place.
func (m *Manifest) Blobs() []Descriptor {
	var out []Descriptor
	seen := map[string]bool{}
	add := func(d Descriptor) {
		if !seen[d.Digest] {
			seen[d.Digest] = true
			out = append(out, d)
		}
	}
	if m.Config != nil {
		add(*m.Config)
	}
	for _, d := range m.Layers {
		add(d)
	}
	for _, d := range m.Manifests {
		if !IsManifestMediaType(d.MediaType) {
			add(d)
		}
	}
	return out
}

// Children are an index's entries that are manifests (by their media
// type), which must be manifests of the image. Each digest is listed once,
// at its first place.
func (m *Manifest) Children() []Descriptor {
	var out []Descriptor
	seen := map[string]bool{}
	for _, d := range m.Manifests {
		if IsManifestMediaType(d.MediaType) && !seen[d.Digest] {
			seen[d.Digest] = true
			out = append(out, d)
		}
	}
	return out
}

// manifestInvalid is a MANIFEST_INVALID refusal.
func manifestInvalid(format string, a ...any) *Error {
	return &Error{Code: CodeManifestInvalid, Message: "manifest invalid: " + fmt.Sprintf(format, a...)}
}

// ParseManifest reads the body of a manifest PUT whose Content-Type is
// contentType ("" when the request had none), and checks it (ruling S8):
//
//   - the body is at most MaxManifest bytes (413 MANIFEST_INVALID), valid
//     UTF-8 and valid JSON, a single object nesting at most
//     MaxManifestDepth deep with no array of more than MaxDescriptors
//     elements, which is checked before anything is decoded;
//   - its media type is one of the four IsManifestMediaType accepts, found
//     so: the body's mediaType and the Content-Type (its parameters left
//     out) must be equal when both are there; when one is missing the other
//     is the manifest's (Helm writes no mediaType in the body); when both
//     are missing, the manifest is refused, as its references could not be
//     read. Docker's schema 1 is refused, named by either, or by a
//     schemaVersion of 1;
//   - schemaVersion is 2; an image manifest has a config and no manifests
//     member, an index no config and no layers member, so that no client
//     reads it as the other kind;
//   - at most MaxDescriptors descriptors in all; each has a media type
//     (RFC 6838, as the artifactType filter reads it), a digest of the one
//     spelling ParseDigest accepts (DIGEST_INVALID, which the spec also
//     gives "a manifest [that] includes an invalid layer digest"), a size
//     that is an integer and not negative (0 when absent), no urls and no
//     nondistributable media type (non-distributable layers are refused),
//     annotations that are strings, and data, when there is any, that is
//     base64 of the size and the digest it declares;
//   - artifactType, the manifest's and each descriptor's, is a media type;
//   - the manifest's own annotations are strings, no key twice, at most
//     MaxAnnotations bytes.
//
// Members it does not know are skipped, as registries and clients skip
// them. A member it knows spelled in another case ("Layers") is refused,
// and so is one it knows given twice: Go's decoders, which most clients
// are, would read either as the member, one of the two times, so that what
// the server checked and what a client pulls could be different lists.
// A member it knows given as null is read as absent, as Go reads it.
//
// Every refusal is an *Error: MANIFEST_INVALID but for the digests.
func ParseManifest(body []byte, contentType string) (*Manifest, error) {
	if len(body) > MaxManifest {
		return nil, &Error{Status: http.StatusRequestEntityTooLarge, Code: CodeManifestInvalid,
			Message: "manifest invalid: larger than 4 MiB"}
	}
	var headerType string
	if contentType != "" {
		mt, _, err := mime.ParseMediaType(contentType)
		if err != nil {
			return nil, manifestInvalid("invalid Content-Type")
		}
		headerType = mt
	}
	if schema1Types[headerType] {
		return nil, errSchema1()
	}
	if !utf8.Valid(body) || !json.Valid(body) {
		return nil, manifestInvalid("the body is not JSON")
	}
	if err := checkShape(body); err != nil {
		return nil, err
	}
	p := &manifestParser{b: body, headerType: headerType}
	m, err := p.top()
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(body)
	m.Digest = "sha256:" + hex.EncodeToString(sum[:])
	m.Size = int64(len(body))
	return m, nil
}

func errSchema1() *Error {
	return manifestInvalid("Docker schema 1 manifests are not supported; push with a current client")
}

// checkShape checks, before anything is decoded, that the document is one
// object, nests at most MaxManifestDepth deep, and has no array of more
// than MaxDescriptors elements. Its work is one pass over the body, and it
// allocates nothing: a body of 4 MiB of "{}," cannot become a million
// descriptors. body is valid JSON.
func checkShape(body []byte) error {
	i := jsSpace(body, 0)
	if body[i] != '{' {
		return manifestInvalid("the body is not a JSON object")
	}
	// commas[d] counts the commas of the array open at depth d; -1 for an
	// object.
	var commas [MaxManifestDepth + 1]int
	depth := 0
	for ; i < len(body); i++ {
		switch c := body[i]; c {
		case '"':
			i = jsStringEnd(body, i) - 1
		case '{', '[':
			if depth++; depth > MaxManifestDepth {
				return manifestInvalid("nested more than %d deep", MaxManifestDepth)
			}
			commas[depth] = -1
			if c == '[' {
				commas[depth] = 0
			}
		case '}', ']':
			depth--
		case ',':
			if commas[depth] >= 0 {
				if commas[depth]++; commas[depth] >= MaxDescriptors {
					return manifestInvalid("an array of more than %d elements", MaxDescriptors)
				}
			}
		}
	}
	return nil
}

// manifestParser reads a document checkShape accepted. Each method reads
// the value that starts at an index of b and returns the index just past
// it, so that each byte is read a bounded number of times.
type manifestParser struct {
	b []byte
	// headerType is the request's Content-Type, its parameters left out;
	// "" for none.
	headerType string
	// descriptors counts the descriptors read, against MaxDescriptors.
	descriptors int
}

// The members of each kind of object the parser knows.
var (
	topMembers        = []string{"schemaVersion", "mediaType", "artifactType", "config", "layers", "manifests", "subject", "annotations"}
	descriptorMembers = []string{"mediaType", "digest", "size", "urls", "annotations", "data", "artifactType", "platform"}
	platformMembers   = []string{"architecture", "os", "os.version", "os.features", "variant", "features"}
)

// top reads the manifest object.
func (p *manifestParser) top() (*Manifest, error) {
	m := &Manifest{}
	var (
		schema                        int64
		bodyType                      string
		hasSchema, hasBodyType        bool
		hasConfig, hasLayers, hasList bool
	)
	start := jsSpace(p.b, 0)
	_, err := p.object(start, "the manifest", topMembers, func(name string, v int) (int, error) {
		var end int
		var err error
		switch name {
		case "schemaVersion":
			hasSchema = true
			schema, end, err = p.integer(v, "schemaVersion")
		case "mediaType":
			// An empty mediaType is none, as Go's decoders read it.
			bodyType, end, err = p.str(v, "mediaType")
			hasBodyType = bodyType != ""
		case "artifactType":
			m.ArtifactType, end, err = p.mediaType(v, "artifactType")
		case "config":
			hasConfig = true
			var d Descriptor
			d, end, err = p.descriptor(v, "config")
			m.Config = &d
		case "layers":
			hasLayers = true
			m.Layers, end, err = p.descriptorList(v, "layers")
		case "manifests":
			hasList = true
			m.Manifests, end, err = p.descriptorList(v, "manifests")
		case "subject":
			var d Descriptor
			d, end, err = p.descriptor(v, "subject")
			m.Subject = &d
		case "annotations":
			m.Annotations, end, err = p.annotations(v, "annotations", true)
		}
		return end, err
	})
	if err != nil {
		return nil, err
	}
	// The media type: the body's and the header's agree, or one of them
	// is missing and the other says.
	headerType := p.headerType
	switch {
	case hasBodyType && schema1Types[bodyType]:
		return nil, errSchema1()
	case hasBodyType && headerType != "" && bodyType != headerType:
		return nil, manifestInvalid("the body's mediaType %q is not the Content-Type %q", bodyType, headerType)
	case hasBodyType:
		m.MediaType = bodyType
	case headerType != "":
		m.MediaType = headerType
	default:
		return nil, manifestInvalid("no media type: send the Content-Type of the manifest")
	}
	if !IsManifestMediaType(m.MediaType) {
		return nil, manifestInvalid("unsupported manifest media type %q; accepted: %s, %s, %s, %s", m.MediaType,
			MediaTypeImageManifest, MediaTypeImageIndex, MediaTypeDockerManifest, MediaTypeDockerList)
	}
	switch {
	case !hasSchema:
		return nil, manifestInvalid("schemaVersion is missing")
	case schema == 1:
		return nil, errSchema1()
	case schema != 2:
		return nil, manifestInvalid("schemaVersion must be 2")
	}
	if m.IsIndex() {
		if hasConfig || hasLayers {
			return nil, manifestInvalid("an index has no config and no layers")
		}
		m.Config, m.Layers = nil, nil
	} else {
		if hasList {
			return nil, manifestInvalid("an image manifest has no manifests member")
		}
		if m.Config == nil {
			return nil, manifestInvalid("the config is missing")
		}
	}
	return m, nil
}

// object reads the object at b[i], what naming it in refusals. fn reads
// the value of each member named in known that is not null, from v, and
// returns the index past it; any other member is skipped. A known member
// given twice, or spelled in another case, is refused.
func (p *manifestParser) object(i int, what string, known []string, fn func(name string, v int) (int, error)) (int, error) {
	b := p.b
	if b[i] != '{' {
		return 0, manifestInvalid("%s is not an object", what)
	}
	var seen uint64
	j := jsSpace(b, i+1)
	if b[j] == '}' {
		return j + 1, nil
	}
	for {
		keyEnd := jsStringEnd(b, j)
		key, err := jsKey(b[j:keyEnd])
		if err != nil {
			return 0, manifestInvalid("%s: %v", what, err)
		}
		v := jsSpace(b, jsSpace(b, keyEnd)+1) // past the ':'
		end := -1
		n := p.known(key, known)
		switch {
		case n >= 0 && string(key) != known[n]:
			return 0, manifestInvalid("%s has %q, which is not how %s is spelled", what, key, known[n])
		case n >= 0 && seen&(1<<n) != 0:
			return 0, manifestInvalid("%s has %s twice", what, known[n])
		case n >= 0:
			seen |= 1 << n
			if b[v] != 'n' { // null is read as absent
				if end, err = fn(known[n], v); err != nil {
					return 0, err
				}
			}
		}
		if end < 0 {
			end = jsValueEnd(b, v)
		}
		j = jsSpace(b, end)
		if b[j] != ',' {
			return j + 1, nil // past the '}'
		}
		j = jsSpace(b, j+1)
	}
}

// known is the index in known of the member key names, spelled in any
// case, as Go's decoders match it; -1 for none.
func (p *manifestParser) known(key []byte, known []string) int {
	for n, name := range known {
		if string(key) == name {
			return n
		}
	}
	for n, name := range known {
		// name is short, so its conversion allocates nothing; a key's
		// would, for every member of a body of millions.
		if bytes.EqualFold(key, []byte(name)) {
			return n
		}
	}
	return -1
}

// array reads the array at b[i], calling fn with the index of each element
// and its position; fn returns the index past the element.
func (p *manifestParser) array(i int, what string, fn func(v, n int) (int, error)) (int, error) {
	b := p.b
	if b[i] != '[' {
		return 0, manifestInvalid("%s is not an array", what)
	}
	j := jsSpace(b, i+1)
	if b[j] == ']' {
		return j + 1, nil
	}
	for n := 0; ; n++ {
		end, err := fn(j, n)
		if err != nil {
			return 0, err
		}
		j = jsSpace(b, end)
		if b[j] != ',' {
			return j + 1, nil // past the ']'
		}
		j = jsSpace(b, j+1)
	}
}

// str reads a string.
func (p *manifestParser) str(v int, what string) (string, int, error) {
	if p.b[v] != '"' {
		return "", 0, manifestInvalid("%s is not a string", what)
	}
	end := jsStringEnd(p.b, v)
	s, err := jsKey(p.b[v:end])
	if err != nil {
		return "", 0, manifestInvalid("%s: %v", what, err)
	}
	return string(s), end, nil
}

// integer reads a number that is an int64: no fraction, no exponent.
func (p *manifestParser) integer(v int, what string) (int64, int, error) {
	end := jsValueEnd(p.b, v)
	if c := p.b[v]; c != '-' && (c < '0' || c > '9') {
		return 0, 0, manifestInvalid("%s is not a number", what)
	}
	n, err := strconv.ParseInt(string(p.b[v:end]), 10, 64)
	if err != nil {
		return 0, 0, manifestInvalid("%s is not an integer", what)
	}
	return n, end, nil
}

// mediaType reads a media type: RFC 6838's type/subtype, with no
// parameters (mediaTypeRE, the grammar the artifactType filter reads).
func (p *manifestParser) mediaType(v int, what string) (string, int, error) {
	s, end, err := p.str(v, what)
	if err != nil {
		return "", 0, err
	}
	if !mediaTypeRE.MatchString(s) {
		return "", 0, manifestInvalid("%s %q is not a media type", what, s)
	}
	return s, end, nil
}

// descriptorList reads an array of descriptors.
func (p *manifestParser) descriptorList(i int, what string) ([]Descriptor, int, error) {
	var out []Descriptor
	end, err := p.array(i, what, func(v, n int) (int, error) {
		d, end, err := p.descriptor(v, what+"["+strconv.Itoa(n)+"]")
		out = append(out, d)
		return end, err
	})
	return out, end, err
}

// descriptor reads one descriptor.
func (p *manifestParser) descriptor(i int, what string) (Descriptor, int, error) {
	if p.descriptors++; p.descriptors > MaxDescriptors {
		return Descriptor{}, 0, manifestInvalid("more than %d descriptors", MaxDescriptors)
	}
	var (
		d                  Descriptor
		hasType, hasDigest bool
		dataStart, dataEnd = -1, -1
	)
	end, err := p.object(i, what, descriptorMembers, func(name string, v int) (int, error) {
		var end int
		var err error
		switch name {
		case "mediaType":
			hasType = true
			d.MediaType, end, err = p.mediaType(v, what+".mediaType")
			if err == nil && nonDistributable(d.MediaType) {
				err = manifestInvalid("%s: non-distributable layers are not accepted", what)
			}
		case "digest":
			hasDigest = true
			d.Digest, end, err = p.str(v, what+".digest")
			if err == nil {
				if _, derr := ParseDigest(d.Digest); derr != nil {
					e := derr.(*Error)
					err = &Error{Code: e.Code, Message: what + ": " + e.Message}
				}
			}
		case "size":
			d.Size, end, err = p.integer(v, what+".size")
			if err == nil && d.Size < 0 {
				err = manifestInvalid("%s.size is negative", what)
			}
		case "urls":
			end, err = p.array(v, what+".urls", func(int, int) (int, error) {
				return 0, manifestInvalid("%s: non-distributable layers (urls) are not accepted", what)
			})
		case "annotations":
			_, end, err = p.annotations(v, what+".annotations", false)
		case "data":
			if p.b[v] != '"' {
				return 0, manifestInvalid("%s.data is not a string", what)
			}
			dataStart, dataEnd = v, jsStringEnd(p.b, v)
			end = dataEnd
		case "artifactType":
			d.ArtifactType, end, err = p.mediaType(v, what+".artifactType")
		case "platform":
			d.Platform, end, err = p.platform(v, what+".platform")
		}
		return end, err
	})
	if err != nil {
		return Descriptor{}, 0, err
	}
	switch {
	case !hasType:
		return Descriptor{}, 0, manifestInvalid("%s has no mediaType", what)
	case !hasDigest:
		return Descriptor{}, 0, manifestInvalid("%s has no digest", what)
	}
	if dataStart >= 0 {
		if err := p.checkData(dataStart, dataEnd, d, what); err != nil {
			return Descriptor{}, 0, err
		}
	}
	return d, end, nil
}

// checkData checks a descriptor's embedded data (OCI image spec,
// "Descriptor": data is the base64 of the content, which must match the
// digest and the size).
func (p *manifestParser) checkData(start, end int, d Descriptor, what string) error {
	raw, err := jsKey(p.b[start:end])
	if err != nil {
		return manifestInvalid("%s.data: %v", what, err)
	}
	data := make([]byte, base64.StdEncoding.DecodedLen(len(raw)))
	n, err := base64.StdEncoding.Decode(data, raw)
	if err != nil {
		return manifestInvalid("%s.data is not base64", what)
	}
	sum := sha256.Sum256(data[:n])
	if int64(n) != d.Size || "sha256:"+hex.EncodeToString(sum[:]) != d.Digest {
		return manifestInvalid("%s.data does not match its digest and size", what)
	}
	return nil
}

// platform reads a descriptor's platform and returns its platformString.
func (p *manifestParser) platform(i int, what string) (string, int, error) {
	var system, arch, variant string
	end, err := p.object(i, what, platformMembers, func(name string, v int) (int, error) {
		var end int
		var err error
		switch name {
		case "architecture":
			arch, end, err = p.str(v, what+".architecture")
		case "os":
			system, end, err = p.str(v, what+".os")
		case "variant":
			variant, end, err = p.str(v, what+".variant")
		case "os.version":
			_, end, err = p.str(v, what+".os.version")
		case "os.features", "features":
			end, err = p.array(v, what+"."+name, func(v, _ int) (int, error) {
				if p.b[v] != '"' {
					return 0, manifestInvalid("%s.%s holds something that is not a string", what, name)
				}
				return jsStringEnd(p.b, v), nil
			})
		}
		return end, err
	})
	if err != nil {
		return "", 0, err
	}
	return platformString(system, arch, variant), end, nil
}

// annotations reads an annotations object: every value a string. keep
// returns them, refusing a key given twice and more than MaxAnnotations
// bytes in all; otherwise they are only checked, and nothing is held.
func (p *manifestParser) annotations(i int, what string, keep bool) (map[string]string, int, error) {
	b := p.b
	if b[i] != '{' {
		return nil, 0, manifestInvalid("%s is not an object", what)
	}
	var out map[string]string
	total := 0
	j := jsSpace(b, i+1)
	if b[j] == '}' {
		return nil, j + 1, nil
	}
	for {
		keyEnd := jsStringEnd(b, j)
		v := jsSpace(b, jsSpace(b, keyEnd)+1)
		if b[v] != '"' {
			return nil, 0, manifestInvalid("%s: a value is not a string", what)
		}
		end := jsStringEnd(b, v)
		if keep {
			key, err := jsKey(b[j:keyEnd])
			if err != nil {
				return nil, 0, manifestInvalid("%s: %v", what, err)
			}
			value, err := jsKey(b[v:end])
			if err != nil {
				return nil, 0, manifestInvalid("%s: %v", what, err)
			}
			if total += len(key) + len(value); total > MaxAnnotations {
				return nil, 0, manifestInvalid("%s: more than %d bytes", what, MaxAnnotations)
			}
			if out == nil {
				out = map[string]string{}
			}
			if _, dup := out[string(key)]; dup {
				return nil, 0, manifestInvalid("%s has %q twice", what, key)
			}
			out[string(key)] = string(value)
		}
		j = jsSpace(b, end)
		if b[j] != ',' {
			return out, j + 1, nil
		}
		j = jsSpace(b, j+1)
	}
}

// The walk of JSON text json.Valid accepted: on text that is not, their
// results mean nothing, and they are never called on any.

// jsSpace skips the white space at b[i:].
func jsSpace(b []byte, i int) int {
	for i < len(b) && (b[i] == ' ' || b[i] == '\t' || b[i] == '\n' || b[i] == '\r') {
		i++
	}
	return i
}

// jsStringEnd is the index past the string whose '"' is at b[i].
func jsStringEnd(b []byte, i int) int {
	for j := i + 1; ; j++ {
		switch b[j] {
		case '\\':
			j++
		case '"':
			return j + 1
		}
	}
}

// jsValueEnd is the index past the value that starts at b[i].
func jsValueEnd(b []byte, i int) int {
	switch b[i] {
	case '"':
		return jsStringEnd(b, i)
	case '{', '[':
		depth := 0
		for j := i; ; j++ {
			switch b[j] {
			case '"':
				j = jsStringEnd(b, j) - 1
			case '{', '[':
				depth++
			case '}', ']':
				if depth--; depth == 0 {
					return j + 1
				}
			}
		}
	}
	j := i
	for j < len(b) {
		switch b[j] {
		case ' ', '\t', '\r', '\n', ',', ']', '}':
			return j
		}
		j++
	}
	return j
}

// jsKey is the text of the JSON string quoted, its escapes decoded. A
// string with no escape is returned as a slice of quoted, allocating
// nothing.
func jsKey(quoted []byte) ([]byte, error) {
	inner := quoted[1 : len(quoted)-1]
	if bytes.IndexByte(inner, '\\') < 0 {
		return inner, nil
	}
	var s string
	if err := json.Unmarshal(quoted, &s); err != nil {
		return nil, fmt.Errorf("a string cannot be read")
	}
	return []byte(s), nil
}
