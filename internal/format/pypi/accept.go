package pypi

import (
	"strconv"
	"strings"
)

// The three media types of PEP 691, plus the content type of an HTML answer
// to a client that asked for plain text/html.
const (
	mediaJSON   = "application/vnd.pypi.simple.v1+json"
	mediaHTMLv1 = "application/vnd.pypi.simple.v1+html"
	mediaHTML   = "text/html"
	htmlCharset = "text/html; charset=utf-8"
)

// UpstreamAccept is what an upstream is asked with (spec §8.3). JSON is
// preferred because it carries the sizes and versions of PEP 700; the two
// HTML types follow, so that an upstream that speaks only HTML still answers.
const UpstreamAccept = mediaJSON + ", " + mediaHTMLv1 + ";q=0.2, " + mediaHTML + ";q=0.1"

// Output is the representation a client asked for.
type Output uint8

const (
	// OutputHTML is the PEP 503 page served as text/html: what a client that
	// sends no Accept, or */*, gets (spec §8.3).
	OutputHTML Output = iota
	// OutputHTMLv1 is the same document served under the PEP 691 HTML media
	// type, for a client that asked for it by name.
	OutputHTMLv1
	// OutputJSON is the PEP 691 JSON page.
	OutputJSON
)

// ContentType is what the answer is labelled with. PEP 691 requires the
// negotiated type: a client that asked for text/html must not be handed
// application/vnd.pypi.simple.v1+html, which older pip does not know.
func (o Output) ContentType() string {
	switch o {
	case OutputJSON:
		return mediaJSON
	case OutputHTMLv1:
		return mediaHTMLv1
	}
	return htmlCharset
}

// IsJSON reports whether the output is the JSON representation. The two HTML
// outputs share one rendered body, so this is also what the rendered-page
// cache keys on.
func (o Output) IsJSON() bool { return o == OutputJSON }

func (o Output) String() string {
	switch o {
	case OutputJSON:
		return "json"
	case OutputHTMLv1:
		return "html-v1"
	}
	return "html"
}

// Negotiate applies PEP 691 content negotiation with q-values to an Accept
// header. ok is false when nothing the format can produce is acceptable,
// which is a 406.
//
// An empty or absent header, and one that only says */*, give HTML: that is
// what every installer before PEP 691 expects. Between representations of
// equal quality HTML wins for the same reason; JSON is served only to a
// client that asked for it more loudly than for HTML.
func Negotiate(accept string) (Output, bool) {
	if strings.TrimSpace(accept) == "" {
		return OutputHTML, true
	}
	ranges := parseAccept(accept)
	if ranges == nil {
		// A header that holds nothing usable at all is treated as no header:
		// a broken Accept must not make a mirror unusable.
		return OutputHTML, true
	}
	qJSON := quality(ranges, mediaJSON)
	qHTMLv1 := quality(ranges, mediaHTMLv1)
	qHTML := quality(ranges, mediaHTML)
	best := max(qJSON, max(qHTMLv1, qHTML))
	switch {
	case best <= 0:
		return OutputHTML, false
	case qHTML == best:
		return OutputHTML, true
	case qHTMLv1 == best:
		return OutputHTMLv1, true
	}
	return OutputJSON, true
}

// acceptRange is one media range of an Accept header, with its quality in
// thousandths so that comparisons are exact.
type acceptRange struct {
	typ, sub string // "*" for a wildcard
	q        int    // 0..1000
}

// parseAccept reads the media ranges of an Accept header, skipping whatever
// it cannot make sense of. A header is client input: it is tolerated, never
// rejected.
func parseAccept(accept string) []acceptRange {
	var out []acceptRange
	for _, part := range strings.Split(accept, ",") {
		params := strings.Split(part, ";")
		name := strings.ToLower(strings.TrimSpace(params[0]))
		typ, sub, ok := strings.Cut(name, "/")
		if !ok || typ == "" || sub == "" {
			continue
		}
		r := acceptRange{typ: typ, sub: sub, q: 1000}
		for _, p := range params[1:] {
			k, v, ok := strings.Cut(p, "=")
			if !ok || strings.ToLower(strings.TrimSpace(k)) != "q" {
				continue
			}
			r.q = parseQ(strings.TrimSpace(v))
		}
		out = append(out, r)
	}
	return out
}

// parseQ reads a q-value into thousandths. Anything malformed is q=0: a
// client that writes nonsense where it means "I accept this" is not served
// something it may not be able to read.
func parseQ(v string) int {
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || f <= 0 {
		return 0
	}
	if f >= 1 {
		return 1000
	}
	return int(f*1000 + 0.5)
}

// quality is the q-value a header gives one media type: the most specific
// range that matches wins, exact type before "type/*" before "*/*".
func quality(ranges []acceptRange, media string) int {
	typ, sub, _ := strings.Cut(media, "/")
	best, bestRank := 0, -1
	for _, r := range ranges {
		rank := -1
		switch {
		case r.typ == typ && r.sub == sub:
			rank = 2
		case r.typ == typ && r.sub == "*":
			rank = 1
		case r.typ == "*" && r.sub == "*":
			rank = 0
		}
		if rank < 0 {
			continue // this range says nothing about this media type
		}
		// A more specific range replaces a wider one; among equally specific
		// ranges, the loudest wins.
		if rank > bestRank || (rank == bestRank && r.q > best) {
			best, bestRank = r.q, rank
		}
	}
	return best
}
