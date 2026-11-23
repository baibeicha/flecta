package nats

import (
	"log/slog"
	"strconv"

	"github.com/baibeicha/flecta/broker"
	"github.com/nats-io/nats.go/jetstream"
)

// messageFrom переводит сообщение JetStream в broker.Message.
//
// Тело копируется: буфер сообщения принадлежит клиенту NATS, а обработчик
// вправе держать Message дольше, чем живёт jetstream.Msg.
func messageFrom(msg jetstream.Msg, meta *jetstream.MsgMetadata, attempt int) broker.Message {
	headers := msg.Headers()
	out := broker.Message{
		Topic:   msg.Subject(),
		Key:     headers.Get(broker.HeaderKey),
		Body:    append([]byte(nil), msg.Data()...),
		Attempt: attempt,
	}
	if len(headers) > 0 {
		out.Headers = make(map[string]string, len(headers))
		for key, values := range headers {
			if key == "" || len(values) == 0 {
				continue
			}
			out.Headers[key] = values[0]
		}
	}
	if meta != nil && !meta.Timestamp.IsZero() {
		out.Timestamp = meta.Timestamp
	}
	return out
}

// attemptOf вычисляет номер повтора: 0 — первая доставка.
//
// Источников два, и они не равны по доверию. Заголовок flecta-attempt
// выставляет отправитель, поэтому значение больше maxAttempt считается
// подделкой: оно игнорируется (в лог — WARN), иначе издатель мог бы отправить
// сообщение в DLQ с первой ошибки или, наоборот, спрятать повторы.
// NumDelivered из метаданных JetStream считает фактические доставки и доверен,
// но ограничивается сверху maxAttempt: если публикация в DLQ не удалась,
// сервер доставляет сообщение снова, и счётчик не должен уходить в
// бесконечность. Берётся большее из двух — так счётчик не «откатывается» назад
// после перезапуска подписки.
func attemptOf(msg jetstream.Msg, meta *jetstream.MsgMetadata, maxAttempt int) int {
	if maxAttempt < 0 {
		maxAttempt = 0
	}
	attempt := attemptHeader(msg.Headers().Get(broker.HeaderAttempt), maxAttempt, msg.Subject())
	if meta != nil && meta.NumDelivered > 1 {
		delivered := int(meta.NumDelivered) - 1
		if delivered > maxAttempt {
			delivered = maxAttempt
		}
		if delivered > attempt {
			attempt = delivered
		}
	}
	return attempt
}

// attemptHeader разбирает flecta-attempt и решает, можно ли ему доверять:
// значение больше maxAttempt считается подделкой, игнорируется и логируется.
func attemptHeader(raw string, maxAttempt int, subject string) int {
	if raw == "" {
		return 0
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return 0
	}
	if n > maxAttempt {
		slog.Warn("broker/nats: ignoring flecta-attempt above MaxRetries (possible header forgery)",
			"subject", subject, "attempt", n, "max_retries", maxAttempt)
		return 0
	}
	return n
}
