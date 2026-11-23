package rabbitmq

import (
	"fmt"
	"strconv"
	"time"

	"github.com/baibeicha/flecta/broker"

	amqp "github.com/rabbitmq/amqp091-go"
)

// contentType по умолчанию: тело сообщения — произвольные байты.
const defaultContentType = "application/octet-stream"

// publication собирает amqp.Publishing из broker.Message.
//
// Headers переносятся как есть, Key и Attempt — в стандартные заголовки
// flecta-key и flecta-attempt. Сообщения публикуются persistent: очереди
// durable, и после перезапуска RabbitMQ сообщения должны пережить рестарт.
func publication(m broker.Message) amqp.Publishing {
	headers := make(amqp.Table, len(m.Headers)+2)
	for k, v := range m.Headers {
		headers[k] = v
	}
	if m.Key != "" {
		headers[broker.HeaderKey] = m.Key
	}
	if m.Attempt > 0 {
		headers[broker.HeaderAttempt] = strconv.Itoa(m.Attempt)
	}
	ts := m.Timestamp
	if ts.IsZero() {
		ts = time.Now()
	}
	return amqp.Publishing{
		Headers:      headers,
		ContentType:  contentType(m.Headers),
		DeliveryMode: amqp.Persistent,
		Timestamp:    ts,
		Body:         m.Body,
	}
}

// contentType берёт тип содержимого из заголовка content-type.
func contentType(headers map[string]string) string {
	if ct := headers["content-type"]; ct != "" {
		return ct
	}
	return defaultContentType
}

// messageFromDelivery восстанавливает broker.Message из доставки.
//
// Topic — routing key (так же драйвер публикует), Key и Attempt читаются из
// стандартных заголовков. ContentType доставки попадает в headers, если
// продюсер не положил content-type в headers сам.
func messageFromDelivery(d amqp.Delivery) broker.Message {
	headers := headersFromTable(d.Headers)
	if d.ContentType != "" {
		if headers == nil {
			headers = make(map[string]string, 1)
		}
		if _, ok := headers["content-type"]; !ok {
			headers["content-type"] = d.ContentType
		}
	}

	m := broker.Message{
		Topic:     d.RoutingKey,
		Headers:   headers,
		Body:      d.Body,
		Timestamp: d.Timestamp,
	}
	if key, ok := headers[broker.HeaderKey]; ok {
		m.Key = key
	}
	if raw, ok := headers[broker.HeaderAttempt]; ok {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			m.Attempt = n
		}
	}
	return m
}

// headersFromTable приводит AMQP-таблицу к map[string]string брокера.
// AMQP-числа приходят как int8/int16/int32/int64/float32/float64, поэтому
// значения форматируются, а не приводятся к string напрямую.
func headersFromTable(t amqp.Table) map[string]string {
	if len(t) == 0 {
		return nil
	}
	out := make(map[string]string, len(t))
	for k, v := range t {
		if v == nil {
			continue
		}
		out[k] = headerString(v)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// headerString форматирует значение AMQP-заголовка.
func headerString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case []byte:
		return string(x)
	case bool:
		return strconv.FormatBool(x)
	case int:
		return strconv.Itoa(x)
	case int8:
		return strconv.FormatInt(int64(x), 10)
	case int16:
		return strconv.FormatInt(int64(x), 10)
	case int32:
		return strconv.FormatInt(int64(x), 10)
	case int64:
		return strconv.FormatInt(x, 10)
	case uint:
		return strconv.FormatUint(uint64(x), 10)
	case uint8:
		return strconv.FormatUint(uint64(x), 10)
	case uint16:
		return strconv.FormatUint(uint64(x), 10)
	case uint32:
		return strconv.FormatUint(uint64(x), 10)
	case uint64:
		return strconv.FormatUint(x, 10)
	case float32:
		return strconv.FormatFloat(float64(x), 'g', -1, 32)
	case float64:
		return strconv.FormatFloat(x, 'g', -1, 64)
	case time.Time:
		return x.Format(time.RFC3339Nano)
	case time.Duration:
		return x.String()
	default:
		return fmt.Sprint(x)
	}
}
