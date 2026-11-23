// Package broker — универсальный интерфейс сообщений для flecta.
//
// Семантика намеренно минимальна: publish/subscribe, ключ, headers, группы
// потребителей и политика повторов/DLQ. Специфика (партиции, exchanges,
// JetStream-консьюмеры) остаётся в опциях драйверов.
package broker

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	jsonv2 "encoding/json/v2"
)

// Стандартные заголовки.
const (
	HeaderAttempt = "flecta-attempt"
	// HeaderError — короткий тип ошибки (например, "*errors.errorString"), а
	// не её текст: тексты ошибок попадают в DLQ, которую читают операторы и
	// соседние сервисы, и могут содержать SQL, пути и персональные данные.
	// Полный текст ошибки драйверы пишут в лог при переводе в DLQ.
	HeaderError = "flecta-error"
	// HeaderErrorCode — машинный код ошибки: стабильная строка для метрик,
	// маршрутизации и разбора DLQ. Если ошибка реализует
	// interface{ ErrorCode() string }, берётся её код; иначе — класс ошибки
	// ("canceled", "timeout", "closed") или "error".
	HeaderErrorCode = "flecta-error-code"
	HeaderTopic     = "flecta-original-topic"
	HeaderKey       = "flecta-key"
	HeaderCreated   = "flecta-created-at"
	HeaderTraceID   = "traceparent"
)

// Пределы длины служебных значений: DLQ-заголовки видит оператор, а не
// debug-лог, поэтому они не должны разрастаться.
const (
	maxErrorCodeLen = 64
	maxErrorTypeLen = 128
)

// Message — сообщение брокера.
type Message struct {
	Topic     string
	Key       string
	Headers   map[string]string
	Body      []byte
	Attempt   int
	Timestamp time.Time
}

// Clone возвращает копию сообщения с копией headers.
func (m Message) Clone() Message {
	out := m
	if m.Headers != nil {
		out.Headers = make(map[string]string, len(m.Headers))
		for k, v := range m.Headers {
			out.Headers[k] = v
		}
	}
	return out
}

// WithHeader добавляет заголовок (возвращает копию).
func (m Message) WithHeader(key, value string) Message {
	out := m.Clone()
	if out.Headers == nil {
		out.Headers = make(map[string]string, 4)
	}
	out.Headers[key] = value
	return out
}

// RetryMessage готовит сообщение к повторной попытке.
func RetryMessage(m Message) Message {
	out := m.WithHeader(HeaderAttempt, itoa(m.Attempt+1))
	out.Attempt++
	return out
}

// DLQMessage готовит сообщение для dead-letter топика.
//
// В заголовки попадают только безопасные для разбора метаданные ошибки:
// flecta-error-code (машинный код, см. ErrorCode) и flecta-error (короткий тип
// ошибки, см. ErrorType). Текст ошибки намеренно не копируется: cause.Error()
// может содержать SQL, пути и персональные данные, а DLQ читают не только
// владельцы сервиса. Полный текст пишут в лог драйверы (у них есть топик и
// идентификатор сообщения для корреляции).
func DLQMessage(m Message, cause error) Message {
	out := m.WithHeader(HeaderTopic, m.Topic)
	if cause != nil {
		out = out.WithHeader(HeaderErrorCode, ErrorCode(cause))
		if typ := ErrorType(cause); typ != "" {
			out = out.WithHeader(HeaderError, typ)
		}
	}
	out.Topic = ""
	return out
}

// ErrorCode возвращает машинный код ошибки для заголовка flecta-error-code.
//
// Приоритет: код, который даёт сама ошибка (interface{ ErrorCode() string },
// в том числе у обёрнутой через errors.Join/errors.As), затем известные
// классы контекста и закрытого брокера, затем "error". Код приводится к
// безопасному виду: только печатаемые символы, без переводов строк, не длиннее
// maxErrorCodeLen байт. Пустая ошибка даёт пустую строку.
func ErrorCode(err error) string {
	if err == nil {
		return ""
	}
	var coder interface{ ErrorCode() string }
	if errors.As(err, &coder) {
		if code := sanitizeToken(coder.ErrorCode(), maxErrorCodeLen); code != "" {
			return code
		}
	}
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, ErrClosed):
		return "closed"
	}
	return "error"
}

