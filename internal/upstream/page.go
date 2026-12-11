package upstream

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

// MaxPage is the largest page body that is read into memory (spec §6.6).
const MaxPage = 64 << 20

// ErrPageTooLarge is returned for a page body over MaxPage.
var ErrPageTooLarge = errors.New("upstream: the page is larger than 64 MiB")

// maxPage is MaxPage; tests lower it.
var maxPage = MaxPage

// DrainLimit is how much of a body that the caller does not read is read
// anyway before it is closed, so that the connection is reused instead of
// being dropped: the error pages of a repository manager are a few KiB.
const DrainLimit = 64 << 10

// Drain reads and discards up to DrainLimit bytes of a body the caller is
// done with. The caller still closes the body.
func Drain(body io.Reader) { _, _ = io.CopyN(io.Discard, body, DrainLimit) }

// retryDelays are the waits before the second and third attempts of a page
// request (spec §7.1).
var retryDelays = []time.Duration{200 * time.Millisecond, time.Second}

// PageResponse is the answer to a page request. Body is set for a 200 only.
type PageResponse struct {
	Status int
	Header http.Header
	Body   []byte
}

// Page sends a GET for a small document and reads its body. It is retried
// twice on transport errors and on 502, 503 and 504. The body can come
// compressed on the wire; it is returned decoded. An HTTP answer, whatever
// its status, is not an error; a transport failure or an open breaker is.
func (c *Client) Page(ctx context.Context, rawurl string, header http.Header) (*PageResponse, error) {
	var lastErr error
	for attempt := 0; ; attempt++ {
		page, retry, err := c.pageOnce(ctx, rawurl, header)
		if !retry {
			return page, err
		}
		lastErr = err
		if attempt == len(retryDelays) || ctx.Err() != nil {
			break
		}
		if err := c.sleep(ctx, retryDelays[attempt]); err != nil {
			break
		}
	}
	if page, ok := lastErr.(*statusError); ok {
		return page.page, nil
	}
	return nil, lastErr
}

// statusError carries a 502, 503 or 504 through the retry loop.
type statusError struct{ page *PageResponse }

func (e *statusError) Error() string { return fmt.Sprintf("status %d", e.page.Status) }

func (c *Client) pageOnce(ctx context.Context, rawurl string, header http.Header) (page *PageResponse, retry bool, err error) {
	resp, err := c.do(ctx, http.MethodGet, rawurl, header, false, nil)
	if err != nil {
		// An open breaker and a caller who gave up are final.
		return nil, !errors.Is(err, ErrBreakerOpen) && ctx.Err() == nil, err
	}
	defer func() {
		// What is left of a body that is not read to the end keeps the
		// connection from being reused: a bounded drain gets it back.
		Drain(resp.Body)
		resp.Body.Close()
	}()
	page = &PageResponse{Status: resp.StatusCode, Header: resp.Header}
	switch resp.StatusCode {
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return nil, true, &statusError{page}
	case http.StatusOK:
		body, err := io.ReadAll(io.LimitReader(resp.Body, int64(maxPage)+1))
		if err != nil {
			return nil, ctx.Err() == nil, fmt.Errorf("upstream %s/%s: %w", c.Repo, c.Upstream.Name, err)
		}
		if len(body) > maxPage {
			return nil, false, ErrPageTooLarge
		}
		page.Body = body
	}
	return page, false, nil
}
