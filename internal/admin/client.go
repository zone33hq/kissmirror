package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// DefaultTimeout bounds one admin call. A purge of a large repo is the long
// one; it is still bounded, because `kissmirror admin` is a command a person
// is waiting on, and a hung call with no timeout looks like a hung instance.
const DefaultTimeout = 5 * time.Minute

// Client calls the admin API. Base is the instance's admin URL; a zero HTTP
// takes a client with DefaultTimeout.
type Client struct {
	Base string
	HTTP *http.Client
}

// New returns a client for a base URL or a listen address: `admin_listen` is
// written as "127.0.0.1:8081", which is not a URL, and --admin is usually
// pasted as one. Both are accepted, so that neither the operator nor the
// command has to convert.
func New(base string) *Client { return &Client{Base: URLFor(base)} }

// URLFor turns a listen address into the URL that reaches it. A wildcard host
// ("", "0.0.0.0", "::") becomes loopback: that is where the caller is, and it
// is the only address the admin listener is meant to be reached on (§11.1).
func URLFor(base string) string {
	base = strings.TrimSuffix(strings.TrimSpace(base), "/")
	if base == "" {
		return ""
	}
	if strings.HasPrefix(base, "http://") || strings.HasPrefix(base, "https://") {
		return base
	}
	host, port, err := net.SplitHostPort(base)
	if err != nil {
		return "http://" + base
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port)
}

func (c *Client) client() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: DefaultTimeout}
}

