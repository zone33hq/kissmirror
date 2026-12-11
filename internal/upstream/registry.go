package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zone33hq/kissmirror/internal/buildinfo"
	"github.com/zone33hq/kissmirror/internal/metrics"
)

// What the OCI distribution API adds to the client of step 1 (OCI spec §7):
// Bearer tokens from a realm, the redirect policy of blob downloads, and
// Docker Hub's rate-limit headers.

const (
	// tokenMargin is how long before the end of its life a token stops being
	// used, so that a request never leaves with a token that expires on the
	// way (OCI spec §7.1).
	tokenMargin = 30 * time.Second
	// tokenLife is the life of a token whose answer gives none. The brief of
	// Plan E sets it; a registry that meant less answers 401 to the token,
	// which is then forgotten and replaced (Client.do).
	tokenLife = 300 * time.Second
	// tokenTimeout bounds one token request. It belongs to every request that
	// waits for the token, so it does not hang on the context of the first.
	tokenTimeout = 30 * time.Second
	// maxTokenBody is the largest token answer that is read: a JWT is a few
	// KiB, and a realm is a host the upstream names, not one the operator did.
	maxTokenBody = 1 << 20
	// maxTokens bounds the cache: one scope per image name, and a mirror
	// asked for many images keeps only the tokens that are still good.
	maxTokens = 4096
	// budgetEventEvery bounds how often a low pull budget is announced
	// (OCI spec §7.3).
	budgetEventEvery = time.Hour
)

// challenge is the Bearer challenge of a 401 (RFC 6750 §3, OCI spec §7.1).
type challenge struct {
	realm, service, scope string
}

// parseChallenge returns the first Bearer challenge of the WWW-Authenticate
// headers. A challenge without a realm is none: there is nowhere to ask. Nor
// is one whose realm is no http URL: the Hugging Face Hub challenges every
// anonymous request it refuses with Bearer realm="Authentication required",
// a sentence and not a token service, and its 401 is its answer (AI spec
// §5.4, survey U8).
func parseChallenge(h http.Header) (challenge, bool) {
	for _, v := range h.Values("WWW-Authenticate") {
		scheme, rest, _ := strings.Cut(strings.TrimSpace(v), " ")
		if !strings.EqualFold(scheme, "Bearer") {
			continue
		}
		params := authParams(rest)
		if params["realm"] == "" {
			continue
		}
		if u, err := url.Parse(params["realm"]); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			continue
		}
		return challenge{realm: params["realm"], service: params["service"], scope: params["scope"]}, true
	}
	return challenge{}, false
}

// authParams reads the comma-separated name=value pairs of a challenge. A
// value is a token or a quoted string, in which a backslash escapes the next
// character and a comma is part of the value: scopes carry commas
// ("repository:a:pull,push"). Names are compared without case.
func authParams(s string) map[string]string {
	out := map[string]string{}
	for {
		s = strings.TrimLeft(s, " \t,")
		name, rest, ok := strings.Cut(s, "=")
		if !ok {
			return out
		}
		name = strings.ToLower(strings.TrimSpace(name))
		rest = strings.TrimLeft(rest, " \t")
		var value strings.Builder
		if strings.HasPrefix(rest, `"`) {
			i := 1
			for ; i < len(rest) && rest[i] != '"'; i++ {
				if rest[i] == '\\' && i+1 < len(rest) {
					i++
				}
				value.WriteByte(rest[i])
			}
			s = rest[min(i+1, len(rest)):]
		} else {
			end := strings.IndexByte(rest, ',')
			if end < 0 {
				end = len(rest)
			}
			value.WriteString(strings.TrimSpace(rest[:end]))
			s = rest[end:]
		}
		out[name] = value.String()
	}
}

// scopeOf returns the pull scope of the repository a registry URL is about:
// "/v2/<name>/<manifests|blobs|tags|referrers>/<reference>", after whatever
// path the upstream's URL carries. It is how a held token is found before a
// request is sent; a URL that is not of that shape has no scope, and gets its
// token from the challenge, if one comes. The name is everything between
// "/v2/" and the last two segments, because a name can itself hold a
// segment called "manifests".
func scopeOf(rawurl string) string {
	u, err := url.Parse(rawurl)
	if err != nil {
		return ""
	}
	_, rest, ok := strings.Cut(u.Path, "/v2/")
	if !ok {
		return ""
	}
	parts := strings.Split(rest, "/")
	if len(parts) < 3 {
		return ""
	}
	switch parts[len(parts)-2] {
	case "manifests", "blobs", "tags", "referrers":
	default:
		return ""
	}
	return "repository:" + strings.Join(parts[:len(parts)-2], "/") + ":pull"
}

