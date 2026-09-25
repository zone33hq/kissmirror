package main

import (
	"strconv"
	"strings"
)

// Series is one sample of a /_metrics document: the metric name, its labels
// and its value. A histogram's series keep their suffixes (_bucket, _sum,
// _count) in the name, which is how the text format writes them.
type Series struct {
	Name   string
	Labels map[string]string
	Value  float64
}

// Snapshot is a parsed /_metrics document, in the order it was written.
type Snapshot []Series

// ParseMetrics reads the Prometheus text exposition format. Comments (HELP
// and TYPE included) and blank lines are skipped, and so is any line that
// does not parse: a scrape is evidence for a figure, and one odd line must
// not cost the rest of the document.
//
// The parser is not the bench's (test/bench/loadgen/promdelta.go), for two
// reasons. The bench is a main package and cannot be imported, and it keys a
// series by its text up to the last closing brace, which is right for what
// the bench does (compare two scrapes series by series) and wrong for what
// the runner does (sum by label). Label values are read properly here,
// escapes and all, so that a `}` or a `,` inside a quoted value — an
// upstream's error message one day, a repo name the next — cannot shift a
// label into the value.
func ParseMetrics(text string) Snapshot {
	var out Snapshot
	for _, line := range strings.Split(text, "\n") {
		if s, ok := parseLine(line); ok {
			out = append(out, s)
		}
	}
	return out
}

// parseLine reads `name[{label="value",…}] value [timestamp]`.
func parseLine(line string) (Series, bool) {
	line = strings.TrimSpace(line)
	if line == "" || line[0] == '#' {
		return Series{}, false
	}
	i := 0
	for i < len(line) && isNameByte(line[i], i == 0) {
		i++
	}
	if i == 0 {
		return Series{}, false
	}
	s := Series{Name: line[:i], Labels: map[string]string{}}
	rest := strings.TrimLeft(line[i:], " \t")
	if strings.HasPrefix(rest, "{") {
		var ok bool
		rest, ok = parseLabels(rest[1:], s.Labels)
		if !ok {
			return Series{}, false
		}
	}
	// What follows is the value and, optionally, a timestamp in
	// milliseconds, which the runner has no use for: it takes its own
	// snapshots and knows when.
	fields := strings.Fields(rest)
	if len(fields) == 0 || len(fields) > 2 {
		return Series{}, false
	}
	// ParseFloat takes "NaN", "+Inf" and "-Inf", which are the format's own
	// spellings, and the exponent notation the product writes large gauges
	// in (5.19757791232e+11).
	v, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return Series{}, false
	}
	s.Value = v
	return s, true
}

// parseLabels reads label pairs up to the closing brace, into labels, and
// returns what follows the brace. Whitespace between the tokens and a
// trailing comma are accepted, as the format allows.
func parseLabels(s string, labels map[string]string) (string, bool) {
	for {
		s = strings.TrimLeft(s, " \t,")
		if s == "" {
			return "", false
		}
		if s[0] == '}' {
			return s[1:], true
		}
		i := 0
		for i < len(s) && isNameByte(s[i], i == 0) {
			i++
		}
		if i == 0 {
			return "", false
		}
		name := s[:i]
		s = strings.TrimLeft(s[i:], " \t")
		if !strings.HasPrefix(s, "=") {
			return "", false
		}
		s = strings.TrimLeft(s[1:], " \t")
		if !strings.HasPrefix(s, `"`) {
			return "", false
		}
		value, n, ok := unquote(s[1:])
		if !ok {
			return "", false
		}
		labels[name] = value
		s = s[1+n:]
	}
}

// unquote reads a label value up to its closing quote. The format escapes
// three characters in a value: \\, \" and \n. It returns the value and how
// many bytes of s it used, the closing quote included.
func unquote(s string) (string, int, bool) {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case '"':
			return b.String(), i + 1, true
		case '\\':
			if i+1 == len(s) {
				return "", 0, false
			}
			i++
			switch s[i] {
			case 'n':
				b.WriteByte('\n')
			default: // \\ and \" are the character itself
				b.WriteByte(s[i])
			}
		default:
			b.WriteByte(c)
		}
	}
	return "", 0, false
}

// isNameByte says whether c may appear in a metric or label name at that
// place: [a-zA-Z_:][a-zA-Z0-9_:]*.
func isNameByte(c byte, first bool) bool {
	switch {
	case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c == '_', c == ':':
		return true
	case c >= '0' && c <= '9':
		return !first
	}
	return false
}

// Sum adds the values of every series called name whose labels satisfy
// where; a nil where takes them all. A name the snapshot does not hold sums
// to 0, which is what a counter that has not been created yet means.
func (s Snapshot) Sum(name string, where func(labels map[string]string) bool) float64 {
	var sum float64
	for _, x := range s {
		if x.Name == name && (where == nil || where(x.Labels)) {
			sum += x.Value
		}
	}
	return sum
}
