package otel

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	otellog "go.opentelemetry.io/otel/log"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	"go.opentelemetry.io/otel/trace"
)

// loggerName — instrumentation scope логов модуля.
const loggerName = tracerName

// newLogExporter создаёт экспортёр логов. Переменная позволяет тестам
// подменить OTLP/HTTP на in-memory экспортёр, не поднимая коллектор.
var newLogExporter = func(ctx context.Context, opts ...otlploghttp.Option) (sdklog.Exporter, error) {
	return otlploghttp.New(ctx, opts...)
}

// logExporterOptions собирает опции OTLP/HTTP-экспортёра логов.
func logExporterOptions(ep endpointConfig) []otlploghttp.Option {
	opts := make([]otlploghttp.Option, 0, 2)
	if ep.url != "" {
		opts = append(opts, otlploghttp.WithEndpointURL(ep.url))
	} else {
		opts = append(opts, otlploghttp.WithEndpoint(ep.host))
	}
	if ep.insecure {
		opts = append(opts, otlploghttp.WithInsecure())
	}
	return opts
}

// newLoggerProvider собирает LoggerProvider с батчевым процессором и
// resource сервиса.
func newLoggerProvider(section Section, exp sdklog.Exporter) *sdklog.LoggerProvider {
	return sdklog.NewLoggerProvider(
		sdklog.WithProcessor(sdklog.NewBatchProcessor(exp)),
		sdklog.WithResource(newResource(section)),
	)
}

// logsEnabled сообщает, настроен ли экспорт логов.
func (t *Telemetry) logsEnabled() bool {
	return t != nil && t.logger != nil
}

// LogHandler оборачивает next: запись пишется в next (если он не nil) и
// экспортируется через OTel Logs SDK.
//
// Экспорт включается непустым Endpoint и Section.Logs (в конфигурации
// flecta — по умолчанию). Если хотя бы одно условие не выполнено, а также на
// nil-получателе, возвращается handler, который только делегирует next.
// next == nil допустим: handler пишет только в OTel, а когда экспорт
// выключен — отбрасывает записи (Enabled возвращает false).
//
// Поля записи:
//
//	Severity, SeverityText — уровень (DEBUG/INFO/WARN/ERROR);
//	Body                   — сообщение;
//	trace_id, span_id      — span из контекста, если он есть (только
//	                         атрибутами: в otel/log v1.47 у Record нет
//	                         полей trace/span).
//
// Атрибуты: level и message (дубли полей — для коллекторов, читающих только
// атрибуты), trace_id и span_id, плюс все атрибуты slog, включая накопленные
// With. Группы разворачиваются в префикс ключа: WithGroup("http") и
// "method"="GET" дают http.method. Пользовательские атрибуты с именами
// level/message/trace_id/span_id отбрасываются: SDK дедуплицирует ключи, а
// служебные значения добавляются первыми.
//
// Ошибки экспорта не ломают логирование: Logger.Emit не возвращает ошибку, а
// сбой отправки уходит в глобальный error handler OTel. Ошибка next
// возвращается вызывающему как обычно.
func (t *Telemetry) LogHandler(next slog.Handler) slog.Handler {
	return &logHandler{telemetry: t, next: next}
}

// logHandler — slog.Handler, который пишет запись в next и экспортирует её
// через OTel Logs SDK.
type logHandler struct {
	telemetry *Telemetry
	next      slog.Handler

	// group — префикс групп, действующих на момент вызова: пустая строка
	// или последовательность "group." (включая точку в конце).
	group string

	// attrs — атрибуты, накопленные WithAttrs; prefix фиксирует префикс
	// групп на момент вызова, чтобы последующий WithGroup их не менял.
	attrs []recordedAttr
}

// recordedAttr — сохранённый атрибут вместе с префиксом групп.
type recordedAttr struct {
	prefix string
	attr   slog.Attr
}

// Enabled сообщает, будет ли запись обработана: экспортом логов или next.
func (h *logHandler) Enabled(ctx context.Context, level slog.Level) bool {
	if h.telemetry.logsEnabled() {
		return true
	}
	return h.next != nil && h.next.Enabled(ctx, level)
}

// Handle пишет запись в next и экспортирует её. Ошибка next возвращается
// вызывающему; ошибки экспорта наружу не выходят.
func (h *logHandler) Handle(ctx context.Context, r slog.Record) error {
	var err error
	if h.next != nil && h.next.Enabled(ctx, r.Level) {
		err = h.next.Handle(ctx, r)
	}
	h.export(ctx, r)
	return err
}

// WithAttrs добавляет атрибуты к записям и к next.
func (h *logHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if len(attrs) == 0 {
		return h
	}
	clone := &logHandler{
		telemetry: h.telemetry,
		next:      h.next,
		group:     h.group,
		attrs:     make([]recordedAttr, 0, len(h.attrs)+len(attrs)),
	}
	clone.attrs = append(clone.attrs, h.attrs...)
	for _, attr := range attrs {
		clone.attrs = append(clone.attrs, recordedAttr{prefix: h.group, attr: attr})
	}
	if h.next != nil {
		clone.next = h.next.WithAttrs(attrs)
	}
	return clone
}

