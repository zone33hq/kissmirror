package hf

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"unicode"
)

// The error codes huggingface_hub turns into its typed exceptions
// (utils/_http.py, hf_raise_for_status), and the mirror's own for a policy
// refusal (AI spec §5.4). A 403 without a code the client knows prints
// X-Error-Message, which is why every refusal carries one.
const (
	codeRepoNotFound     = "RepoNotFound"
	codeRevisionNotFound = "RevisionNotFound"
	codeEntryNotFound    = "EntryNotFound"
	codeGatedRepo        = "GatedRepo"
	codePolicyRefused    = "PolicyRefused"
)

// The headers of an error, and of a file answer, that huggingface_hub reads.
const (
	headerErrorCode    = "X-Error-Code"
	headerErrorMessage = "X-Error-Message"
	headerRepoCommit   = "X-Repo-Commit"
	headerLinkedETag   = "X-Linked-Etag"
	headerLinkedSize   = "X-Linked-Size"
)

// maxMessage bounds X-Error-Message: a header is not a document.
const maxMessage = 1024

// writeError answers an error as the Hub does (§5.4): the status, the code
// and the message in headers, where the client reads them, and the message
// in the body as the API's {"error": ...}. commit, when known, is the
// X-Repo-Commit of an EntryNotFound, by which the client remembers that the
// file is absent at that commit (file_download.py). It sets nothing a
// caller left in the header map from an answer it abandoned: those are
// cleared first.
func writeError(w http.ResponseWriter, r *http.Request, status int, code, msg, commit string) int {
	h := w.Header()
	for _, k := range []string{"Content-Length", "Content-Range", "Content-Encoding", "ETag", "Last-Modified",
		"Cache-Control", "Content-Disposition", "Accept-Ranges", headerLinkedETag, headerLinkedSize, headerRepoCommit} {
		h.Del(k)
	}
	msg = headerText(msg)
	body, _ := json.Marshal(struct {
		Error string `json:"error"`
	}{msg})
	if code != "" {
		h.Set(headerErrorCode, code)
	}
	h.Set(headerErrorMessage, msg)
	if commit != "" {
		h.Set(headerRepoCommit, commit)
	}
	h.Set("Content-Type", "application/json")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	if r.Method == http.MethodHead {
		return 0
	}
	n, _ := w.Write(body)
	return n
}

// headerText is a message fit for a header value: control characters
// become spaces, and it is cut to maxMessage bytes on a rune boundary. A
// file name the message quotes is the client's own text.
func headerText(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	if len(s) <= maxMessage {
		return s
	}
	cut := maxMessage
	for cut > 0 && !utf8Start(s[cut]) {
		cut--
	}
	return s[:cut]
}

func utf8Start(b byte) bool { return b&0xC0 != 0x80 }
