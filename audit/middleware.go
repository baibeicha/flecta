package audit

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/baibeicha/flecta/web"
)

// middlewareOptions — параметры Middleware.
type middlewareOptions struct {
	actions []string
	skip    map[string]struct{}
}

// MiddlewareOption настраивает middleware аудита.
type MiddlewareOption func(*middlewareOptions)

// WithSkipPaths исключает пути из аудита: health- и metrics-эндпоинты шумят,
// а их статусы не несут информации о действиях пользователя.
//
// Сравнение точное, по r.URL.Path (без query). Пустые строки игнорируются.
// Несколько вызовов WithSkipPaths дополняют список.
func WithSkipPaths(paths ...string) MiddlewareOption {
	return func(o *middlewareOptions) {
		if o.skip == nil {
			o.skip = make(map[string]struct{}, len(paths))
		}
		for _, p := range paths {
			if p = strings.TrimSpace(p); p != "" {
				o.skip[p] = struct{}{}
			}
		}
	}
}

// WithAuditActions задаёт Action события middleware; по умолчанию —
// DefaultAction ("http.request").
//
// Если передано несколько значений, на запрос пишется по событию на каждое
// действие (например, общая метка "http.request" и прикладная "admin.read").
// Пустые значения игнорируются; если после очистки список пуст, остаётся
// DefaultAction — middleware никогда не выключается молча.
func WithAuditActions(actions ...string) MiddlewareOption {
	return func(o *middlewareOptions) {
		cleaned := make([]string, 0, len(actions))
		for _, a := range actions {
			if a = strings.TrimSpace(a); a != "" {
				cleaned = append(cleaned, a)
			}
		}
		if len(cleaned) == 0 {
			cleaned = []string{DefaultAction}
		}
		o.actions = cleaned
	}
}

// Middleware логирует каждый HTTP-запрос после ответа.
//
// Событие содержит Action (по умолчанию "http.request"), Resource — путь
// запроса, Result по статусу ответа и Metadata с method/status. Actor,
// RequestID и IP дополняет Logger.Log (WithActor, web.RequestIDFrom,
// web.ClientIP).
//
// Соответствие статуса и Result:
//
//	2xx/3xx          — success;
//	401, 403         — denied;
//	остальные 4xx/5xx — error.
//
// Паника хендлера логируется как error (status 500, если ответ ещё не начат)
// и пробрасывается дальше: аудит не подменяет обработку ошибок.
//
// Тело, заголовки, query и cookie не читаются и не пишутся — в журнал не
// попадают пароли и токены. Ошибка Sink логируется через slog.Default() и не
// меняет ответ клиенту. Для nil-получателя middleware пропускает запросы.
func (l *Logger) Middleware(opts ...MiddlewareOption) web.Middleware {
	if l == nil {
		return func(next http.Handler) http.Handler { return next }
	}

	cfg := middlewareOptions{actions: []string{DefaultAction}}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	if len(cfg.actions) == 0 {
		cfg.actions = []string{DefaultAction}
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			path := ""
			if r.URL != nil {
				path = r.URL.Path
			}
			if _, ok := cfg.skip[path]; ok {
				next.ServeHTTP(w, r)
				return
			}

			sw := &statusWriter{ResponseWriter: w}
			defer func() {
				rec := recover()
				status := sw.finalStatus()
				result := resultFor(status)
				if rec != nil {
					// Ответ не начат — снаружи web.Recover напишет 500.
					if sw.status == 0 {
						status = http.StatusInternalServerError
					}
					result = ResultError
				}
				l.record(r, path, status, result, cfg.actions)
				if rec != nil {
					panic(rec)
				}
			}()
			next.ServeHTTP(sw, r)
		})
	}
}

// record пишет по событию на каждое действие.
func (l *Logger) record(r *http.Request, path string, status int, result string, actions []string) {
	ctx := r.Context()
	// ClientIP и RequestID живут в контексте; если middleware стоит до
	// диспетчера web (или без него), запрос кладём сами.
	if web.Request(ctx) == nil {
		ctx = web.WithRequest(ctx, r)
	}
	// Ответ уже записан: отмена запроса клиентом не должна терять аудит.
	ctx = context.WithoutCancel(ctx)

	for _, action := range actions {
		ev := Event{
			Action:   action,
			Resource: path,
			Result:   result,
			Metadata: map[string]string{
				"method": r.Method,
				"status": strconv.Itoa(status),
			},
		}
		if err := l.Log(ctx, ev); err != nil {
			slog.Default().ErrorContext(ctx, "audit: event was not written",
				"err", err, "action", action, "resource", path)
		}
	}
}

// resultFor переводит HTTP-статус в Result события.
func resultFor(status int) string {
	switch {
	case status == http.StatusUnauthorized, status == http.StatusForbidden:
		return ResultDenied
	case status >= http.StatusBadRequest:
		return ResultError
	default:
		return ResultSuccess
	}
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
	if !w.wrote {
		w.status = http.StatusOK
		w.wrote = true
	}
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
