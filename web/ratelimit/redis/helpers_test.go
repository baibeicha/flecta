package redis

import (
	"strings"
	"testing"
	"time"
)

func TestParseReply(t *testing.T) {
	tests := []struct {
		name    string
		raw     []any
		allowed bool
		retry   time.Duration
		wantErr string
	}{
		{name: "allow", raw: []any{int64(1), int64(0)}, allowed: true},
		{name: "deny", raw: []any{int64(0), int64(500)}, retry: 500 * time.Millisecond},
		{name: "float elements", raw: []any{float64(1), float64(42)}, allowed: true, retry: 42 * time.Millisecond},
		{name: "int elements", raw: []any{1, 250}, allowed: true, retry: 250 * time.Millisecond},
		{name: "string elements", raw: []any{"1", "125"}, allowed: true, retry: 125 * time.Millisecond},
		{name: "negative retry is clamped", raw: []any{int64(0), int64(-5)}},
		{name: "short reply", raw: []any{int64(1)}, wantErr: "length"},
		{name: "bad allowed type", raw: []any{true, int64(0)}, wantErr: "type"},
		{name: "bad retry value", raw: []any{int64(1), "x"}, wantErr: "unexpected reply element"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			allowed, retry, err := parseReply(tc.raw)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error = %v, want containing %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseReply(%v) error = %v", tc.raw, err)
			}
			if allowed != tc.allowed || retry != tc.retry {
				t.Fatalf("parseReply(%v) = %v, %v; want %v, %v", tc.raw, allowed, retry, tc.allowed, tc.retry)
			}
		})
	}
}

func TestReplyInt64(t *testing.T) {
	for _, tc := range []struct {
		in   any
		want int64
	}{
		{in: int64(7), want: 7},
		{in: 8, want: 8},
		{in: float64(9), want: 9},
		{in: "10", want: 10},
	} {
		got, err := replyInt64(tc.in)
		if err != nil || got != tc.want {
			t.Fatalf("replyInt64(%v) = %d, %v; want %d, nil", tc.in, got, err, tc.want)
		}
	}
	if _, err := replyInt64("nope"); err == nil {
		t.Fatal("replyInt64(\"nope\") error = nil, want error")
	}
	if _, err := replyInt64(true); err == nil {
		t.Fatal("replyInt64(true) error = nil, want error")
	}
}

func TestRetryAfterSeconds(t *testing.T) {
	tests := []struct {
		in   time.Duration
		want int64
	}{
		{in: 0, want: 1},
		{in: -time.Second, want: 1},
		{in: time.Millisecond, want: 1},
		{in: time.Second, want: 1},
		{in: 1001 * time.Millisecond, want: 2},
		{in: 2 * time.Hour, want: 7200},
		{in: time.Duration(1) << 62, want: retryAfterMax},
	}
	for _, tc := range tests {
		if got := retryAfterSeconds(tc.in); got != tc.want {
			t.Fatalf("retryAfterSeconds(%v) = %d, want %d", tc.in, got, tc.want)
		}
	}
}

func TestBucketTTL(t *testing.T) {
	// Быстрый лимитер: полное пополнение укладывается в минимальный TTL.
	if got := bucketTTL(10, 20); got != minTTL {
		t.Fatalf("bucketTTL(10, 20) = %v, want %v", got, minTTL)
	}

	// Медленный лимитер: TTL покрывает полное пополнение с запасом.
	const rps = 0.001
	const burst = 100
	refill := time.Duration(float64(burst)/rps) * time.Second
	got := bucketTTL(rps, burst)
	if got < refill {
		t.Fatalf("bucketTTL(%v, %d) = %v, want >= refill %v", rps, burst, got, refill)
	}
	if got > maxTTL {
		t.Fatalf("bucketTTL(%v, %d) = %v, want <= %v", rps, burst, got, maxTTL)
	}

	// Экстремально малый rps: TTL ограничен сверху, без переполнения.
	if got := bucketTTL(1e-12, 100); got != maxTTL {
		t.Fatalf("bucketTTL(1e-12, 100) = %v, want %v", got, maxTTL)
	}
}
