package upstream

import (
	"context"
	"net/http"
)

// postKey marks the context of a Post request, which is what checkRedirect
// reads to follow no redirect at all.
type postKey struct{}

func isPost(ctx context.Context) bool { return ctx.Value(postKey{}) != nil }

// Post sends one POST with its body to the upstream, without retry: the npm
// audit endpoints, which a client posts its lockfile's packages to (npm spec
// §4.5, §6). It is the one request of the client that writes something, and
// it is fenced like the others: the URL must be on the upstream's host or one
// of its file_hosts (checkURL), the answer is asked for as it is stored
// (Accept-Encoding: identity), the breaker and the counters see it as they
// see a Fetch, and a Bearer challenge is answered with the body sent whole a
// second time. The caller must close the body of the answer, as for Fetch.
//
// The caller's Authorization is dropped, whatever the host: the header a
// format hands over is built from what a client sent, and the only
// credentials an upstream ever sees are the ones its configuration gives it
// (npm spec §4.6). header itself is left as it was.
//
// Redirects are not followed, and a 3xx is returned as the answer. Go would
// turn a 302 or a 303 into a GET without the body and replay a 307 or a 308
// wherever it points; neither is a request anybody asked for, and an audit
// endpoint that moves is the operator's to configure, not the mirror's to
// guess.
func (c *Client) Post(ctx context.Context, rawurl string, header http.Header, body []byte) (*http.Response, error) {
	h := header.Clone()
	if h == nil {
		h = http.Header{}
	}
	h.Del("Authorization")
	if body == nil {
		body = []byte{} // a POST always has a body, if only an empty one
	}
	return c.do(context.WithValue(ctx, postKey{}, true), http.MethodPost, rawurl, h, true, body)
}
