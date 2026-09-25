package npm

import (
	"bytes"
	"encoding/json"
)

// The functions of this file walk JSON text that json.Valid has accepted,
// without decoding it: a registry document is megabytes, and what the
// mirror changes in it is a few bytes per version (review 1 C1). Every
// position they return is an index into the text they were given, so that
// a caller copies the upstream's bytes rather than a re-encoding of them.
// On text that is not valid JSON their results mean nothing: they are never
// called on any.

// member is one member of a JSON object: the key as written, quotes and
// escapes included, where the key starts, and where its value starts and
// ends. b[at:end] is the whole member.
type member struct {
	key            []byte
	at, start, end int
}

// members lists the members of the object whose '{' is at b[i], in the
// order they are written, duplicates included.
func members(b []byte, i int) []member {
	var out []member
	eachMember(b, i, func(m member) { out = append(out, m) })
	return out
}

// eachMember calls fn with each member of the object whose '{' is at b[i],
// in the order they are written, duplicates included. It allocates
// nothing: it is what reads the members of every version.
func eachMember(b []byte, i int, fn func(member)) {
	walkMembers(b, i, func(key []byte, at, start int) int {
		end := valueEnd(b, start)
		fn(member{key: key, at: at, start: start, end: end})
		return end
	})
}

// walkMembers calls fn with each member of the object whose '{' is at b[i]:
// its key as written, where the key starts, and where the value starts. fn
// reads the value however it needs to and returns the index just past it,
// and walkMembers returns the index just past the object. Unlike
// eachMember, it never finds a value's end before fn has read the value: a
// caller that descends into the values reads each byte of the text once,
// where finding every end first read a subtree once per level above it
// (re-review 1 N1).
func walkMembers(b []byte, i int, fn func(key []byte, at, start int) (end int)) int {
	j := skipSpace(b, i+1)
	if b[j] == '}' {
		return j + 1
	}
	for {
		keyEnd := stringEnd(b, j)
		start := skipSpace(b, skipSpace(b, keyEnd)+1) // past the ':'
		j = skipSpace(b, fn(b[j:keyEnd], j, start))
		if b[j] != ',' {
			return j + 1 // past the '}'
		}
		j = skipSpace(b, j+1)
	}
}

// walkElements is walkMembers for the array whose '[' is at b[i]: fn gets
// where each element starts and returns where it ends.
func walkElements(b []byte, i int, fn func(start int) (end int)) int {
	j := skipSpace(b, i+1)
	if b[j] == ']' {
		return j + 1
	}
	for {
		j = skipSpace(b, fn(j))
		if b[j] != ',' {
			return j + 1 // past the ']'
		}
		j = skipSpace(b, j+1)
	}
}

// nestsDeeper reports whether the text b nests objects and arrays more
// than limit levels deep. It reads b once and allocates nothing, and it
// reads any text, JSON or not.
func nestsDeeper(b []byte, limit int) bool {
	depth := 0
	for i := 0; i < len(b); i++ {
		switch b[i] {
		case '"':
			i = stringEnd(b, i) - 1
		case '{', '[':
			if depth++; depth > limit {
				return true
			}
		case '}', ']':
			depth--
		}
	}
	return false
}

// keyText is a member's key as a Go string, the way encoding/json reads it
// into a map: escapes undone, invalid UTF-8 replaced. Two keys that read the
// same are the same key, the later one winning, as for json.Unmarshal.
func keyText(raw []byte) string {
	if bytes.IndexByte(raw, '\\') < 0 && ascii(raw) {
		return string(raw[1 : len(raw)-1])
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return s
}

// ascii reports whether b is plain ASCII, the fast path of keyText: a key
// with anything else in it is left to encoding/json, which replaces invalid
// UTF-8 the way a decoder of the whole document would.
func ascii(b []byte) bool {
	for _, c := range b {
		if c >= 0x80 {
			return false
		}
	}
	return true
}

// stringText is a JSON string value as a Go string; ok is false when the
// value is not a string.
func stringText(raw []byte) (string, bool) {
	if len(raw) == 0 || raw[0] != '"' {
		return "", false
	}
	if bytes.IndexByte(raw, '\\') < 0 && ascii(raw) {
		return string(raw[1 : len(raw)-1]), true
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return "", false
	}
	return s, true
}

// skipSpace is the index of the first byte at or after i that is not JSON
// whitespace, or len(b).
func skipSpace(b []byte, i int) int {
	for i < len(b) {
		switch b[i] {
		case ' ', '\t', '\n', '\r':
			i++
		default:
			return i
		}
	}
	return i
}

// stringEnd is the index just past the string whose opening quote is at
// b[i].
func stringEnd(b []byte, i int) int {
	for j := i + 1; j < len(b); {
		k := bytes.IndexAny(b[j:], `"\`)
		if k < 0 {
			return len(b)
		}
		j += k
		if b[j] == '\\' {
			j += 2 // the escaped character, whatever it is, ends nothing
			continue
		}
		return j + 1
	}
	return len(b)
}

// valueEnd is the index just past the value that starts at b[i].
func valueEnd(b []byte, i int) int {
	switch b[i] {
	case '"':
		return stringEnd(b, i)
	case '{', '[':
		depth := 0
		for j := i; j < len(b); j++ {
			switch b[j] {
			case '"':
				j = stringEnd(b, j) - 1
			case '{', '[':
				depth++
			case '}', ']':
				if depth--; depth == 0 {
					return j + 1
				}
			}
		}
		return len(b)
	}
	// A number, true, false or null: it ends where the text around it
	// resumes.
	j := i
	for j < len(b) {
		switch b[j] {
		case ',', '}', ']', ' ', '\t', '\n', '\r':
			return j
		}
		j++
	}
	return j
}

// keyIs reports whether a member's key reads as name. It allocates nothing
// for a key written without escapes, which is every key in practice.
func keyIs(raw []byte, name string) bool {
	if bytes.IndexByte(raw, '\\') < 0 {
		return len(raw) == len(name)+2 && string(raw[1:len(raw)-1]) == name
	}
	return keyText(raw) == name
}
