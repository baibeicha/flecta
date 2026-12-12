package audit

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	jsonv2 "encoding/json/v2"

	"github.com/baibeicha/flecta/broker"
)

// NewSlogSink возвращает Sink, который пишет события в структурный лог.
//
// Сообщение — "audit", поля — event_time, actor, action, resource, result,
// request_id, ip и группа metadata. Уровень зависит от Result: success —
// Info, denied — Warn, error — Error; неизвестное значение пишется как Info.
// nil заменяется на slog.Default().
//
// Slog-приёмник подходит для сервисов с централизованным сбором логов; для
// долговременного хранения аудита используйте NewBrokerSink или собственный
// Sink.
func NewSlogSink(l *slog.Logger) Sink {
	if l == nil {
		l = slog.Default()
	}
	return &slogSink{log: l}
}

type slogSink struct {
	log *slog.Logger
}

// Write реализует Sink.
func (s *slogSink) Write(ctx context.Context, ev Event) error {
	if ctx == nil {
		ctx = context.Background()
	}

	attrs := make([]any, 0, 24)
	attrs = append(attrs, "event_time", ev.Time.UTC().Format(time.RFC3339))
	if ev.Actor != "" {
		attrs = append(attrs, "actor", ev.Actor)
	}
	if ev.TenantID != "" {
		attrs = append(attrs, "tenant_id", ev.TenantID)
	}
	attrs = append(attrs,
		"action", ev.Action,
		"resource", ev.Resource,
		"result", ev.Result,
	)
	if ev.PolicyHash != "" {
		attrs = append(attrs, "policy_hash", ev.PolicyHash)
	}
	if ev.RuleID != "" {
		attrs = append(attrs, "rule_id", ev.RuleID)
	}
	if ev.Verdict != "" {
		attrs = append(attrs, "verdict", ev.Verdict)
	}
	if ev.RequestID != "" {
		attrs = append(attrs, "request_id", ev.RequestID)
	}
	if ev.IP != "" {
		attrs = append(attrs, "ip", ev.IP)
	}
	if len(ev.Metadata) > 0 {
		keys := make([]string, 0, len(ev.Metadata))
		for k := range ev.Metadata {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		group := make([]any, 0, len(keys)*2)
		for _, k := range keys {
			group = append(group, k, ev.Metadata[k])
		}
		attrs = append(attrs, slog.Group("metadata", group...))
	}

	switch ev.Result {
	case ResultDenied:
		s.log.WarnContext(ctx, "audit", attrs...)
	case ResultError:
		s.log.ErrorContext(ctx, "audit", attrs...)
	default:
		s.log.InfoContext(ctx, "audit", attrs...)
	}
	return nil
}

// NewBrokerSink возвращает Sink, который публикует события в брокер.
//
// Событие сериализуется в JSON и уходит как broker.Message с темой topic
// (пустая заменяется на DefaultTopic), ключом RequestID и заголовком
// content-type: application/json. Ключ по RequestID сохраняет порядок событий
// одного запроса в партиционированных брокерах.
//
// nil publisher не паникует: Write возвращает ошибку, которую Logger отдаст
// вызывающему (а middleware залогирует).
func NewBrokerSink(pub broker.Publisher, topic string) Sink {
	if topic = strings.TrimSpace(topic); topic == "" {
		topic = DefaultTopic
	}
	return &brokerSink{pub: pub, topic: topic}
}

type brokerSink struct {
	pub   broker.Publisher
	topic string
}

// Write реализует Sink.
func (s *brokerSink) Write(ctx context.Context, ev Event) error {
	if s == nil || s.pub == nil {
		return errors.New("audit: broker publisher is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	body, err := jsonv2.Marshal(ev)
	if err != nil {
		return fmt.Errorf("audit: marshal event: %w", err)
	}
	msg := broker.Message{
		Topic:     s.topic,
		Key:       ev.RequestID,
		Headers:   map[string]string{"content-type": "application/json"},
		Body:      body,
		Timestamp: ev.Time,
	}
	if err := s.pub.Publish(ctx, msg); err != nil {
		return fmt.Errorf("audit: publish event: %w", err)
	}
	return nil
}

// joinSinks объединяет приёмники: nil для пустого списка, сам Sink для
// одного элемента и fan-out для нескольких. Ошибки всех приёмников
// объединяются, чтобы один сбой не скрывал остальные.
func joinSinks(sinks []Sink) Sink {
	switch len(sinks) {
	case 0:
		return nil
	case 1:
		return sinks[0]
	}
	return multiSink(sinks)
}

// multiSink — Sink, пишущий во все вложенные приёмники.
type multiSink []Sink

// Write реализует Sink.
func (m multiSink) Write(ctx context.Context, ev Event) error {
	if ctx == nil {
		ctx = context.Background()
	}
	var errs []error
	for _, sink := range m {
		if sink == nil {
			continue
		}
		if err := sink.Write(ctx, ev); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

var (
	_ Sink = (*slogSink)(nil)
	_ Sink = (*brokerSink)(nil)
	_ Sink = SinkFunc(nil)
	_ Sink = multiSink(nil)
)
