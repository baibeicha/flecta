package sqlite_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/baibeicha/flecta/broker"
	"github.com/baibeicha/flecta/db"
	"github.com/baibeicha/flecta/outbox"
)

func TestOutboxFlow(t *testing.T) {
	ctx := context.Background()
	d := openDB(t)

	mem := broker.NewMemory()
	t.Cleanup(func() { _ = mem.Close(ctx) })

	received := make(chan broker.Message, 1)
	if _, err := mem.Subscribe(ctx, "orders", "g", func(_ context.Context, m broker.Message) error {
		received <- m
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	o, err := outbox.New(d, mem, &outbox.Section{Table: "flecta_outbox", Batch: 10, Interval: time.Hour}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	err = d.Tx(ctx, func(tx *db.Tx) error {
		if _, err := tx.Exec(ctx, `CREATE TABLE orders(id INTEGER PRIMARY KEY, name TEXT)`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO orders(id, name) VALUES (1, 'first')`); err != nil {
			return err
		}
		return o.Add(ctx, tx, broker.Message{Topic: "orders", Key: "1", Body: []byte(`{"id":1}`)})
	})
	if err != nil {
		t.Fatal(err)
	}

	n, err := o.RunOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("published: %d", n)
	}

	select {
	case m := <-received:
		if m.Topic != "orders" || string(m.Body) != `{"id":1}` {
			t.Fatalf("message: %+v", m)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("outbox message not delivered")
	}

	// повторный проход — нечего публиковать
	n, err = o.RunOnce(ctx)
	if err != nil || n != 0 {
		t.Fatalf("second run: n=%d err=%v", n, err)
	}
}

func TestOutboxRollback(t *testing.T) {
	ctx := context.Background()
	d := openDB(t)
	mem := broker.NewMemory()
	t.Cleanup(func() { _ = mem.Close(ctx) })

	o, err := outbox.New(d, mem, &outbox.Section{Table: "flecta_outbox"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	err = d.Tx(ctx, func(tx *db.Tx) error {
		if err := o.Add(ctx, tx, broker.Message{Topic: "orders", Body: []byte("x")}); err != nil {
			return err
		}
		return errors.New("business failure")
	})
	if err == nil {
		t.Fatal("expected rollback")
	}

	n, err := o.RunOnce(ctx)
	if err != nil || n != 0 {
		t.Fatalf("rolled back outbox must be empty: n=%d err=%v", n, err)
	}
}

type failingPublisher struct{ calls int }

func (f *failingPublisher) Publish(context.Context, ...broker.Message) error {
	f.calls++
	return errors.New("broker down")
}

func TestOutboxPublishFailureKeepsMessage(t *testing.T) {
	ctx := context.Background()
	d := openDB(t)
	fp := &failingPublisher{}

	o, err := outbox.New(d, fp, &outbox.Section{Table: "flecta_outbox"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := d.Tx(ctx, func(tx *db.Tx) error {
		return o.Add(ctx, tx, broker.Message{Topic: "orders", Body: []byte("x")})
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := o.RunOnce(ctx); err == nil {
		t.Fatal("expected publish error")
	}
	if fp.calls != 1 {
		t.Fatalf("calls: %d", fp.calls)
	}

	// сообщение всё ещё не опубликовано и попытка учтена
	got, err := d.QueryOne[int](ctx, `SELECT attempts FROM flecta_outbox`)
	if err != nil {
		t.Fatal(err)
	}
	if got != 1 {
		t.Fatalf("attempts: %d", got)
	}
}
