package audit

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	jsonv2 "encoding/json/v2"

	"github.com/baibeicha/flecta/broker"
)

func TestSlogSinkFieldsAndLevels(t *testing.T) {
	cases := []struct {
		result string
		level  string
	}{
		{ResultSuccess, "level=INFO"},
		{ResultDenied, "level=WARN"},
		{ResultError, "level=ERROR"},
		{"custom", "level=INFO"},
	}

	for _, tc := range cases {
		t.Run(tc.result, func(t *testing.T) {
			var buf bytes.Buffer
			logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
			sink := NewSlogSink(logger)

			ev := Event{
				Time:      testTime,
				Actor:     "alice",
				Action:    "login",
				Resource:  "/session",
				Result:    tc.result,
				RequestID: "req-1",
				IP:        "203.0.113.5",
				Metadata:  map[string]string{"status": "403", "method": "POST"},
			}
			if err := sink.Write(context.Background(), ev); err != nil {
				t.Fatalf("write: %v", err)
			}

			out := buf.String()
			wants := []string{
				tc.level,
				"msg=audit",
				"event_time=2026-03-04T05:06:07Z",
				"actor=alice",
				"action=login",
				"resource=/session",
				"result=" + tc.result,
				"request_id=req-1",
				"ip=203.0.113.5",
				"metadata.method=POST",
				"metadata.status=403",
			}
			for _, want := range wants {
				if !strings.Contains(out, want) {
					t.Fatalf("log %q does not contain %q", out, want)
				}
			}
			// Metadata пишется детерминированно: ключи отсортированы.
			if strings.Index(out, "metadata.method") > strings.Index(out, "metadata.status") {
				t.Fatalf("metadata keys are not sorted: %q", out)
			}
		})
	}
}

func TestSlogSinkOmitsEmptyFields(t *testing.T) {
	var buf bytes.Buffer
	sink := NewSlogSink(slog.New(slog.NewTextHandler(&buf, nil)))

	if err := sink.Write(context.Background(), Event{Action: "x", Result: ResultSuccess}); err != nil {
		t.Fatalf("write: %v", err)
	}
	out := buf.String()
	for _, unwanted := range []string{"actor=", "request_id=", "ip=", "metadata."} {
		if strings.Contains(out, unwanted) {
			t.Fatalf("log %q contains empty field %q", out, unwanted)
		}
	}
}

func TestSlogSinkNilLogger(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	sink := NewSlogSink(nil)
	if err := sink.Write(context.Background(), Event{Action: "x", Result: ResultSuccess}); err != nil {
		t.Fatalf("write: %v", err)
	}
	if buf.Len() == 0 {
		t.Fatal("nil logger must fall back to slog.Default")
	}
}

func TestBrokerSink(t *testing.T) {
	ctx := context.Background()
	mem := broker.NewMemory()
	t.Cleanup(func() { _ = mem.Close(context.Background()) })

	msgs := make(chan broker.Message, 1)
	sub, err := mem.Subscribe(ctx, "security.audit", "audit-test", func(_ context.Context, m broker.Message) error {
		msgs <- m
		return nil
	})
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	t.Cleanup(func() { _ = sub.Close() })

	ev := Event{
		Time:      testTime,
		Actor:     "alice",
		Action:    "login",
		Resource:  "/session",
		Result:    ResultSuccess,
		RequestID: "req-1",
		IP:        "203.0.113.5",
		Metadata:  map[string]string{"method": "POST", "status": "201"},
	}
	sink := NewBrokerSink(mem, "security.audit")
	if err := sink.Write(ctx, ev); err != nil {
		t.Fatalf("write: %v", err)
	}

	var msg broker.Message
	select {
	case msg = <-msgs:
	case <-time.After(2 * time.Second):
		t.Fatal("broker sink did not publish the event")
	}

	if msg.Topic != "security.audit" {
		t.Fatalf("topic = %q, want security.audit", msg.Topic)
	}
	if msg.Key != "req-1" {
		t.Fatalf("key = %q, want request id", msg.Key)
	}
	if got := msg.Headers["content-type"]; got != "application/json" {
		t.Fatalf("content-type = %q, want application/json", got)
	}
	if !msg.Timestamp.Equal(testTime) {
		t.Fatalf("timestamp = %v, want %v", msg.Timestamp, testTime)
	}

	var round Event
	if err := jsonv2.Unmarshal(msg.Body, &round); err != nil {
		t.Fatalf("unmarshal body %q: %v", msg.Body, err)
	}
	if !round.Time.Equal(ev.Time) {
		t.Fatalf("time = %v, want %v", round.Time, ev.Time)
	}
	if round.Actor != ev.Actor || round.Action != ev.Action || round.Resource != ev.Resource ||
		round.Result != ev.Result || round.RequestID != ev.RequestID || round.IP != ev.IP {
		t.Fatalf("event = %+v, want %+v", round, ev)
	}
	if !reflect.DeepEqual(round.Metadata, ev.Metadata) {
		t.Fatalf("metadata = %v, want %v", round.Metadata, ev.Metadata)
	}
}

func TestBrokerSinkDefaultTopic(t *testing.T) {
	ctx := context.Background()
	mem := broker.NewMemory()
	t.Cleanup(func() { _ = mem.Close(context.Background()) })

	msgs := make(chan broker.Message, 1)
	sub, err := mem.Subscribe(ctx, DefaultTopic, "audit-test", func(_ context.Context, m broker.Message) error {
		msgs <- m
		return nil
	})
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	t.Cleanup(func() { _ = sub.Close() })

	sink := NewBrokerSink(mem, "  ")
	if err := sink.Write(ctx, Event{Action: "x", Result: ResultSuccess}); err != nil {
		t.Fatalf("write: %v", err)
	}

	select {
	case msg := <-msgs:
		if msg.Topic != DefaultTopic {
			t.Fatalf("topic = %q, want %q", msg.Topic, DefaultTopic)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("broker sink did not publish to the default topic")
	}
}

func TestBrokerSinkNilPublisher(t *testing.T) {
	sink := NewBrokerSink(nil, "audit")
	err := sink.Write(context.Background(), Event{Action: "x"})
	if err == nil {
		t.Fatal("nil publisher must return an error")
	}
	if !strings.Contains(err.Error(), "publisher is nil") {
		t.Fatalf("err = %q, want publisher is nil", err)
	}
}

func TestJoinSinks(t *testing.T) {
	if sink := joinSinks(nil); sink != nil {
		t.Fatalf("joinSinks(nil) = %T, want nil", sink)
	}

	one := &captureSink{}
	if sink := joinSinks([]Sink{one}); sink != one {
		t.Fatalf("joinSinks(one) = %T, want the same sink", sink)
	}

	errA := errors.New("a")
	errB := errors.New("b")
	sink := joinSinks([]Sink{
		SinkFunc(func(context.Context, Event) error { return errA }),
		nil,
		SinkFunc(func(context.Context, Event) error { return errB }),
	})
	err := sink.Write(context.Background(), Event{})
	if !errors.Is(err, errA) || !errors.Is(err, errB) {
		t.Fatalf("err = %v, want both sink errors", err)
	}
}
