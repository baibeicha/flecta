package kafka

import (
	"errors"
	"testing"
	"time"

	"github.com/baibeicha/flecta/broker"
)

// testPolicy — политика повторов для тестов чистой логики.
func testPolicy() policy {
	return policy{
		topic:      "orders",
		retryTopic: "orders.retry",
		dlqTopic:   "orders.dlq",
		retries:    2,
		delay:      25 * time.Millisecond,
	}
}

func TestPolicyFail(t *testing.T) {
	tests := []struct {
		name         string
		retries      int
		msg          broker.Message
		wantTopic    string
		wantAttempt  string
		wantOriginal string
		wantDLQ      bool
		wantDelay    time.Duration
	}{
		{
			name:         "первая ошибка уходит в retry",
			retries:      2,
			msg:          broker.Message{Topic: "orders", Body: []byte("x")},
			wantTopic:    "orders.retry",
			wantAttempt:  "1",
			wantOriginal: "orders",
			wantDelay:    25 * time.Millisecond,
		},
		{
			name:    "повтор из retry-топика уходит в retry с attempt+1",
			retries: 2,
			msg: broker.Message{
				Topic:   "orders.retry",
				Attempt: 1,
				Headers: map[string]string{broker.HeaderAttempt: "1", broker.HeaderTopic: "orders"},
			},
			wantTopic:    "orders.retry",
			wantAttempt:  "2",
			wantOriginal: "orders",
			wantDelay:    25 * time.Millisecond,
		},
		{
			name:    "исчерпанные попытки уходят в DLQ",
			retries: 2,
			msg: broker.Message{
				Topic:   "orders.retry",
				Attempt: 2,
				Headers: map[string]string{broker.HeaderAttempt: "2", broker.HeaderTopic: "orders"},
			},
			wantTopic:    "orders.dlq",
			wantAttempt:  "2",
			wantOriginal: "orders",
			wantDLQ:      true,
		},
		{
			name:         "нулевой номер попытки при нуле повторов уходит в DLQ",
			retries:      0,
			msg:          broker.Message{Topic: "orders"},
			wantTopic:    "orders.dlq",
			wantAttempt:  "", // заголовка попытки не было — и не появляется
			wantOriginal: "orders",
			wantDLQ:      true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pol := testPolicy()
			pol.retries = tt.retries

			out := pol.fail(tt.msg, errors.New("boom"))

			if out.msg.Topic != tt.wantTopic {
				t.Fatalf("msg.Topic = %q, want %q", out.msg.Topic, tt.wantTopic)
			}
			if out.dlq != tt.wantDLQ {
				t.Fatalf("dlq = %v, want %v", out.dlq, tt.wantDLQ)
			}
			if out.delay != tt.wantDelay {
				t.Fatalf("delay = %v, want %v", out.delay, tt.wantDelay)
			}
			if got := out.msg.Headers[broker.HeaderAttempt]; got != tt.wantAttempt {
				t.Fatalf("%s = %q, want %q", broker.HeaderAttempt, got, tt.wantAttempt)
			}
			if got := out.msg.Headers[broker.HeaderTopic]; got != tt.wantOriginal {
				t.Fatalf("%s = %q, want %q", broker.HeaderTopic, got, tt.wantOriginal)
			}
			if string(out.msg.Body) != string(tt.msg.Body) {
				t.Fatalf("body = %q, want %q", out.msg.Body, tt.msg.Body)
			}

			if out.drop {
				t.Fatalf("drop = true, want публикацию")
			}
			errHeader := out.msg.Headers[broker.HeaderError]
			if tt.wantDLQ && (errHeader == "" || errHeader == "boom") {
				t.Fatalf("%s = %q, want тип ошибки без текста", broker.HeaderError, errHeader)
			}
			if tt.wantDLQ && out.msg.Headers[broker.HeaderErrorCode] != "error" {
				t.Fatalf("%s = %q, want error", broker.HeaderErrorCode, out.msg.Headers[broker.HeaderErrorCode])
			}
			if !tt.wantDLQ && errHeader != "" {
				t.Fatalf("retry-сообщение содержит %s = %q", broker.HeaderError, errHeader)
			}
		})
	}
}