// Status returns the /_status document as it was sent, so that `admin status`
// prints exactly what the instance said and a field added in a later version
// reaches the operator without a change here.
func (c *Client) Status(ctx context.Context) (json.RawMessage, error) {
	var raw json.RawMessage
	if err := c.do(ctx, http.MethodGet, PathStatus, nil, nil, &raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// ObjectsQuery is what `admin ls` asks for.
type ObjectsQuery struct {
	Repo     string
	Upstream string
	Glob     string
	Limit    int
	// Walk asks for a walk of the store in place of the index, which is the
	// only answer available while the index is being rebuilt (ruling 2).
	Walk bool
}

// Objects lists the cached objects of one repo.
func (c *Client) Objects(ctx context.Context, q ObjectsQuery) (ObjectsResult, error) {
	values := url.Values{}
	values.Set("repo", q.Repo)
	if q.Upstream != "" {
		values.Set("upstream", q.Upstream)
	}
	if q.Glob != "" {
		values.Set("glob", q.Glob)
	}
	if q.Limit > 0 {
		values.Set("limit", strconv.Itoa(q.Limit))
	}
	if q.Walk {
		values.Set("walk", "1")
	}
	var res ObjectsResult
	err := c.do(ctx, http.MethodGet, PathObjects, values, nil, &res)
	return res, err
}

// Search finds objects whose key or package name contains text.
func (c *Client) Search(ctx context.Context, text string, limit int, walk bool) (ObjectsResult, error) {
	values := url.Values{}
	values.Set("q", text)
	if limit > 0 {
		values.Set("limit", strconv.Itoa(limit))
	}
	if walk {
		values.Set("walk", "1")
	}
	var res ObjectsResult
	err := c.do(ctx, http.MethodGet, PathSearch, values, nil, &res)
	return res, err
}

// Blobs lists the blobs of the shared tree with their reference counts, one
// page at a time: after is the last digest of the previous page, empty for
// the first.
func (c *Client) Blobs(ctx context.Context, after string, limit int, walk bool) (BlobsResult, error) {
	values := url.Values{}
	if after != "" {
		values.Set("after", after)
	}
	if limit > 0 {
		values.Set("limit", strconv.Itoa(limit))
	}
	if walk {
		values.Set("walk", "1")
	}
	var res BlobsResult
	err := c.do(ctx, http.MethodGet, PathBlobs, values, nil, &res)
	return res, err
}

// Purge deletes objects, sidecars and rows.
func (c *Client) Purge(ctx context.Context, req PurgeRequest, walk bool) (PurgeResult, error) {
	var res PurgeResult
	err := c.do(ctx, http.MethodPost, PathPurge, walkValues(walk), req, &res)
	return res, err
}

// Invalidate makes the next request for each matching object revalidate.
func (c *Client) Invalidate(ctx context.Context, req InvalidateRequest, walk bool) (InvalidateResult, error) {
	var res InvalidateResult
	err := c.do(ctx, http.MethodPost, PathInvalidate, walkValues(walk), req, &res)
	return res, err
}

// Cleanup runs one cleanup pass now and returns the report as it was sent.
func (c *Client) Cleanup(ctx context.Context) (json.RawMessage, error) {
	var res CleanupResult
	if err := c.do(ctx, http.MethodPost, PathCleanup, nil, nil, &res); err != nil {
		return nil, err
	}
	return res.Cleanup, nil
}

func walkValues(walk bool) url.Values {
	if !walk {
		return nil
	}
	return url.Values{"walk": []string{"1"}}
}

// Error is a failure the instance reported, with the status it answered. A
// caller can tell a 503 — the index is rebuilding — from a mistake in the
// request.
type Error struct {
	Status  int
	Message string
	// Deleted and Bytes are what a purge had already removed when it stopped;
	// they are zero for every other call. Purging is idempotent, so the
	// operator can run it again — but they are told what is already gone.
	Deleted int
	Bytes   int64
}

func (e *Error) Error() string { return e.Message }

// NotReady reports whether the instance is not ready to answer: its index
// does not describe the store yet, or the piece the endpoint needs is not
// there (no cleanup worker, no status document). It is the one class of
// failure a retry — and, for the index, walk=1 — can do something about.
func (e *Error) NotReady() bool { return e.Status == http.StatusServiceUnavailable }

// Do performs one call of any endpoint and decodes the answer into out, nil
// to discard it. It is exported for the auth step's endpoints (package
// authapi), whose documents this package cannot name. body is marshalled to
// JSON; a json.RawMessage goes as it is.
func (c *Client) Do(ctx context.Context, method, path string, values url.Values, body, out any) error {
	return c.do(ctx, method, path, values, body, out)
}

// do performs one call and decodes the answer.
func (c *Client) do(ctx context.Context, method, path string, values url.Values, body, out any) error {
	if c.Base == "" {
		return errors.New("admin: no admin URL (pass --admin, or set admin_listen in the configuration)")
	}
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("admin: %w", err)
		}
		reader = bytes.NewReader(b)
	}
	u := URLFor(c.Base) + path
	if len(values) > 0 {
		u += "?" + values.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, reader)
	if err != nil {
		return fmt.Errorf("admin: %w", err)
	}
	// On every POST, not only on the ones that carry a body: the API refuses
	// a POST without it, because a type a browser can send without a
	// preflight is a type a page in the operator's tab could have sent.
	if body != nil || method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.client().Do(req)
	if err != nil {
		return fmt.Errorf("admin: %s: %w", u, err)
	}
	defer resp.Body.Close()
	// Bounded: the answer is a listing of a repo, which is large, but it is
	// still an answer a command prints.
	b, err := io.ReadAll(io.LimitReader(resp.Body, 256<<20))
	if err != nil {
		return fmt.Errorf("admin: %s: %w", u, err)
	}
	if resp.StatusCode != http.StatusOK {
		var doc errorDoc
		if json.Unmarshal(b, &doc) != nil || doc.Error == "" {
			if !isJSON(resp) {
				return foreign(u, resp, b)
			}
			doc.Error = strings.TrimSpace(string(b))
		}
		if doc.Error == "" {
			doc.Error = resp.Status
		}
		return &Error{Status: resp.StatusCode, Message: "admin: " + doc.Error,
			Deleted: doc.Deleted, Bytes: doc.Bytes}
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(b, out); err != nil {
		if !isJSON(resp) {
			return foreign(u, resp, b)
		}
		return fmt.Errorf("admin: %s answered something that is not the expected JSON: %w", u, err)
	}
	return nil
}

func isJSON(resp *http.Response) bool {
	return strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json")
}

// foreign is the error of an answer that is not the admin API's: something
// else listens on the admin address (another service took 127.0.0.1:8081),
// or a proxy answered for it. Its page is cut to its first line, at most
// 200 bytes: a whole HTML page is no message for a terminal. It is not an
// *Error, whose status is the instance's own.
func foreign(u string, resp *http.Response, b []byte) error {
	first, _, _ := strings.Cut(strings.TrimSpace(string(b)), "\n")
	first = strings.TrimSpace(first)
	if len(first) > 200 {
		first = strings.ToValidUTF8(first[:200], "") + "..."
	}
	return fmt.Errorf("admin: %s answered %s (%s), and the admin listener there does not look like KissMirror's: %q",
		u, resp.Status, resp.Header.Get("Content-Type"), first)
}