// ErrorType возвращает короткое имя типа ошибки для заголовка flecta-error:
// "*errors.errorString", "*fmt.wrapError", "*pq.Error" и т.п. Значение
// санитизируется (без переводов строк) и усекается до maxErrorTypeLen.
func ErrorType(err error) string {
	if err == nil {
		return ""
	}
	return sanitizeToken(fmt.Sprintf("%T", err), maxErrorTypeLen)
}

// sanitizeToken оставляет только печатаемые символы, заменяет переводы
// строк/табуляцию пробелами и усекает значение до maxLen байт (по рунам,
// чтобы не разорвать UTF-8).
func sanitizeToken(s string, maxLen int) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			b.WriteByte(' ')
		case unicode.IsPrint(r):
			b.WriteRune(r)
		}
	}
	out := strings.TrimSpace(b.String())
	if maxLen <= 0 || len(out) <= maxLen {
		return out
	}
	runes := []rune(out)
	for len(string(runes)) > maxLen {
		runes = runes[:len(runes)-1]
	}
	return string(runes)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

// Handler обрабатывает сообщение: nil — успех (ack), ошибка — retry/DLQ
// согласно SubOptions.
type Handler func(ctx context.Context, m Message) error

// Subscription — активная подписка.
type Subscription interface {
	Close() error
}

// Publisher — минимальный интерфейс для outbox и хелперов.
type Publisher interface {
	Publish(ctx context.Context, msgs ...Message) error
}

// Broker — брокер сообщений.
type Broker interface {
	Publisher
	Subscribe(ctx context.Context, topic, group string, h Handler, opts ...SubOption) (Subscription, error)
	Close(ctx context.Context) error
}

// SubOptions — политика обработки подписки.
type SubOptions struct {
	Workers    int
	MaxRetries int
	RetryDelay time.Duration
	DLQTopic   string
	Buffer     int
}

// SubOption настраивает подписку.
type SubOption func(*SubOptions)

// Workers — число параллельных обработчиков.
func Workers(n int) SubOption {
	return func(o *SubOptions) {
		if n > 0 {
			o.Workers = n
		}
	}
}

// MaxRetries — сколько повторов до DLQ.
func MaxRetries(n int) SubOption {
	return func(o *SubOptions) {
		if n >= 0 {
			o.MaxRetries = n
		}
	}
}

// RetryDelay — пауза перед повтором.
func RetryDelay(d time.Duration) SubOption {
	return func(o *SubOptions) {
		if d > 0 {
			o.RetryDelay = d
		}
	}
}

// WithDLQ включает dead-letter топик.
func WithDLQ(topic string) SubOption {
	return func(o *SubOptions) { o.DLQTopic = topic }
}

// Buffer — размер буфера подписки.
func Buffer(n int) SubOption {
	return func(o *SubOptions) {
		if n > 0 {
			o.Buffer = n
		}
	}
}

// NormalizeSubOptions применяет значения по умолчанию.
func NormalizeSubOptions(opts []SubOption) SubOptions {
	o := SubOptions{Workers: 1, MaxRetries: 3, RetryDelay: time.Second, Buffer: 64}
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	return o
}

// ErrClosed — брокер закрыт.
var ErrClosed = errors.New("broker: closed")

// PublishJSON публикует значение как JSON.
func PublishJSON[T any](ctx context.Context, b Publisher, topic, key string, v T) error {
	body, err := jsonv2.Marshal(v)
	if err != nil {
		return err
	}
	return b.Publish(ctx, Message{
		Topic:     topic,
		Key:       key,
		Body:      body,
		Timestamp: time.Now(),
		Headers:   map[string]string{"content-type": "application/json"},
	})
}

// SubscribeJSON подписывается и декодирует JSON в T.
func SubscribeJSON[T any](ctx context.Context, b Broker, topic, group string, h func(context.Context, T) error, opts ...SubOption) (Subscription, error) {
	if h == nil {
		return nil, errors.New("broker: nil json handler")
	}
	return b.Subscribe(ctx, topic, group, func(ctx context.Context, m Message) error {
		var v T
		if err := jsonv2.Unmarshal(m.Body, &v); err != nil {
			return err
		}
		return h(ctx, v)
	}, opts...)
}
