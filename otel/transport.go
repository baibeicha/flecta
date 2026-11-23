package otel

import (
	"fmt"
	"net/http"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// WrapRoundTripper оборачивает транспорт HTTP-клиента в client-span'ы.
//
// На каждый запрос создаётся span с именем-методом (так предписывает
// Semantic Conventions для HTTP-клиента) и атрибутами http.method, http.url
// (пароль в URL маскируется) и http.status_code. traceparent/baggage
// инжектируются в исходящие заголовки, поэтому удалённый сервис продолжает
// тот же трейс.
//
// Запрос клонируется перед инжектом: заголовки вызывающего не меняются.
// rt == nil означает http.DefaultTransport; на nil-получателе возвращается
// rt без обёртки.
func (t *Telemetry) WrapRoundTripper(rt http.RoundTripper) http.RoundTripper {
	if t == nil {
		return rt
	}
	if rt == nil {
		rt = http.DefaultTransport
	}
	return &roundTripper{telemetry: t, base: rt}
}

// roundTripper — http.RoundTripper с client-span'ом.
type roundTripper struct {
	telemetry *Telemetry
	base      http.RoundTripper
}

// RoundTrip реализует http.RoundTripper.
func (r *roundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if req == nil {
		return r.base.RoundTrip(req)
	}
	if r.base == nil {
		return nil, fmt.Errorf("otel: nil round tripper")
	}

	ctx := req.Context()
	attrs := make([]attribute.KeyValue, 0, 2)
	attrs = append(attrs, attrHTTPMethod.String(req.Method))
	if req.URL != nil {
		attrs = append(attrs, attrHTTPURL.String(req.URL.Redacted()))
	}

	ctx, span := r.telemetry.Tracer().Start(ctx, req.Method,
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(attrs...),
	)
	defer span.End()

	out := req.Clone(ctx)
	// Clone копирует nil-заголовки как nil — для Inject нужна карта.
	if out.Header == nil {
		out.Header = make(http.Header)
	}
	r.telemetry.textMapPropagator().Inject(ctx, propagation.HeaderCarrier(out.Header))

	resp, err := r.base.RoundTrip(out)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return resp, err
	}
	if resp != nil {
		span.SetAttributes(attrHTTPStatusCode.Int(resp.StatusCode))
		// 4xx — не ошибка трейсинга, 5xx — ошибка.
		if resp.StatusCode >= http.StatusInternalServerError {
			span.SetStatus(codes.Error, fmt.Sprintf("HTTP %d", resp.StatusCode))
		}
	}
	return resp, nil
}
