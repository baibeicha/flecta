package audit

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/baibeicha/flecta/web"
)

var testTime = time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)

func TestSinkFunc(t *testing.T) {
	var (
		gotCtx context.Context
		gotEv  Event
	)
	sink := SinkFunc(func(ctx context.Context, ev Event) error {
		gotCtx, gotEv = ctx, ev
		return nil
	})

	ctx := context.Background()
	if err := sink.Write(ctx, Event{Action: "probe"}); err != nil {
		t.Fatalf("write: %v", err)
	}
	if gotCtx != ctx {
		t.Fatal("SinkFunc did not receive the context")
	}
	if gotEv.Action != "probe" {
		t.Fatalf("action = %q, want probe", gotEv.Action)
	}
}

func TestLogFillsContext(t *testing.T) {
	sink := &captureSink{}
	logger := New(sink,
		WithActor(func(context.Context) string { return " alice " }),
		WithClock(func() time.Time { return testTime }),
	)

	req := httptest.NewRequest(http.MethodPost, "/login", nil)
	req.RemoteAddr = "203.0.113.7:4567"
	ctx := web.WithRequestID(web.WithRequest(context.Background(), req), "req-1")

	err := logger.Log(ctx, Event{
		Action:   "login",
		Resource: "/session",
		Result:   ResultSuccess,
		Metadata: map[string]string{"m": "v"},
	})
	if err != nil {
		t.Fatalf("log: %v", err)
	}

	ev := sink.last()
	if !ev.Time.Equal(testTime) {
		t.Fatalf("time = %v, want %v", ev.Time, testTime)
	}
	if ev.Actor != "alice" {
		t.Fatalf("actor = %q, want alice", ev.Actor)
	}
	if ev.RequestID != "req-1" {
		t.Fatalf("request id = %q, want req-1", ev.RequestID)
	}
	if ev.IP != "203.0.113.7" {
		t.Fatalf("ip = %q, want 203.0.113.7", ev.IP)
	}
	if ev.Action != "login" || ev.Resource != "/session" || ev.Result != ResultSuccess {
		t.Fatalf("event fields changed: %+v", ev)
	}
	if ev.Metadata["m"] != "v" {
		t.Fatalf("metadata = %v, want m=v", ev.Metadata)
	}
}

func TestLogPreservesFilledFields(t *testing.T) {
	sink := &captureSink{}
	preset := testTime.Add(time.Hour)
	actorCalls := 0
	logger := New(sink,
		WithActor(func(context.Context) string {
			actorCalls++
			return "from-context"
		}),
		WithClock(func() time.Time { return testTime }),
	)

	err := logger.Log(context.Background(), Event{
		Time:      preset,
		Actor:     "bob",
		RequestID: "req-2",
		IP:        "10.0.0.9",
	})
	if err != nil {
		t.Fatalf("log: %v", err)
	}

	ev := sink.last()
	if !ev.Time.Equal(preset) || ev.Actor != "bob" || ev.RequestID != "req-2" || ev.IP != "10.0.0.9" {
		t.Fatalf("filled fields overwritten: %+v", ev)
	}
	if actorCalls != 0 {
		t.Fatalf("WithActor called %d times for an event with actor", actorCalls)
	}
}

func TestLogDefaultActorEmpty(t *testing.T) {
	sink := &captureSink{}
	logger := New(sink)

	if err := logger.Log(context.Background(), Event{Action: "x"}); err != nil {
		t.Fatalf("log: %v", err)
	}
	ev := sink.last()
	if ev.Actor != "" {
		t.Fatalf("actor = %q, want empty by default", ev.Actor)
	}
	if ev.Time.IsZero() {
		t.Fatal("time is zero, want current time")
	}
}

func TestWithClockNilFallsBackToNow(t *testing.T) {
	sink := &captureSink{}
	logger := New(sink,
		WithClock(func() time.Time { return testTime }),
		WithClock(nil),
	)

	before := time.Now()
	if err := logger.Log(context.Background(), Event{}); err != nil {
		t.Fatalf("log: %v", err)
	}
	ev := sink.last()
	if ev.Time.Before(before) || ev.Time.After(time.Now()) {
		t.Fatalf("time = %v, want between %v and now", ev.Time, before)
	}
}