// tokens is the token cache of one upstream: per scope, until the token is
// tokenMargin from its end, with one request to the realm per scope at a time.
type tokens struct {
	mu    sync.Mutex
	held  map[string]heldToken
	calls map[string]*tokenCall
}

type heldToken struct {
	value string
	until time.Time
}

// tokenCall is a token request in progress, which every request of the same
// scope waits for.
type tokenCall struct {
	done  chan struct{}
	value string
	err   error
}

func newTokens() tokens {
	return tokens{held: map[string]heldToken{}, calls: map[string]*tokenCall{}}
}

// get returns the token held for scope, or "".
func (t *tokens) get(scope string, now time.Time) string {
	if scope == "" {
		return ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if h, ok := t.held[scope]; ok && now.Before(h.until) {
		return h.value
	}
	return ""
}

// forget drops the token of scope if it is still the one given.
func (t *tokens) forget(scope, value string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if h, ok := t.held[scope]; ok && h.value == value {
		delete(t.held, scope)
	}
}

// put keeps a token. A full cache first sheds what has expired, then, if
// that is not enough, everything: a token that is dropped only costs one
// challenge.
func (t *tokens) put(scope, value string, until, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.held) >= maxTokens {
		for k, h := range t.held {
			if !now.Before(h.until) {
				delete(t.held, k)
			}
		}
		if len(t.held) >= maxTokens {
			clear(t.held)
		}
	}
	t.held[scope] = heldToken{value: value, until: until}
}