// WithGroup открывает группу: атрибуты из неё получают префикс "<name>.".
func (h *logHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		// Пустое имя группы slog считает ошибкой: handler возвращает себя.
		return h
	}
	clone := &logHandler{
		telemetry: h.telemetry,
		next:      h.next,
		group:     h.group + name + ".",
		attrs:     h.attrs,
	}
	if h.next != nil {
		clone.next = h.next.WithGroup(name)
	}
	return clone
}

// export отправляет запись в OTel Logs SDK.
func (h *logHandler) export(ctx context.Context, r slog.Record) {
	if !h.telemetry.logsEnabled() {
		return
	}

	var rec otellog.Record
	rec.SetObservedTimestamp(time.Now())
	if !r.Time.IsZero() {
		rec.SetTimestamp(r.Time)
	}
	level := severityFor(r.Level)
	rec.SetSeverity(level)
	rec.SetSeverityText(r.Level.String())
	rec.SetBody(attribute.StringValue(r.Message))

	attrs := make([]attribute.KeyValue, 0, 2+len(h.attrs)+r.NumAttrs()+2)
	attrs = append(attrs,
		attrLogLevel.String(r.Level.String()),
		attrLogMessage.String(r.Message),
	)
	if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
		// В API otel/log v1.47 у Record нет полей trace/span: корреляция
		// передаётся атрибутами trace_id/span_id.
		if sc.TraceID().IsValid() {
			attrs = append(attrs, attrTraceID.String(sc.TraceID().String()))
		}
		if sc.SpanID().IsValid() {
			attrs = append(attrs, attrSpanID.String(sc.SpanID().String()))
		}
	}
	for _, a := range h.attrs {
		attrs = appendSlogAttr(attrs, a.prefix, a.attr)
	}
	r.Attrs(func(attr slog.Attr) bool {
		attrs = appendSlogAttr(attrs, h.group, attr)
		return true
	})
	rec.AddAttributes(attrs...)

	h.telemetry.logger.Emit(ctx, rec)
}

// appendSlogAttr переводит атрибут slog в атрибуты OTel, разворачивая группы
// в префикс ключа. prefix — либо "", либо строка, оканчивающаяся точкой.
func appendSlogAttr(dst []attribute.KeyValue, prefix string, attr slog.Attr) []attribute.KeyValue {
	attr.Value = attr.Value.Resolve()
	if attr.Equal(slog.Attr{}) {
		// Пустой атрибут (например, slog.Any с nil) не экспортируется.
		return dst
	}

	if attr.Value.Kind() == slog.KindGroup {
		group := attr.Value.Group()
		if len(group) == 0 {
			return dst
		}
		next := prefix + attr.Key
		if next != "" {
			next += "."
		}
		for _, ga := range group {
			dst = appendSlogAttr(dst, next, ga)
		}
		return dst
	}

	key := prefix + attr.Key
	if key == "" {
		return dst
	}
	return append(dst, attribute.KeyValue{
		Key:   attribute.Key(key),
		Value: slogValue(attr.Value),
	})
}

// slogValue переводит значение slog в значение атрибута OTel.
//
// uint64 больше MaxInt64 экспортируется строкой; время — RFC 3339Nano,
// длительность — строкой ("1.5s"), потому что у OTel-атрибутов нет единиц
// измерения, а читаемость важнее арифметики.
func slogValue(v slog.Value) attribute.Value {
	switch v.Kind() {
	case slog.KindString:
		return attribute.StringValue(v.String())
	case slog.KindInt64:
		return attribute.Int64Value(v.Int64())
	case slog.KindUint64:
		u := v.Uint64()
		if u > math.MaxInt64 {
			return attribute.StringValue(strconv.FormatUint(u, 10))
		}
		return attribute.Int64Value(int64(u))
	case slog.KindFloat64:
		return attribute.Float64Value(v.Float64())
	case slog.KindBool:
		return attribute.BoolValue(v.Bool())
	case slog.KindTime:
		return attribute.StringValue(v.Time().Format(time.RFC3339Nano))
	case slog.KindDuration:
		return attribute.StringValue(v.Duration().String())
	default:
		return anyValue(v.Any())
	}
}

// anyValue переводит произвольное значение slog в строковый атрибут.
func anyValue(v any) attribute.Value {
	switch a := v.(type) {
	case nil:
		return attribute.StringValue("")
	case error:
		return attribute.StringValue(a.Error())
	case fmt.Stringer:
		return attribute.StringValue(a.String())
	case []byte:
		return attribute.StringValue(string(a))
	default:
		return attribute.StringValue(fmt.Sprint(v))
	}
}

// severityFor переводит уровень slog в OTel severity. Уровни с нестандартным
// смещением попадают в ближайшую полосу: debug/info/warn/error.
func severityFor(level slog.Level) otellog.Severity {
	switch {
	case level < slog.LevelInfo:
		return otellog.SeverityDebug
	case level < slog.LevelWarn:
		return otellog.SeverityInfo
	case level < slog.LevelError:
		return otellog.SeverityWarn
	default:
		return otellog.SeverityError
	}
}
