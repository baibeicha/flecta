package otel

import (
	"context"
	"strings"
	"time"
	"unicode/utf8"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/baibeicha/flecta/cache"
	"github.com/baibeicha/flecta/db"
)

// maxStatementLen — предел длины db.statement в байтах.
const maxStatementLen = 256

// dbObserver адаптирует *Telemetry к db.Observer.
type dbObserver struct{ telemetry *Telemetry }

// DBObserver возвращает наблюдателя DB-операций: на каждое событие
// создаётся client-span "db.query" с атрибутами
//
//	db.name       — соединение/база из db.Event.DB;
//	db.operation  — операция (query/exec);
//	db.statement  — нормализованный запрос (только если не похож на секрет,
//	                не длиннее 256 байт).
//
// Начало span'а сдвинуто на измеренную db.Event.Duration назад, поэтому в
// бэкенде видна реальная латентность запроса. Ошибка пишется событием
// exception, статус span'а становится Error.
func (t *Telemetry) DBObserver() db.Observer { return dbObserver{telemetry: t} }

// Observe реализует db.Observer.
func (o dbObserver) Observe(ctx context.Context, ev db.Event) {
	if o.telemetry == nil {
		return
	}
	attrs := make([]attribute.KeyValue, 0, 3)
	if ev.DB != "" {
		attrs = append(attrs, attrDBName.String(ev.DB))
	}
	if ev.Op != "" {
		attrs = append(attrs, attrDBOperation.String(ev.Op))
	}
	if stmt, ok := sqlStatement(ev.Query); ok {
		attrs = append(attrs, attrDBStatement.String(stmt))
	}

	_, span := o.telemetry.Tracer().Start(ctx, spanDBQuery,
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithTimestamp(spanStart(ev.Duration)),
		trace.WithAttributes(attrs...),
	)
	if ev.Err != nil {
		span.RecordError(ev.Err)
		span.SetStatus(codes.Error, ev.Err.Error())
	}
	span.End()
}

// cacheObserver адаптирует *Telemetry к cache.Observer.
type cacheObserver struct{ telemetry *Telemetry }

// CacheObserver возвращает наблюдателя кэша: на каждую операцию создаётся
// client-span "cache.<op>" с атрибутами
//
//	cache.key        — ключ (если задан);
//	cache.namespace  — namespace (если задан);
//	cache.result     — hit/miss/ok/error; ошибка всегда даёт "error".
//
// Начало span'а сдвинуто на измеренную cache.Event.Duration назад, ошибка
// пишется событием exception и статусом Error.
func (t *Telemetry) CacheObserver() cache.Observer { return cacheObserver{telemetry: t} }

// Observe реализует cache.Observer.
func (o cacheObserver) Observe(ctx context.Context, ev cache.Event) {
	if o.telemetry == nil {
		return
	}

	name := spanCache
	if ev.Op != "" {
		name = cacheOpPrefix + ev.Op
	}

	attrs := make([]attribute.KeyValue, 0, 3)
	if ev.Key != "" {
		attrs = append(attrs, attrCacheKey.String(ev.Key))
	}
	if ev.Namespace != "" {
		attrs = append(attrs, attrCacheNamespace.String(ev.Namespace))
	}
	attrs = append(attrs, attrCacheResult.String(cacheResult(ev)))

	_, span := o.telemetry.Tracer().Start(ctx, name,
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithTimestamp(spanStart(ev.Duration)),
		trace.WithAttributes(attrs...),
	)
	if ev.Err != nil {
		span.RecordError(ev.Err)
		span.SetStatus(codes.Error, ev.Err.Error())
	}
	span.End()
}

// spanStart сдвигает начало span'а назад на измеренную наблюдателем
// длительность: экспортёр увидит реальную латентность операции.
func spanStart(d time.Duration) time.Time {
	now := time.Now()
	if d <= 0 {
		return now
	}
	return now.Add(-d)
}

// cacheResult нормализует результат операции кэша для атрибута.
func cacheResult(ev cache.Event) string {
	switch {
	case ev.Err != nil:
		return "error"
	case ev.Result == "":
		return "ok"
	}
	return ev.Result
}

// secretMarkers — эвристика, а не разбор SQL. db.statement — диагностика,
// которая уходит во внешний коллектор, поэтому при малейшем подозрении на
// секрет атрибут опускается целиком.
var secretMarkers = []string{
	"password", "passwd", "secret", "token", "api_key", "apikey",
	"private_key", "credential", "authorization", "credit_card",
}

// sqlStatement нормализует запрос и решает, можно ли писать его в span:
//
//   - пустой запрос не пишется;
//   - запрос с признаком секрета не пишется вовсе;
//   - остальное обрезается до maxStatementLen байт по границе UTF-8
//     и помечается многоточием.
func sqlStatement(query string) (string, bool) {
	stmt := strings.Join(strings.Fields(query), " ")
	if stmt == "" {
		return "", false
	}
	if containsSecret(stmt) {
		return "", false
	}
	return truncateBytes(stmt, maxStatementLen), true
}

// containsSecret ищет маркеры секретов без учёта регистра.
func containsSecret(s string) bool {
	lower := strings.ToLower(s)
	for _, marker := range secretMarkers {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// truncateBytes обрезает строку до limit байт, не разрезая UTF-8-последовательность,
// и добавляет многоточие. Возвращает не больше limit байт.
func truncateBytes(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	if limit < len("...")+1 {
		return ""
	}
	cut := limit - len("...")
	// Отступаем к началу руны: s[cut] может быть её продолжением.
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "..."
}
