package apt

import (
	"bytes"
	"compress/gzip"
	"io"
	"strings"

	"github.com/ulikunitz/xz"
)

// The two helpers that build archive files in memory: the parsers' tests and
// the format's fake upstream both use them.

// clearsign wraps a text the way gpg --clearsign does, with a fake
// signature, dash-escaping the lines that start with "-".
func clearsign(text string, crlf bool) string {
	var b strings.Builder
	b.WriteString(beginSigned + "\nHash: SHA512\n\n")
	for _, line := range strings.SplitAfter(text, "\n") {
		if strings.HasPrefix(line, "-") {
			b.WriteString("- ")
		}
		b.WriteString(line)
	}
	b.WriteString(beginSignature + "\n\niHUEARYKAB0WIQRmYWtlIHNpZ25hdHVyZSBmb3IgdGVzdHMAAAA=\n=fake\n-----END PGP SIGNATURE-----\n")
	if crlf {
		return strings.ReplaceAll(b.String(), "\n", "\r\n")
	}
	return b.String()
}

func compress(text, ext string) string {
	var b bytes.Buffer
	switch ext {
	case ".gz":
		w := gzip.NewWriter(&b)
		io.WriteString(w, text)
		w.Close()
	case ".xz":
		w, err := xz.NewWriter(&b)
		if err != nil {
			panic(err)
		}
		io.WriteString(w, text)
		w.Close()
	default:
		return text
	}
	return b.String()
}
