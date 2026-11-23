package outbox

import (
	"strings"
	"testing"
	"time"
)

// TestSupportsSkipLocked: claim строк поддержан PostgreSQL и MySQL 8, у SQLite
// его нет — там допустим только один publisher.
func TestSupportsSkipLocked(t *testing.T) {
	tests := []struct {
		dialect string
		want    bool
	}{
		{"postgres", true},
		{"mysql", true},
		{"sqlite", false},
		{"", false},
		{"unknown", false},
	}
	for _, tt := range tests {
		if got := supportsSkipLocked(tt.dialect); got != tt.want {
			t.Errorf("supportsSkipLocked(%q) = %v, want %v", tt.dialect, got, tt.want)
		}
	}
}

// TestShardPredicate: шард строится через id % total, для MySQL — через
// MOD(id, total); total <= 1 фильтра не даёт.
func TestShardPredicate(t *testing.T) {
	tests := []struct {
		dialect string
		index   int
		total   int
		want    string
	}{
		{"sqlite", 0, 2, "id % 2 = 0"},
		{"postgres", 1, 4, "id % 4 = 1"},
		{"mysql", 1, 3, "MOD(id, 3) = 1"},
		{"sqlite", 0, 1, ""},
		{"mysql", 0, 0, ""},
	}
	for _, tt := range tests {
		if got := shardPredicate(tt.dialect, tt.index, tt.total); got != tt.want {
			t.Errorf("shardPredicate(%q, %d, %d) = %q, want %q",
				tt.dialect, tt.index, tt.total, got, tt.want)
		}
	}
}

// TestBatchQuery: выборка берёт только строки с attempts < max_attempts и
// наступившим next_attempt_at, а для диалектов с claim'ом ставит SKIP LOCKED.
func TestBatchQuery(t *testing.T) {
	o := &Outbox{cfg: Section{Table: "flecta_outbox", Batch: 5, MaxAttempts: 3}}

	query, args := o.batchQuery(false)
	for _, want := range []string{
		"published_at IS NULL",
		"dead_letter_at IS NULL",
		"attempts < :max_attempts",
		"COALESCE(next_attempt_at, created_at) <= :now",
		"LIMIT 5",
	} {
		if !strings.Contains(query, want) {
			t.Fatalf("batchQuery не содержит %q:\n%s", want, query)
		}
	}
	if strings.Contains(query, "FOR UPDATE") {
		t.Fatalf("без claim'а в запросе не должно быть FOR UPDATE:\n%s", query)
	}
	if args["max_attempts"] != 3 {
		t.Fatalf("max_attempts = %v, want 3", args["max_attempts"])
	}
	if _, ok := args["now"].(time.Time); !ok {
		t.Fatalf("now = %T, want time.Time", args["now"])
	}

	locked, _ := o.batchQuery(true)
	if !strings.HasSuffix(strings.TrimSpace(locked), "FOR UPDATE SKIP LOCKED") {
		t.Fatalf("locked query без FOR UPDATE SKIP LOCKED:\n%s", locked)
	}
	if strings.Index(locked, "LIMIT 5") > strings.Index(locked, "FOR UPDATE") {
		t.Fatalf("LIMIT должен идти до FOR UPDATE:\n%s", locked)
	}

	sharded := &Outbox{
		cfg:        Section{Table: "flecta_outbox", Batch: 5, MaxAttempts: 3},
		shardWhere: "id % 2 = 0",
	}
	shardedQuery, _ := sharded.batchQuery(false)
	if !strings.Contains(shardedQuery, "id % 2 = 0") {
		t.Fatalf("sharded batchQuery не содержит фильтр шарда:\n%s", shardedQuery)
	}
}

// TestBackoff: пауза растёт по экспоненте и упирается в максимум.
func TestBackoff(t *testing.T) {
	tests := []struct {
		name     string
		attempts int
		want     time.Duration
	}{
		{"zero attempts", 0, time.Second},
		{"first", 1, time.Second},
		{"second", 2, 2 * time.Second},
		{"third", 3, 4 * time.Second},
		{"tenth", 10, 512 * time.Second},
		{"beyond cap", 20, time.Hour},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Backoff(time.Second, time.Hour, tt.attempts); got != tt.want {
				t.Fatalf("Backoff(1s, 1h, %d) = %v, want %v", tt.attempts, got, tt.want)
			}
		})
	}

	if got := Backoff(0, time.Hour, 3); got != 0 {
		t.Fatalf("Backoff с нулевой базой = %v, want 0", got)
	}
	if got := Backoff(time.Minute, time.Minute, 10); got != time.Minute {
		t.Fatalf("Backoff с max == base = %v, want %v", got, time.Minute)
	}
}

// TestDeadLetterTopic: явный dead_letter важнее суффикса по умолчанию.
func TestDeadLetterTopic(t *testing.T) {
	if got := (&Outbox{cfg: Section{}}).deadLetterTopic("orders"); got != "orders"+DefaultDLQSuffix {
		t.Fatalf("deadLetterTopic = %q, want orders%s", got, DefaultDLQSuffix)
	}
	if got := (&Outbox{cfg: Section{DeadLetter: "dead.orders"}}).deadLetterTopic("orders"); got != "dead.orders" {
		t.Fatalf("deadLetterTopic = %q, want dead.orders", got)
	}
}

// TestMaxAttemptsErrorCode: причина DLQ-перевода даёт стабильный код.
func TestMaxAttemptsErrorCode(t *testing.T) {
	if ErrMaxAttempts == nil {
		t.Fatal("ErrMaxAttempts must be non-nil")
	}
	coder, ok := ErrMaxAttempts.(interface{ ErrorCode() string })
	if !ok {
		t.Fatalf("%T не реализует ErrorCode", ErrMaxAttempts)
	}
	if code := coder.ErrorCode(); code != "outbox_max_attempts" {
		t.Fatalf("ErrorCode = %q, want outbox_max_attempts", code)
	}
}
