package httpc

import (
	"context"
	"errors"
	"net/http"
	"time"
)

// WithHTTPClient sets a private explicit transport policy for this named Client
// copy (obtained from Manager.Client). Call before sharing the Client. Passing
// nil is a no-op. The supplied http.Client is copied, not globally modified;
// the caller owns its RoundTripper and redirect policy. The same client policy
// applies to buffered and streaming requests, including its Timeout.
func (c *Client) WithHTTPClient(client *http.Client) *Client {
	if c == nil || client == nil {
		return c
	}
	cp := *client
	c.http = &cp
	c.streamHTTP = &cp
	return c
}

// StreamResponse executes exactly one prepared HTTP request and synchronously
// hands a live 2xx response to consume. Unlike Do, it never pre-buffers the body,
// makes no Flecta-level retry, and supports POST requests with body and per-request
// headers. Redirect/transport behavior follows the explicit HTTP client policy.
// The response is closed on all paths; consume must not retain it after return.
// Caller is responsible for a deadline, bounded reads, and interpreting the
// streamed protocol. Non-2xx errors expose status/code through the normal
// httpc Error path without reading or retaining a potentially unbounded body.
func (c *Client) StreamResponse(ctx context.Context, req *http.Request, consume func(*http.Response) error) error {
	if c == nil || c.base == nil || c.http == nil {
		return errors.New("httpc: client is not initialized")
	}
	if req == nil || consume == nil {
		return errors.New("httpc: nil stream request or handler")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	call, err := c.prepare(ctx, req)
	if err != nil {
		return err
	}
	hc := c.streamHTTP
	if hc == nil {
		hc = c.http
	}
	start := time.Now()
	resp, err := hc.Do(call)
	elapsed := time.Since(start)
	if elapsed <= 0 {
		elapsed = time.Nanosecond
	}
	if err != nil {
		c.observe(ctx, call, 0, elapsed, err)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		err := newHTTPError(resp, nil, false)
		c.observe(ctx, call, resp.StatusCode, elapsed, err)
		return err
	}
	err = consume(resp)
	c.observe(ctx, call, resp.StatusCode, elapsed, err)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}
