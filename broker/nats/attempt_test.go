package nats

import (
	"context"
	"errors"
	"testing"

	"github.com/baibeicha/flecta/broker"
)

// TestAttemptHeader: заголовок flecta-attempt не доверяется — значение больше
// MaxRetries игнорируется, чтобы издатель не мог отправить сообщение в DLQ с
// первой ошибки.
func TestAttemptHeader(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		max  int
		want int
	}{
		{name: "empty", raw: "", max: 3, want: 0},
		{name: "garbage", raw: "not-a-number", max: 3, want: 0},
		{name: "zero", raw: "0", max: 3, want: 0},
		{name: "negative", raw: "-2", max: 3, want: 0},
		{name: "within max", raw: "2", max: 3, want: 2},
		{name: "at max", raw: "3", max: 3, want: 3},
		{name: "above max ignored", raw: "99", max: 3, want: 0},
		{name: "above zero max ignored", raw: "1", max: 0, want: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := attemptHeader(tt.raw, tt.max, "orders.created"); got != tt.want {
				t.Fatalf("attemptHeader(%q, %d) = %d, want %d", tt.raw, tt.max, got, tt.want)
			}
		})
	}
}

// TestToDLQDisabled: подписка без DLQ-топика (wildcard или DLQ-suffix) не
// переопубликовывает сообщение и не падает.
func TestToDLQDisabled(t *testing.T) {
	s := &Subscription{group: "g", ctx: context.Background()}
	msg := broker.Message{Topic: "orders.created.dlq", Body: []byte("x")}
	if err := s.toDLQ(msg, errors.New("boom")); err != nil {
		t.Fatalf("toDLQ without dlq topic: %v", err)
	}
}
