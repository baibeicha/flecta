package audit

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/baibeicha/flecta/web"
)

// errNoSink — у Logger нет приёмника: событие сохранить некуда.
var errNoSink = errors.New("audit: sink is not configured")

// Option настраивает Logger.
type Option func(*Logger)

// WithActor задаёт источник актора события.
//
// fn вызывается только для событий с пустым Actor и получает контекст
// запроса, поэтому может прочитать principal (web.PrincipalFrom), subject
// JWT или значение из собственного контекста. По умолчанию актор пуст:
// пакет не угадывает личность и не импортирует auth.
func WithActor(fn func(ctx context.Context) string) Option {
	return func(l *Logger) { l.actor = fn }
}

// WithClock подменяет часы Logger (тесты, детерминированные события).
// nil возвращает time.Now.
func WithClock(now func() time.Time) Option {
	return func(l *Logger) {
		if now == nil {
			now = time.Now
		}
		l.now = now
	}
}

// Logger дополняет события контекстом и передаёт их в Sink.
//
// Logger потокобезопасен, если потокобезопасен Sink: поля задаются только в
// New и дальше не меняются. nil *Logger — допустимое значение: Log и
// Middleware для него ничего не делают, поэтому необязательную зависимость
// можно не проверять на nil.
type Logger struct {
	sink  Sink
	actor func(context.Context) string
	now   func() time.Time
}

// New создаёт Logger поверх sink.
//
// sink может быть nil — тогда Log возвращает errNoSink, но не паникует:
// отсутствие приёмника нужно замечать, а не терять события молча.
// Необязательные опции: WithActor, WithClock.
func New(sink Sink, opts ...Option) *Logger {
	l := &Logger{sink: sink, now: time.Now}
	for _, opt := range opts {
		if opt != nil {
			opt(l)
		}
	}
	if l.now == nil {
		l.now = time.Now
	}
	return l
}

// Log дополняет событие контекстом и передаёт его в Sink.
//
// Заполняются только пустые поля: Time (часы Logger), Actor (WithActor),
// RequestID (web.RequestIDFrom) и IP (web.ClientIP, то есть с учётом
// доверенных прокси сервера). Metadata не изменяется, поэтому вызывающий код
// может переиспользовать свою карту.
//
// Возвращается ошибка приёмника (обёрнутая в "audit: ...") или errNoSink,
// если Logger создан без Sink. nil-получатель — no-op: это удобно для
// необязательного аудита.
func (l *Logger) Log(ctx context.Context, ev Event) error {
	if l == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if ev.Time.IsZero() {
		ev.Time = l.clock()
	}
	if ev.Actor == "" && l.actor != nil {
		ev.Actor = strings.TrimSpace(l.actor(ctx))
	}
	if ev.RequestID == "" {
		ev.RequestID = web.RequestIDFrom(ctx)
	}
	if ev.IP == "" {
		ev.IP = web.ClientIP(ctx)
	}
	ev.Metadata = redactMetadata(ev.Metadata)
	if l.sink == nil {
		return errNoSink
	}
	if err := l.sink.Write(ctx, ev); err != nil {
		return fmt.Errorf("audit: write event: %w", err)
	}
	return nil
}

// clock возвращает текущее время по часам Logger.
func (l *Logger) clock() time.Time {
	if l != nil && l.now != nil {
		return l.now()
	}
	return time.Now()
}

// redactMetadata маскирует значения по чувствительным ключам. Возвращается
// копия: исходная карта вызывающего кода не мутируется.
func redactMetadata(in map[string]string) map[string]string {
	if len(in) == 0 {
		return in
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "password", "passwd", "secret", "token", "access_token", "refresh_token",
			"authorization", "cookie", "api_key", "apikey", "dsn", "private_key":
			out[k] = "***redacted***"
		default:
			out[k] = v
		}
	}
	return out
}