// token returns a token for the challenge: the one held for its scope, or a
// new one from the realm. Concurrent requests of one scope share one request
// to the realm, which runs on its own deadline: a caller who leaves does not
// fail the others.
//
// The realm's request starts from an empty context, not from the caller's
// without its cancellation: nothing the caller's context carries belongs to
// it. The mark of a blob fetch in particular would apply the blob's redirect
// rule to the token request (review 1, F11), which OCI spec §7.2 keeps under
// step 1's rule, and would make that rule depend on which request of the
// scope happened to lead the flight.
func (c *Client) token(ctx context.Context, ch challenge) (string, error) {
	now := c.now()
	if v := c.tokens.get(ch.scope, now); v != "" {
		return v, nil
	}
	t := &c.tokens
	t.mu.Lock()
	call := t.calls[ch.scope]
	leader := call == nil
	if leader {
		call = &tokenCall{done: make(chan struct{})}
		t.calls[ch.scope] = call
	}
	t.mu.Unlock()
	if leader {
		tctx, cancel := context.WithTimeout(context.Background(), tokenTimeout)
		value, life, err := c.fetchToken(tctx, ch)
		cancel()
		if err == nil && life > tokenMargin {
			t.put(ch.scope, value, now.Add(life-tokenMargin), now)
		}
		t.mu.Lock()
		delete(t.calls, ch.scope)
		t.mu.Unlock()
		call.value, call.err = value, err
		close(call.done)
	}
	select {
	case <-call.done:
		return call.value, call.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// realmRefusedError is a token realm refusing the scope of a challenge: the
// registry's way of saying that it has no such image for this client. ghcr.io
// answers 403 from its realm for an unknown or private repository, and that
// refusal appears nowhere else. do turns it into the registry's own
// challenge, which the tag lookup reads as "not found" (OCI spec §7.1, §15).
// Its message names the realm's host and its status, never the token or the
// query of the token request.
type realmRefusedError struct{ err error }

func (e *realmRefusedError) Error() string { return e.err.Error() }

// refusedAnswer is what a request is answered when the realm refused the
// scope of its challenge: the registry's challenge itself, its 401 status
// and its headers (WWW-Authenticate among them), with no body. The body of
// the challenge was drained for the retry that did not happen, so its
// length and its encoding no longer describe anything and are dropped: a
// pass-through relays those headers to a client.
func refusedAnswer(challenged *http.Response) *http.Response {
	h := challenged.Header.Clone()
	h.Del("Content-Length")
	h.Del("Content-Encoding")
	return &http.Response{
		Status: challenged.Status, StatusCode: challenged.StatusCode,
		Proto: challenged.Proto, ProtoMajor: challenged.ProtoMajor, ProtoMinor: challenged.ProtoMinor,
		Header: h, Body: http.NoBody, ContentLength: 0, Request: challenged.Request,
	}
}

// trustedRealm reports whether a realm may be sent the upstream's
// credentials: on the upstream's host name, or on a host of its
// token_realms (OCI spec §17).
func (c *Client) trustedRealm(u *url.URL) bool {
	if c.ownHostName(u) {
		return true
	}
	for _, h := range c.Upstream.TokenRealms {
		if strings.EqualFold(h, u.Hostname()) {
			return true
		}
	}
	return false
}

// refusedScope reports whether a realm's answer refuses the scope rather
// than failing (OCI spec §7.1): a 403 always, a 401 only when no credentials
// went with the request. A 401 to credentials is the realm refusing them
// (Docker Hub's realm answers 401 to a wrong password): a misconfiguration
// that must show as the upstream failure it is, never as every image of the
// upstream being gone, as for the Basic registry of step 1.
func refusedScope(status int, sentCredentials bool) bool {
	return status == http.StatusForbidden || (status == http.StatusUnauthorized && !sentCredentials)
}

// fetchToken asks the realm for a token (the token protocol of the Docker
// registry, which every public registry follows). The realm's host is
// neither the upstream's nor a file host, and it is allowed all the same:
// the upstream named it. The upstream's basic credentials go with the
// request, which is how an account raises Docker Hub's pull limit, but only
// to a realm on the upstream's host name or on a host its token_realms lists
// (OCI spec §17): any other realm is asked anonymously, which is how a
// public image is pulled, and its refusal is then an error that says so
// rather than a "not found". An https upstream never sends them to a plain
// http realm. Neither the credentials,
// nor the token, nor the query of the request (the scope names an image)
// reach an error, a log line or an event. A realm that refuses the scope
// (refusedScope) is a *realmRefusedError, which is not a failure of the
// upstream; any other answer than a 200 is one.
func (c *Client) fetchToken(ctx context.Context, ch challenge) (string, time.Duration, error) {
	u, err := url.Parse(ch.realm)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		// Nothing was sent: the failure is remembered and announced like any
		// other, but it is not a request.
		err := fmt.Errorf("upstream %s/%s: the token realm of the challenge is not an http URL", c.Repo, c.Upstream.Name)
		c.failed(err)
		return "", 0, err
	}
	if c.base.Scheme == "https" && u.Scheme != "https" {
		err := fmt.Errorf("upstream %s/%s: refused the token realm %s over plain http", c.Repo, c.Upstream.Name, u.Host)
		c.failed(err)
		return "", 0, err
	}
	q := u.Query()
	if ch.service != "" {
		q.Set("service", ch.service)
	}
	for _, s := range strings.Fields(ch.scope) {
		q.Add("scope", s)
	}
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", 0, fmt.Errorf("upstream %s/%s: token request: %w", c.Repo, c.Upstream.Name, err)
	}
	req.Header.Set("User-Agent", "kissmirror/"+buildinfo.Version)
	sentCredentials, withheld := false, false
	if a := c.Upstream.Auth; a != nil && a.Password() != "" {
		if c.trustedRealm(u) {
			req.SetBasicAuth(a.Username, a.Password())
			sentCredentials = true
		} else {
			withheld = true
		}
	}
	start := time.Now()
	resp, err := c.http.Do(req)
	took := time.Since(start)
	c.observe(took)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			ue.URL = redactURL(ue.URL)
		}
		err = fmt.Errorf("upstream %s/%s: token request: %w", c.Repo, c.Upstream.Name, err)
		c.trace(http.MethodGet, u, 0, err, took)
		c.count("error", true, err)
		return "", 0, err
	}
	defer resp.Body.Close()
	c.trace(http.MethodGet, u, resp.StatusCode, nil, took)
	if resp.StatusCode != http.StatusOK {
		Drain(resp.Body)
		err := fmt.Errorf("upstream %s/%s: the token realm %s answered %d", c.Repo, c.Upstream.Name, u.Host, resp.StatusCode)
		if withheld && (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden) {
			err = fmt.Errorf("%w without the upstream's credentials, which go only to its own host or to the hosts of its token_realms: list %s there if it is the registry's realm",
				err, u.Hostname())
		} else if refusedScope(resp.StatusCode, sentCredentials) {
			// An answer about the image, not a failure of the upstream:
			// counted as a request, neither remembered nor announced.
			c.count(codeClass(resp.StatusCode), false, nil)
			return "", 0, &realmRefusedError{err: err}
		}
		c.count(codeClass(resp.StatusCode), true, err)
		return "", 0, err
	}
	var doc struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxTokenBody))
	if err == nil {
		err = json.Unmarshal(b, &doc)
	}
	value := doc.Token
	if value == "" {
		value = doc.AccessToken
	}
	if err != nil || value == "" {
		// The body is not quoted: it is the token, when it is anything.
		err := fmt.Errorf("upstream %s/%s: the token realm %s gave no token", c.Repo, c.Upstream.Name, u.Host)
		c.count("2xx", true, err)
		return "", 0, err
	}
	c.count("2xx", false, nil)
	life := tokenLife
	if doc.ExpiresIn > 0 {
		life = time.Duration(doc.ExpiresIn) * time.Second
	}
	return value, life, nil
}

