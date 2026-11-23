package otel

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/baibeicha/flecta/cache"
	"github.com/baibeicha/flecta/db"
)

func TestDBObserverSpan(t *testing.T) {
	tel, exp := newTestTelemetry(t)
	tel.DBObserver().Observe(context.Background(), db.Event{
		DB:       "main",
		Op:       "query",
		Query:    "SELECT * FROM users WHERE id = $1",
		Duration: 25 * time.Millisecond,
	})

	spans := getSpans(exp)
	if len(spans) != 1 {
		t.Fatalf("exported %d spans, want 1", len(spans))
	}
	sp := spans[0]
	if sp.Name() != "db.query" {
		t.Fatalf("span name = %q, want %q", sp.Name(), "db.query")
	}
	if sp.SpanKind() != trace.SpanKindClient {
		t.Fatalf("span kind = %v, want client", sp.SpanKind())
	}
	requireStringAttr(t, sp, attrDBName, "main")
	requireStringAttr(t, sp, attrDBOperation, "query")
	requireStringAttr(t, sp, attrDBStatement, "SELECT * FROM users WHERE id = $1")

	// Начало сдвинуто назад на Duration, поэтому span длится ≈ Duration.
	d := sp.EndTime().Sub(sp.StartTime())
	if d < 25*time.Millisecond || d > 25*time.Millisecond+time.Second {
		t.Fatalf("span duration = %v, want ≈25ms", d)
	}
	if sp.Status().Code != codes.Unset {
		t.Fatalf("status = %v, want unset", sp.Status().Code)
	}
}

func TestDBObserverError(t *testing.T) {
	tel, exp := newTestTelemetry(t)
	tel.DBObserver().Observe(context.Background(), db.Event{
		DB:       "main",
		Op:       "exec",
		Query:    "DELETE FROM users",
		Duration: time.Millisecond,
		Err:      errors.New("boom"),
	})

	sp := getSpans(exp)[0]
	if sp.Status().Code != codes.Error {
		t.Fatalf("status = %v, want error", sp.Status().Code)
	}
	if msg := exceptionMessage(sp); msg != "boom" {
		t.Fatalf("exception.message = %q, want %q", msg, "boom")
	}
}

func TestDBObserverNormalizesStatement(t *testing.T) {
	tel, exp := newTestTelemetry(t)
	tel.DBObserver().Observe(context.Background(), db.Event{
		DB:    "main",
		Op:    "query",
		Query: "SELECT  *\n\tFROM users\n",
	})

	requireStringAttr(t, getSpans(exp)[0], attrDBStatement, "SELECT * FROM users")
}

func TestDBObserverSkipsSecrets(t *testing.T) {
	tel, exp := newTestTelemetry(t)
	tel.DBObserver().Observe(context.Background(), db.Event{
		DB:    "main",
		Op:    "exec",
		Query: "INSERT INTO users (email, password) VALUES ('a@b.c', 'hunter2')",
	})

	sp := getSpans(exp)[0]
	if v, ok := spanAttr(sp, attrDBStatement); ok {
		t.Fatalf("secret-bearing statement leaked: %q", v.AsString())
	}
}

func TestDBObserverTruncatesStatement(t *testing.T) {
	tel, exp := newTestTelemetry(t)
	tel.DBObserver().Observe(context.Background(), db.Event{
		DB:    "main",
		Op:    "query",
		Query: "SELECT '" + strings.Repeat("x", 400) + "'",
	})

	sp := getSpans(exp)[0]
	v, ok := spanAttr(sp, attrDBStatement)
	if !ok {
		t.Fatal("db.statement missing")
	}
	stmt := v.AsString()
	if len(stmt) > maxStatementLen {
		t.Fatalf("statement is %d bytes, want <= %d", len(stmt), maxStatementLen)
	}
	if !strings.HasSuffix(stmt, "...") {
		t.Fatalf("truncated statement must end with ellipsis: %q", stmt)
	}
	if !utf8.ValidString(stmt) {
		t.Fatalf("truncated statement is not valid UTF-8: %q", stmt)
	}
}

func TestDBObserverEmptyQuery(t *testing.T) {
	tel, exp := newTestTelemetry(t)
	tel.DBObserver().Observe(context.Background(), db.Event{DB: "main", Op: "query"})

	if v, ok := spanAttr(getSpans(exp)[0], attrDBStatement); ok {
		t.Fatalf("empty statement must be skipped, got %q", v.AsString())
	}
}

func TestCacheObserverSpan(t *testing.T) {
	tel, exp := newTestTelemetry(t)
	tel.CacheObserver().Observe(context.Background(), cache.Event{
		Op:        "get",
		Namespace: "users",
		Key:       "users:42",
		Result:    "hit",
		Duration:  2 * time.Millisecond,
	})

	spans := getSpans(exp)
	if len(spans) != 1 {
		t.Fatalf("exported %d spans, want 1", len(spans))
	}
	sp := spans[0]
	if sp.Name() != "cache.get" {
		t.Fatalf("span name = %q, want %q", sp.Name(), "cache.get")
	}
	requireStringAttr(t, sp, attrCacheKey, "users:42")
	requireStringAttr(t, sp, attrCacheNamespace, "users")
	requireStringAttr(t, sp, attrCacheResult, "hit")
	if sp.SpanKind() != trace.SpanKindClient {
		t.Fatalf("span kind = %v, want client", sp.SpanKind())
	}
	if d := sp.EndTime().Sub(sp.StartTime()); d < 2*time.Millisecond {
		t.Fatalf("span duration = %v, want >= 2ms", d)
	}
}

func TestCacheObserverError(t *testing.T) {
	tel, exp := newTestTelemetry(t)
	tel.CacheObserver().Observe(context.Background(), cache.Event{
		Op:        "set",
		Namespace: "users",
		Key:       "users:42",
		Result:    "ok",
		Err:       errors.New("redis down"),
	})

	sp := getSpans(exp)[0]
	if sp.Status().Code != codes.Error {
		t.Fatalf("status = %v, want error", sp.Status().Code)
	}
	requireStringAttr(t, sp, attrCacheResult, "error")
	if msg := exceptionMessage(sp); msg != "redis down" {
		t.Fatalf("exception.message = %q", msg)
	}
}

func TestCacheObserverDefaults(t *testing.T) {
	tel, exp := newTestTelemetry(t)
	tel.CacheObserver().Observe(context.Background(), cache.Event{})

	sp := getSpans(exp)[0]
	if sp.Name() != "cache" {
		t.Fatalf("span name = %q, want %q", sp.Name(), "cache")
	}
	requireStringAttr(t, sp, attrCacheResult, "ok")
	if _, ok := spanAttr(sp, attrCacheKey); ok {
		t.Fatal("empty key must not be recorded")
	}
}

func TestObserversNilTelemetry(t *testing.T) {
	var tel *Telemetry
	tel.DBObserver().Observe(context.Background(), db.Event{DB: "main", Op: "query"})
	tel.CacheObserver().Observe(context.Background(), cache.Event{Op: "get"})

	var zero Telemetry
	zero.DBObserver().Observe(context.Background(), db.Event{DB: "main"})
	zero.CacheObserver().Observe(context.Background(), cache.Event{Op: "get"})
}
