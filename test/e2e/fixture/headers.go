package fixture

import (
	"net/http"
	"sort"
	"strings"
	"sync"
)

// Headers is what a fixture was sent besides the path: every request header
// as "Name: value", the user and password of Basic authentication decoded,
// and the query string. The matrix greps it for the clients' tokens, which
// must never reach an upstream (auth spec §6.4, acceptance criterion 9): a
// Basic credential is base64 on the wire, so it is kept decoded as well.
// Values are kept once each, so a whole matrix run stays small.
type Headers struct {
	mu   sync.Mutex
	seen map[string]struct{}
}

// wrap records every request before next answers it.
func (h *Headers) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.record(r)
		next.ServeHTTP(w, r)
	})
}

func (h *Headers) record(r *http.Request) {
	var vals []string
	for name, vs := range r.Header {
		for _, v := range vs {
			vals = append(vals, name+": "+v)
		}
	}
	if user, pass, ok := r.BasicAuth(); ok {
		vals = append(vals, "basic user: "+user, "basic password: "+pass)
	}
	if r.URL.RawQuery != "" {
		vals = append(vals, "query: "+r.URL.RawQuery)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.seen == nil {
		h.seen = map[string]struct{}{}
	}
	for _, v := range vals {
		h.seen[v] = struct{}{}
	}
}

// Containing lists, sorted, what the fixture was sent that contains s.
func (h *Headers) Containing(s string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for v := range h.seen {
		if strings.Contains(v, s) {
			out = append(out, v)
		}
	}
	sort.Strings(out)
	return out
}