// blobFetchKey marks the context of a FetchBlob request, which is what
// checkRedirect reads to apply the blob rule.
type blobFetchKey struct{}

func isBlobFetch(ctx context.Context) bool { return ctx.Value(blobFetchKey{}) != nil }

// FetchBlob is Fetch for a registry blob: a GET or a HEAD whose redirects are
// followed to any https host with the Authorization header dropped (OCI spec
// §7.2); a redirect to http is refused.
//
// Registries send blob downloads to a CDN on a host that changes without
// notice, so no list of hosts can be kept; the bytes are verified against
// their digest by the caller, which is what makes the host irrelevant. What
// is kept from step 1 is the downgrade rule: an https upstream is never led
// to plain http, where the signed URL and the bytes would travel in clear.
// An upstream configured over plain http is not downgraded by a plain http
// redirect, and follows it. A HEAD takes the same path as the GET it stands
// for (review 1, F10): the registry redirects it the same way, and the
// signed URL of the redirect is just as much a secret.
func (c *Client) FetchBlob(ctx context.Context, method, rawurl string, header http.Header) (*http.Response, error) {
	if method != http.MethodGet && method != http.MethodHead {
		return nil, fmt.Errorf("upstream %s/%s: %s is not a method an upstream is asked", c.Repo, c.Upstream.Name, method)
	}
	return c.do(context.WithValue(ctx, blobFetchKey{}, true), method, rawurl, header, true, nil)
}

// blobRedirect is checkRedirect for a blob. The Authorization header never
// follows a redirect, whatever its host: the target is a storage back end
// that the URL's signature authorises, and a token or a password is nothing
// it needs.
func (c *Client) blobRedirect(req *http.Request) error {
	if c.base.Scheme == "https" && req.URL.Scheme != "https" {
		return errors.New("refused a blob redirect from https to plain http")
	}
	req.Header.Del("Authorization")
	return nil
}

// RateLimit is the last ratelimit-limit/-remaining pair seen (Docker Hub), 0
// when unseen.
func (c *Client) RateLimit() (limit, remaining int64, at time.Time) {
	c.rateMu.Lock()
	defer c.rateMu.Unlock()
	return c.rateLimit, c.rateRemaining, c.rateAt
}

// noteRateLimit records Docker Hub's pull budget from an answer that carries
// it, and announces a budget under a tenth of the limit at most once an hour
// (OCI spec §7.3). An answer without the two headers leaves the last pair: a
// blob answer never carries them, and it must not make the budget look
// unknown.
func (c *Client) noteRateLimit(h http.Header) {
	limit, ok := rateValue(h.Get("RateLimit-Limit"))
	if !ok {
		return
	}
	remaining, ok := rateValue(h.Get("RateLimit-Remaining"))
	if !ok {
		return
	}
	now := c.now()
	c.rateMu.Lock()
	c.rateLimit, c.rateRemaining, c.rateAt = limit, remaining, now
	low := limit > 0 && remaining*10 < limit
	say := low && (c.budgetEvent.IsZero() || now.Sub(c.budgetEvent) >= budgetEventEvery)
	if say {
		c.budgetEvent = now
	}
	c.rateMu.Unlock()
	if c.o.Metrics != nil {
		c.o.Metrics.RateLimit.Set(float64(limit), c.Repo, c.Upstream.Name)
		c.o.Metrics.RateRemaining.Set(float64(remaining), c.Repo, c.Upstream.Name)
	}
	if say && c.o.Events != nil {
		c.o.Events.Add(metrics.Event{
			Level: "warn", Repo: c.Repo, Upstream: c.Upstream.Name,
			Message: fmt.Sprintf("upstream %s: docker hub pull budget low (%d/%d)", c.Upstream.Name, remaining, limit),
		})
	}
}

// rateValue reads the count of a rate-limit header, "100;w=21600": the
// number before the first ";". Anything else is not a count.
func rateValue(v string) (int64, bool) {
	n, _, _ := strings.Cut(v, ";")
	i, err := strconv.ParseInt(strings.TrimSpace(n), 10, 64)
	if err != nil || i < 0 {
		return 0, false
	}
	return i, true
}
