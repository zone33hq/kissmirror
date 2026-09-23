package guides

import (
	"strings"
)

// Text renders a guide as the plain text `kissmirror client-config` prints
// (spec §11.2): the same content as the page, in a terminal.
//
// Snippet bodies are written flush left and never indented or decorated, so
// that a user can select one and paste it without cleaning it up first; the
// headings around them are what makes the shape readable.
func Text(g Guide) string {
	var b strings.Builder
	title := g.Title
	if title == "" {
		title = g.Format + "/" + g.Env
	}
	heading(&b, title, '=')
	if g.Purpose != "" {
		b.WriteString(g.Purpose)
		b.WriteString("\n\n")
	}
	for _, s := range g.Snippets {
		heading(&b, s.Title+"  ["+s.ID+"]", '-')
		b.WriteString(s.Body)
		b.WriteString("\n\n")
	}
	if g.Check != "" {
		heading(&b, "Check that traffic goes through KissMirror", '-')
		b.WriteString(g.Check)
		b.WriteString("\n\n")
	}
	if len(g.Pitfalls) > 0 {
		heading(&b, "Pitfalls", '-')
		for _, p := range g.Pitfalls {
			b.WriteString("  - ")
			b.WriteString(p)
			b.WriteByte('\n')
		}
		b.WriteByte('\n')
	}
	return b.String()
}

// heading writes a title underlined with rule, the way a plain-text document
// marks a section without any markup to read.
func heading(b *strings.Builder, title string, rule byte) {
	b.WriteString(title)
	b.WriteByte('\n')
	// The rule counts runes, not bytes: an accented title is underlined to
	// its own width, which is what a translation needs.
	b.WriteString(strings.Repeat(string(rule), len([]rune(title))))
	b.WriteString("\n\n")
}
