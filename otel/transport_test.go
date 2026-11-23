package otel

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// roundTripperFunc — адаптер функции к http.RoundTripper.
type roundTripperFunc func(*http.Request) (*http.Response, error)

// RoundTrip реализует http.RoundTripper.
func (f roundTripperFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestRoundTripperClientSpan(t *testing.T) {
	tel, exp := newTestTelemetry(t)

	var gotHeader http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHeader = r.Header.Clone()
		w.WriteHeader(http.StatusAccepted)
	}))
	t.Cleanup(srv.Close)

	client := &http.Client{Transport: tel.WrapRoundTripper(srv.Client().Transport)}
	resp, err := client.Get(srv.URL + "/orders/42?full=1")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("status = %d, want 202", resp.StatusCode)
	}

	// traceparent инжектируется пропагатором, поэтому удалённый сервис
	// продолжит тот же трейс.
	rawTraceparent := gotHeader.Get("traceparent")
	if rawTraceparent == "" {
		t.Fatalf("traceparent not injected: %v", gotHeader)
	}
	remote := trace.SpanContextFromContext(defaultPropagator.Extract(
		context.Background(), propagation.HeaderCarrier(gotHeader),
	))
	if !remote.IsValid() {
		t.Fatalf("invalid traceparent %q", rawTraceparent)
	}

	spans := getSpans(exp)
	if len(spans) != 1 {
		t.Fatalf("exported %d spans, want 1", len(spans))
	}
	sp := spans[0]
	if sp.Name() != http.MethodGet {
		t.Fatalf("span name = %q, want %q", sp.Name(), http.MethodGet)
	}
	if sp.SpanKind() != trace.SpanKindClient {
		t.Fatalf("span kind = %v, want client", sp.SpanKind())
	}
	requireStringAttr(t, sp, attrHTTPMethod, http.MethodGet)
	requireStringAttr(t, sp, attrHTTPURL, srv.URL+"/orders/42?full=1")
	requireIntAttr(t, sp, attrHTTPStatusCode, http.StatusAccepted)
	if remote.TraceID() != sp.SpanContext().TraceID() {
		t.Fatalf("injected trace id = %s, span trace id = %s", remote.TraceID(), sp.SpanContext().TraceID())
	}
	if sp.Status().Code != codes.Unset {
		t.Fatalf("status = %v, want unset", sp.Status().Code)
	}
}

func TestRoundTripperDoesNotMutateRequest(t *testing.T) {
	tel, _ := newTestTelemetry(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	req, err := http.NewRequest(http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("X-Custom", "1")
	rt := tel.WrapRoundTripper(srv.Client().Transport)

	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatalf("round trip: %v", err)
	}
	_ = resp.Body.Close()

	if got := req.Header.Get("traceparent"); got != "" {
		t.Fatalf("caller request was mutated: traceparent=%q", got)
	}
	if got := req.Header.Get("X-Custom"); got != "1" {
		t.Fatalf("caller request headers changed: %v", req.Header)
	}
}

func TestRoundTripperServerError(t *testing.T) {
	tel, exp := newTestTelemetry(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	t.Cleanup(srv.Close)

	client := &http.Client{Transport: tel.WrapRoundTripper(srv.Client().Transport)}
	resp, err := client.Get(srv.URL + "/down")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	_ = resp.Body.Close()

	sp := getSpans(exp)[0]
	requireIntAttr(t, sp, attrHTTPStatusCode, http.StatusBadGateway)
	if sp.Status().Code != codes.Error {
		t.Fatalf("status = %v, want error (5xx)", sp.Status().Code)
	}
}

func TestRoundTripperTransportError(t *testing.T) {
	tel, exp := newTestTelemetry(t)
	base := roundTripperFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("dial failed")
	})
	client := &http.Client{Transport: tel.WrapRoundTripper(base)}

	if _, err := client.Get("http://example.invalid/ping"); err == nil {
		t.Fatal("want transport error")
	}

	spans := getSpans(exp)
	if len(spans) != 1 {
		t.Fatalf("exported %d spans, want 1", len(spans))
	}
	if spans[0].Status().Code != codes.Error {
		t.Fatalf("status = %v, want error", spans[0].Status().Code)
	}
	if msg := exceptionMessage(spans[0]); msg != "dial failed" {
		t.Fatalf("exception.message = %q", msg)
	}
}

func TestWrapRoundTripperNil(t *testing.T) {
	tel, _ := newTestTelemetry(t)
	rt := tel.WrapRoundTripper(nil)
	if rt == nil {
		t.Fatal("nil transport must fall back to http.DefaultTransport")
	}
	if _, ok := rt.(*roundTripper); !ok {
		t.Fatalf("want *roundTripper, got %T", rt)
	}

	var nilTelemetry *Telemetry
	base := roundTripperFunc(func(*http.Request) (*http.Response, error) { return nil, nil })
	if got := nilTelemetry.WrapRoundTripper(base); got == nil {
		t.Fatal("nil telemetry must return the transport unchanged")
	} else if _, ok := got.(roundTripperFunc); !ok {
		t.Fatalf("nil telemetry must not wrap: %T", got)
	}
}
