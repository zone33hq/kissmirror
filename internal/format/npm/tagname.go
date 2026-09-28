package npm

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/jonhicks/kissmirror/internal/semver"
)

// maxTag is the longest dist-tag name (Plan R ruling R9), in bytes: a tag
// is written into a URL and a record's file name, like a package name.
const maxTag = maxName

// CheckTagName is the rule for a dist-tag's name (Plan R ruling R9): not
// empty, at most 214 bytes, only the characters encodeURIComponent leaves
// as they are (so no "/", which the store's pointer name refuses too), and
// not a semver range. npm refuses the last itself ("Tag name must not be a
// valid SemVer range", lib/commands/dist-tag.js): a tag named "1.x" or
// "v2" could not be told from a range in `npm install name@1.x`. A case of
// latest that is not latest is refused as well (Plan R ruling R43): every
// package has latest, and a case-insensitive filesystem keeps the two as
// one record; the refusal is audited "tag case", as the core's is. Its
// refusals are 400 Refusals.
func CheckTagName(tag string) error {
	switch {
	case tag == "":
		return badRequest("the dist-tag name is empty")
	case len(tag) > maxTag:
		return badRequest("the dist-tag name is longer than %d bytes", maxTag)
	}
	for i := 0; i < len(tag); i++ {
		if !urlSafe(tag[i]) {
			return badRequest("dist-tag %.80q can only contain URL-friendly characters", tag)
		}
	}
	if semver.IsRange(tag) {
		return badRequest("Tag name must not be a valid SemVer range: %s", tag)
	}
	if tag != "latest" && strings.EqualFold(tag, "latest") {
		return &Refusal{Status: http.StatusBadRequest, audit: "tag case",
			Msg: fmt.Sprintf("the dist-tag %q differs only by case from latest, which every package has, and a case-insensitive filesystem keeps them as one", tag)}
	}
	return nil
}

// MaxDistTagBody is the largest body of a dist-tag PUT (Plan R ruling R9):
// a JSON string naming a version, which is at most semver.MaxLength bytes.
const MaxDistTagBody = 256

// ReadDistTagBody reads the body of PUT /-/package/<name>/dist-tags/<tag>:
// the version the tag is set to, as a JSON string (npm, pnpm and yarn send
// "1.0.0" with Content-Type application/json, survey §3.3). A body of more
// than MaxDistTagBody bytes is a 413 Refusal, one that is not a JSON string
// naming a version in its canonical form (the form a packument lists,
// CheckPublishVersion) a 400; whether the package has that version is
// the caller's question. An error that is not a Refusal is the body's own.
func ReadDistTagBody(body io.Reader) (string, error) {
	b, err := io.ReadAll(io.LimitReader(body, MaxDistTagBody+1))
	switch {
	case err != nil:
		return "", fmt.Errorf("npm: reading the body: %w", err)
	case len(b) > MaxDistTagBody:
		return "", tooLarge("the dist-tag body is larger than %d bytes", MaxDistTagBody)
	}
	var version string
	if json.Unmarshal(b, &version) != nil {
		return "", badRequest("the dist-tag body is not a JSON string naming a version")
	}
	if CheckPublishVersion(version) != nil {
		return "", badRequest("the dist-tag body %.80q does not name a version as the packument lists it", version)
	}
	return version, nil
}