func TestLogNoSink(t *testing.T) {
	logger := New(nil)
	err := logger.Log(context.Background(), Event{Action: "x"})
	if !errors.Is(err, errNoSink) {
		t.Fatalf("err = %v, want errNoSink", err)
	}
}

func TestLogSinkError(t *testing.T) {
	sentinel := errors.New("storage down")
	logger := New(SinkFunc(func(context.Context, Event) error { return sentinel }))

	err := logger.Log(context.Background(), Event{Action: "x"})
	if !errors.Is(err, sentinel) {
		t.Fatalf("err = %v, want wrapped sentinel", err)
	}
	if !strings.Contains(err.Error(), "audit: write event") {
		t.Fatalf("err = %q, want audit context", err)
	}
}

func TestLogNilLogger(t *testing.T) {
	var logger *Logger
	if err := logger.Log(context.Background(), Event{Action: "x"}); err != nil {
		t.Fatalf("nil logger log: %v", err)
	}
}

func TestLogConcurrent(t *testing.T) {
	const n = 50
	sink := &captureSink{}
	logger := New(sink,
		WithActor(func(context.Context) string { return "actor" }),
		WithClock(func() time.Time { return testTime }),
	)

	var wg sync.WaitGroup
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := logger.Log(context.Background(), Event{Action: "x", Result: ResultSuccess}); err != nil {
				t.Errorf("log: %v", err)
			}
		}()
	}
	wg.Wait()

	if got := sink.len(); got != n {
		t.Fatalf("events = %d, want %d", got, n)
	}
	for _, ev := range sink.got() {
		if ev.Actor != "actor" || !ev.Time.Equal(testTime) {
			t.Fatalf("event not enriched: %+v", ev)
		}
	}
}

func TestLoggerRedactsSensitiveMetadata(t *testing.T) {
	var got Event
	l := New(SinkFunc(func(_ context.Context, ev Event) error {
		got = ev
		return nil
	}))
	in := map[string]string{
		"password": "p", "token": "t", "Authorization": "Bearer x",
		"user": "alice", "path": "/orders",
	}
	if err := l.Log(context.Background(), Event{Metadata: in}); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"password", "token", "Authorization"} {
		if got.Metadata[k] != "***redacted***" {
			t.Fatalf("%s = %q, want redacted", k, got.Metadata[k])
		}
	}
	if got.Metadata["user"] != "alice" || got.Metadata["path"] != "/orders" {
		t.Fatalf("non-sensitive metadata changed: %v", got.Metadata)
	}
	if in["password"] != "p" || in["token"] != "t" {
		t.Fatalf("caller metadata was mutated: %v", in)
	}
}

func TestEventPolicyFieldsAndJSONOmitEmpty(t *testing.T) {
	ev := Event{
		Time:       testTime,
		Actor:      "user:1",
		TenantID:   "t-123",
		Action:     "egress.request",
		Resource:   "https://api.openai.com/v1/chat",
		Result:     ResultSuccess,
		PolicyHash: "sha256:abc",
		RuleID:     "rule-42",
		Verdict:    "allow",
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	s := string(raw)
	for _, want := range []string{`"tenant_id":"t-123"`, `"policy_hash":"sha256:abc"`, `"rule_id":"rule-42"`, `"verdict":"allow"`} {
		if !strings.Contains(s, want) {
			t.Errorf("JSON %s missing %s", s, want)
		}
	}

	empty := Event{Time: testTime, Action: "ping", Result: ResultSuccess}
	rawEmpty, err := json.Marshal(empty)
	if err != nil {
		t.Fatalf("Marshal empty: %v", err)
	}
	sEmpty := string(rawEmpty)
	for _, omit := range []string{"tenant_id", "policy_hash", "rule_id", "verdict"} {
		if strings.Contains(sEmpty, omit) {
			t.Errorf("JSON %s should omit empty %s", sEmpty, omit)
		}
	}
}
