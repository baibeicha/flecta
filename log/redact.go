package log

import (
	"context"
	"log/slog"
	"regexp"
	"strings"
)

// redactedValue — маркер маскировки секретного значения в логах.
const redactedValue = "[REDACTED]"

// secretKeyMarkers — подстроки имени атрибута, значения которых маскируются
// целиком. Сравнение идёт по нормализованному ключу (нижний регистр, без
// '_', '-' и '.'), поэтому password, db_password, apiKey, X-Api-Key и
// access_token попадают под редакцию.
var secretKeyMarkers = []string{
	"password",
	"passwd",
	"secret",
	"token",
	"apikey",
	"authorization",
	"cookie",
	"dsn",
}

// urlKeyNames — ключи, для которых маскируется только userinfo
// (scheme://user:password@host → scheme://[REDACTED]@host).
var urlKeyNames = []string{"url", "uri", "endpoint"}

// normalizeKey приводит имя атрибута к виду без разделителей.
func normalizeKey(key string) string {
	key = strings.ToLower(strings.TrimSpace(key))
	replacer := strings.NewReplacer("_", "", "-", "", ".", "")
	return replacer.Replace(key)
}

// isSecretKey сообщает, что значение атрибута с таким именем — секрет.
func isSecretKey(key string) bool {
	k := normalizeKey(key)
	if k == "" {
		return false
	}
	for _, marker := range secretKeyMarkers {
		if strings.Contains(k, marker) {
			return true
		}
	}
	return false
}

// isURLKey сообщает, что у атрибута с таким именем маскируется только
// userinfo: сам URL (хост, путь) остаётся полезным для диагностики.
func isURLKey(key string) bool {
	k := normalizeKey(key)
	for _, name := range urlKeyNames {
		if k == name {
			return true
		}
	}
	return false
}

var userinfoPattern = regexp.MustCompile(`(://)[^/@\s]*@`)

// redactUserinfo заменяет userinfo в URL на маркер: postgres://u:p@db/app →
// postgres://[REDACTED]@db/app. Строка без userinfo не меняется.
func redactUserinfo(s string) string {
	if !strings.Contains(s, "://") {
		return s
	}
	return userinfoPattern.ReplaceAllString(s, "${1}"+redactedValue+"@")
}

// redactTextAttr форматирует атрибут для текстового handler с редакцией
// секретных значений по имени ключа.
func redactTextAttr(key string, v slog.Value) string {
	v = v.Resolve()
	if isSecretKey(key) {
		return redactedValue
	}
	if v.Kind() == slog.KindGroup {
		members := v.Group()
		parts := make([]string, 0, len(members))
		for _, member := range members {
			parts = append(parts, member.Key+"="+redactTextAttr(member.Key, member.Value))
		}
		return strings.Join(parts, ",")
	}
	text := formatValue(v)
	if isURLKey(key) {
		return redactUserinfo(text)
	}
	return text
}

// redactAttr маскирует секретный атрибут для JSON- и прочих handler'ов:
// значение заменяется строкой [REDACTED], вложенные группы обрабатываются
// рекурсивно.
func redactAttr(a slog.Attr) slog.Attr {
	value := a.Value.Resolve()
	if isSecretKey(a.Key) {
		return slog.String(a.Key, redactedValue)
	}
	if value.Kind() == slog.KindGroup {
		members := value.Group()
		out := make([]slog.Attr, len(members))
		for i, member := range members {
			out[i] = redactAttr(member)
		}
		return slog.Attr{Key: a.Key, Value: slog.GroupValue(out...)}
	}
	if isURLKey(a.Key) && value.Kind() == slog.KindString {
		if masked := redactUserinfo(value.String()); masked != value.String() {
			return slog.String(a.Key, masked)
		}
	}
	return a
}

// redactHandler оборачивает произвольный slog.Handler и редактирует значения
// секретных атрибутов — используется для JSON-формата.
type redactHandler struct {
	next slog.Handler
}

func (h *redactHandler) Enabled(ctx context.Context, l slog.Level) bool {
	return h.next.Enabled(ctx, l)
}

func (h *redactHandler) Handle(ctx context.Context, r slog.Record) error {
	out := slog.NewRecord(r.Time, r.Level, r.Message, r.PC)
	r.Attrs(func(a slog.Attr) bool {
		out.AddAttrs(redactAttr(a))
		return true
	})
	return h.next.Handle(ctx, out)
}

func (h *redactHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if len(attrs) == 0 {
		return h
	}
	out := make([]slog.Attr, len(attrs))
	for i, a := range attrs {
		out[i] = redactAttr(a)
	}
	return &redactHandler{next: h.next.WithAttrs(out)}
}

func (h *redactHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	return &redactHandler{next: h.next.WithGroup(name)}
}