func TestPolicyFailDoesNotMutateSource(t *testing.T) {
	p := testPolicy()
	src := broker.Message{
		Topic:   "orders",
		Key:     "k",
		Body:    []byte("x"),
		Headers: map[string]string{"x": "1"},
	}
	_ = p.fail(src, errors.New("boom"))
	if got := src.Headers[broker.HeaderAttempt]; got != "" {
		t.Fatalf("исходное сообщение получило %s = %q", broker.HeaderAttempt, got)
	}
	if got := src.Headers[broker.HeaderTopic]; got != "" {
		t.Fatalf("исходное сообщение получило %s = %q", broker.HeaderTopic, got)
	}
	if src.Attempt != 0 {
		t.Fatalf("исходное сообщение получило Attempt = %d", src.Attempt)
	}
}

func TestPolicyFailKeepsBodyAndKey(t *testing.T) {
	p := testPolicy()
	src := broker.Message{Topic: "orders", Key: "42", Body: []byte("payload"), Headers: map[string]string{"traceparent": "abc"}}
	out := p.fail(src, errors.New("boom"))
	if out.msg.Key != "42" || string(out.msg.Body) != "payload" {
		t.Fatalf("key/body = %q/%q", out.msg.Key, out.msg.Body)
	}
	if got := out.msg.Headers["traceparent"]; got != "abc" {
		t.Fatalf("traceparent = %q, want %q", got, "abc")
	}
}

func TestPolicyFailDropForDLQTopic(t *testing.T) {
	// DLQ для DLQ-топика запрещён: политика не публикует сообщение, а
	// сообщает вызывающему, что провал нужно залогировать как инцидент.
	p := testPolicy()
	p.dlqTopic = ""

	out := p.fail(broker.Message{Topic: "orders.dlq", Attempt: 2}, errors.New("boom"))
	if !out.drop {
		t.Fatalf("drop = false, want true")
	}
	if out.dlq {
		t.Fatal("dlq = true, want false")
	}
	if out.msg.Topic != "" || out.msg.Headers != nil {
		t.Fatalf("drop-outcome не должен содержать сообщения: %+v", out.msg)
	}
}

func TestPolicyFailIgnoresUntrustedHeader(t *testing.T) {
	// Политика смотрит только на Attempt: заголовок flecta-attempt не
	// доверяется (fromRecord принимает его лишь из retry-топика), поэтому
	// подделанный заголовок не должен отправлять сообщение в DLQ.
	p := testPolicy()
	out := p.fail(broker.Message{
		Topic:   "orders",
		Headers: map[string]string{broker.HeaderAttempt: "99"},
	}, errors.New("boom"))
	if out.dlq {
		t.Fatal("подделанный заголовок не должен отправлять сообщение в DLQ")
	}
	if out.msg.Topic != "orders.retry" {
		t.Fatalf("retry topic = %q, want orders.retry", out.msg.Topic)
	}
	if out.msg.Attempt != 1 {
		t.Fatalf("Attempt = %d, want 1", out.msg.Attempt)
	}
}

func TestTrustedAttempt(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		max  int
		want int
	}{
		{name: "empty", raw: "", max: 3, want: 0},
		{name: "garbage", raw: "много", max: 3, want: 0},
		{name: "zero", raw: "0", max: 3, want: 0},
		{name: "negative", raw: "-1", max: 3, want: 0},
		{name: "within max", raw: "2", max: 3, want: 2},
		{name: "at max", raw: "3", max: 3, want: 3},
		{name: "above max ignored", raw: "99", max: 3, want: 0},
		{name: "above zero max ignored", raw: "1", max: 0, want: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := trustedAttempt(tt.raw, tt.max, "orders.retry"); got != tt.want {
				t.Fatalf("trustedAttempt(%q, %d) = %d, want %d", tt.raw, tt.max, got, tt.want)
			}
		})
	}
}

func TestOriginalTopic(t *testing.T) {
	msg := broker.Message{Topic: "orders.retry"}
	if got := originalTopic(msg, "orders"); got != "orders" {
		t.Fatalf("originalTopic = %q, want %q", got, "orders")
	}
	msg.Headers = map[string]string{broker.HeaderTopic: "payments"}
	if got := originalTopic(msg, "orders"); got != "payments" {
		t.Fatalf("originalTopic = %q, want %q", got, "payments")
	}
}
