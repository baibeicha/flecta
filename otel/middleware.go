package otel

import (
	"context"
	"fmt"
	"net/http"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/baibeicha/flecta/web"
)

// MiddlewarePriority ставит трейсинг сразу после CORS (10) и до rate limit
// (20): server-span должен видеть и запросы, отклонённые лимитером.
func (t *Telemetry) MiddlewarePriority() int { return 15 }

// Middleware создаёт server-span на каждый HTTP-запрос.
//
// Из входящих заголовков извлекается traceparent (и baggage): span
// продолжает распределённый трейс, а не начинает новый. Атрибуты:
//
//	http.method       — метод запроса;
//	http.route        — шаблон сматченного маршрута из web.RoutePattern(ctx),
//	                    например /users/{id};
//	http.target       — путь с query, если шаблон неизвестен (404/405);
//	http.status_code  — финальный статус ответа.
//
// Имя span'а — "<method> <route>" (как в Semantic Conventions); без route
// остаётся только метод, чтобы имя не размножалось по URL. Статус Error
// ставится для ответов 5xx и паник: паника записывается событием exception
// и пробрасывается дальше (web.Recover снаружи превратит её в 500).
// Ответы 4xx — не ошибка трейсинга.
//
// Для nil-получателя middleware пропускает запросы без изменений.
func (t *Telemetry) Middleware() web.Middleware {
	if t == nil {
		return func(next http.Handler) http.Handler { return next }
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ctx := t.extract(req.Context(), req.Header)
			route := web.RoutePattern(ctx)

			attrs := make([]attribute.KeyValue, 0, 3)
			attrs = append(attrs, attrHTTPMethod.String(req.Method))
			if route != "" {
				attrs = append(attrs, attrHTTPRoute.String(route))
			} else if target := requestTarget(req); target != "" {
				attrs = append(attrs, attrHTTPTarget.String(target))
			}

			ctx, span := t.Tracer().Start(ctx, serverSpanName(req.Method, route),
				trace.WithSpanKind(trace.SpanKindServer),
				trace.WithAttributes(attrs...),
			)

			sw := &statusWriter{ResponseWriter: w}
			defer func() {
				rec := recover()
				status := sw.finalStatus()
				if rec != nil {
					// Заголовок ещё не отправлен — реальный ответ будет 500
					// (его пишет web.Recover снаружи).
					if sw.status == 0 {
						status = http.StatusInternalServerError
					}
				}

				span.SetAttributes(attrHTTPStatusCode.Int(status))
				switch {
				case rec != nil:
					err := fmt.Errorf("web: panic: %v", rec)
					span.RecordError(err)
					span.SetStatus(codes.Error, err.Error())
				case status >= http.StatusInternalServerError:
					span.SetStatus(codes.Error, fmt.Sprintf("HTTP %d", status))
				}
				span.End()

				if rec != nil {
					panic(rec)
				}
			}()

			next.ServeHTTP(sw, req.WithContext(ctx))
		})
	}
}

// serverSpanName именует server-span по Semantic Conventions: "<method>
// <route>", а при неизвестном маршруте — только "<method>".
func serverSpanName(method, route string) string {
	if route == "" {
		return method
	}
	return method + " " + route
}

// requestTarget возвращает путь запроса с query для 404/405, где шаблон
// маршрута неизвестен.
func requestTarget(req *http.Request) string {
	if req == nil || req.URL == nil {
		return ""
	}
	return req.URL.RequestURI()
}

// extract достаёт traceparent и baggage из заголовков запроса.
func (t *Telemetry) extract(ctx context.Context, h http.Header) context.Context {
	if len(h) == 0 {
		return ctx
	}
	return t.textMapPropagator().Extract(ctx, propagation.HeaderCarrier(h))
}

// textMapPropagator — пропагатор модуля. Глобальный не читается, чтобы
// поведение не зависело от порядка инициализации в приложении; свой
// пропагатор можно задать только через New (он же ставится глобальным).
func (t *Telemetry) textMapPropagator() propagation.TextMapPropagator {
	if t == nil || t.propagator == nil {
		return defaultPropagator
	}
	return t.propagator
}

// statusWriter запоминает финальный статус ответа, не меняя поведение
// исходного writer.
type statusWriter struct {
	http.ResponseWriter
	status int
	wrote  bool
}

// WriteHeader запоминает первый финальный (не 1xx) статус.
func (w *statusWriter) WriteHeader(code int) {
	if code >= 100 && code < 200 {
		// 1xx — промежуточный ответ (103 Early Hints), не финальный статус.
		w.ResponseWriter.WriteHeader(code)
		return
	}
	if !w.wrote {
		w.status = code
		w.wrote = true
	}
	w.ResponseWriter.WriteHeader(code)
}

// Write запоминает неявный 200, если заголовок ещё не отправлен.
func (w *statusWriter) Write(p []byte) (int, error) {
	if !w.wrote {
		w.status = http.StatusOK
		w.wrote = true
	}
	return w.ResponseWriter.Write(p)
}

// Flush прокидывает flush в исходный writer (SSE и стриминг).
func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap даёт http.ResponseController доступ к исходному ResponseWriter.
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// finalStatus возвращает статус, который увидит клиент.
func (w *statusWriter) finalStatus() int {
	if w.status == 0 {
		return http.StatusOK
	}
	return w.status
}
