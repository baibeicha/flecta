package sqlite_test

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/baibeicha/flecta/db"
	"github.com/baibeicha/flecta/db/sqlite"
)

// normalizedSink собирает Event.Query конкретного соединения.
type normalizedSink struct {
	mu      sync.Mutex
	db      string
	queries []string
}

func (s *normalizedSink) Observe(_ context.Context, ev db.Event) {
	if ev.DB != s.db {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.queries = append(s.queries, ev.Query)
}

func (s *normalizedSink) snapshot() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.queries...)
}

// TestObserverReceivesNormalizedQuery: в db.Event.Query нет литералов, длина
// ограничена, исполняемый SQL при этом не меняется.
func TestObserverReceivesNormalizedQuery(t *testing.T) {
	sqlite.Enable()
	// db.Open открывает единственное соединение "default".
	sink := &normalizedSink{db: "default"}
	db.RegisterObserver(sink)

	d, err := db.Open(context.Background(), &db.Section{
		Driver:  "sqlite",
		DSN:     "file:normalize_db?mode=memory&cache=shared",
		MaxOpen: 1,
		MaxIdle: 1,
	}, discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })

	ctx := context.Background()
	if _, err := d.Exec(ctx, `CREATE TABLE secrets (id INTEGER PRIMARY KEY, token TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(ctx, `INSERT INTO secrets (id, token) VALUES (1, 'hunter2')`); err != nil {
		t.Fatal(err)
	}
	// Литерал в WHERE должен остаться рабочим, а в событие попасть как `?`.
	n, err := d.QueryOne[int64](ctx, `SELECT COUNT(*) FROM secrets WHERE token = 'hunter2'`)
	if err != nil {
		t.Fatalf("query with literal must still execute: %v", err)
	}
	if n != 1 {
		t.Fatalf("count = %d, want 1", n)
	}

	queries := sink.snapshot()
	if len(queries) == 0 {
		t.Fatal("observer received no events")
	}
	for _, q := range queries {
		if strings.Contains(q, "hunter2") {
			t.Fatalf("event leaked a literal: %q", q)
		}
		if utf8.RuneCountInString(q) > 256 {
			t.Fatalf("event query is too long (%d runes): %q", utf8.RuneCountInString(q), q)
		}
	}

	found := false
	for _, q := range queries {
		if strings.Contains(q, "FROM secrets WHERE token = ?") {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("normalized query not found in events: %v", queries)
	}
}

// TestSlowLogUsesNormalizedSQL: slow-query лог не содержит значений литералов.
func TestSlowLogUsesNormalizedSQL(t *testing.T) {
	sqlite.Enable()
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	d, err := db.Open(context.Background(), &db.Section{
		Driver:    "sqlite",
		DSN:       "file:slow_norm?mode=memory&cache=shared",
		MaxOpen:   1,
		MaxIdle:   1,
		SlowQuery: time.Nanosecond, // логируем все запросы
	}, logger)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })

	ctx := context.Background()
	if _, err := d.Exec(ctx, `CREATE TABLE tokens (id INTEGER PRIMARY KEY, value TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	buf.Reset()
	if _, err := d.Query[int64](ctx, `WITH RECURSIVE cnt(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM cnt WHERE x < 200000) SELECT COUNT(*) FROM cnt WHERE x = 42`); err != nil {
		t.Fatal(err)
	}

	logged := buf.String()
	if strings.Contains(logged, "super-secret-token") {
		t.Fatalf("slow-query log leaked the literal:\n%s", logged)
	}
	if !strings.Contains(logged, "WHERE x = ?") {
		t.Fatalf("slow-query log must contain normalized SQL:\n%s", logged)
	}
}
