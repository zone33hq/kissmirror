package npm

import (
	"errors"
	"fmt"
	"net/http"
)

// ErrRefused is what every Refusal is: a request of a hosted repo that the
// server refuses for what the client sent (Plan R ruling R15). An error of
// the parsers of this package that is not ErrRefused is not the client's
// request: the body failed (a client that went away, an idle timeout), or
// the writer the tarball goes to did.
var ErrRefused = errors.New("npm: the request is refused")

// Refusal is a refusal of a hosted request, with the status it is answered
// with and the text of its answer, {"error": Msg}, which npm, pnpm and yarn
// all print (survey §3.1). Msg is also the reason the refusal is audited
// with, unless the refusal names another (audit).
type Refusal struct {
	Status int // 400, 403, 409 or 413
	Msg    string
	// kind is the more particular error the refusal also is, such as
	// ErrBadTarball; nil for none.
	kind error
	// audit is the reason the refusal is audited with when it is not Msg:
	// the core's own words for the same refusal, such as "tag case" (Plan
	// R ruling R43).
	audit string
}

func (e *Refusal) Error() string { return "npm: " + e.Msg }

// reason is the reason the refusal is audited with.
func (e *Refusal) reason() string {
	if e.audit != "" {
		return e.audit
	}
	return e.Msg
}

func (e *Refusal) Is(target error) bool {
	return target == ErrRefused || (e.kind != nil && target == e.kind)
}

// badRequest is a 400 Refusal.
func badRequest(format string, a ...any) error {
	return &Refusal{Status: http.StatusBadRequest, Msg: fmt.Sprintf(format, a...)}
}

// tooLarge is a 413 Refusal.
func tooLarge(format string, a ...any) error {
	return &Refusal{Status: http.StatusRequestEntityTooLarge, Msg: fmt.Sprintf(format, a...)}
}
