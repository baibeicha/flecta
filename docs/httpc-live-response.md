# Live HTTP responses (POST/SSE and other streaming protocols)

`httpc.Client.Do` intentionally reads and bounds the complete response, and
`StreamSSE` retains its existing GET-specific API. For a live response opened by
POST (such as an OpenAI-style chat completion stream), use `StreamResponse`.

```go
mgr, err := httpc.NewManager(&httpc.Section{Clients: map[string]httpc.ClientConfig{
    "edge": {BaseURL: "http://127.0.0.1:8080", Retries: 0, DisableProxy: true},
}}, nil)
if err != nil { return err }
client, err := mgr.Client("edge")
if err != nil { return err }
client.WithHTTPClient(&http.Client{
    Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true},
    Timeout: 2 * time.Minute,
    CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
})
ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
defer cancel()
req, err := http.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", body)
if err != nil { return err }
return client.StreamResponse(ctx, req, func(resp *http.Response) error {
    // Parse incrementally, with explicit protocol-specific limits.
    return consumeSSE(ctx, resp.Body)
})
```

`WithHTTPClient` applies to the named client copy returned by the manager. It
copies the `http.Client` value, not global state; the supplied round tripper,
redirect policy and deadline apply to subsequent buffered and streaming calls.
Configure before concurrent use; do not mutate a shared transport afterward.

`StreamResponse` runs `prepare` once (base URL, headers, token source and request
ID), then opens a live body. It does not invoke Flecta's retry policy, so a failed
generation is not silently resubmitted by Flecta. Underlying transport/redirect
behavior follows the configured HTTP client. For local private APIs, explicitly
set `Proxy: nil`, disable redirects and keep-alives as above.

The consumer is synchronous and must not retain the body. `StreamResponse`
closes it on return, reports non-2xx as `*httpc.Error` without buffering the body,
passes consumer errors through, and honors context cancellation during HTTP I/O.
Consumer code must honor context and bound its own reads. It is not a general
unbounded buffer. No default behavior of `Do`, GET SSE, retry policy, or all other
clients is changed by this additive API.

Tests: `go test ./httpc` verifies live POST body/headers before EOF, cancellation,
no automatic Flecta retries and explicit no-redirect policy, in addition to the
existing HTTP client regression suite.
