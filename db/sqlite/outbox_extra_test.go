package sqlite_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/baibeicha/flecta/broker"
	"github.com/baibeicha/flecta/db"
	"github.com/baibeicha/flecta/inbox"
	"github.com/baibeicha/flecta/outbox"
)

// TestOutboxPurge: Purge удаляет только опубликованные сообщения старше before.
func TestOutboxPurge(t *testing.T) {
	ctx := context.Background()
	d := openDB(t)

	mem := broker.NewMemory()
	t.Cleanup(func() { _ = mem.Close(ctx) })

	o, err := outbox.New(d, mem, &outbox.Section{Table: "flecta_outbox", Batch: 10}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	// две записи, которые будут опубликованы
	if err := d.Tx(ctx, func(tx *db.Tx) error {
		return o.Add(ctx, tx,
			broker.Message{Topic: "orders", Key: "1", Body: []byte("a")},
			broker.Message{Topic: "orders", Key: "2", Body: []byte("b")})
	}); err != nil {
		t.Fatal(err)
	}
	if n, err := o.RunOnce(ctx); err != nil || n != 2 {
		t.Fatalf("publish: n=%d err=%v", n, err)
	}

	// третья запись остаётся неопубликованной
	if err := d.Tx(ctx, func(tx *db.Tx) error {
		return o.Add(ctx, tx, broker.Message{Topic: "orders", Key: "3", Body: []byte("c")})
	}); err != nil {
		t.Fatal(err)
	}

	// before в прошлом — опубликованное ещё не «старше», ничего не удаляем
	if n, err := o.Purge(ctx, time.Now().Add(-time.Hour)); err != nil || n != 0 {
		t.Fatalf("purge past: n=%d err=%v", n, err)
	}

	// before в будущем — удаляются обе опубликованные записи
	n, err := o.Purge(ctx, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("purged: %d, want 2", n)
	}

	total, err := d.QueryOne[int64](ctx, `SELECT COUNT(*) FROM flecta_outbox`)
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 {
		t.Fatalf("rows after purge: %d, want 1", total)
	}
	pending, err := d.QueryOne[int64](ctx, `SELECT COUNT(*) FROM flecta_outbox WHERE published_at IS NULL`)
	if err != nil {
		t.Fatal(err)
	}
	if pending != 1 {
		t.Fatalf("pending rows after purge: %d, want 1", pending)
	}

	// повторный Purge идемпотентен
	if n, err := o.Purge(ctx, time.Now().Add(time.Hour)); err != nil || n != 0 {
		t.Fatalf("second purge: n=%d err=%v", n, err)
	}
}

// TestInboxHandleOnce: первый Handle обрабатывает сообщение, повторный — нет.
func TestInboxHandleOnce(t *testing.T) {
	ctx := context.Background()
	d := openDB(t)

	in, err := inbox.New(d, "", discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	if in.Table() != inbox.DefaultTable {
		t.Fatalf("default table: %q", in.Table())
	}
	if err := in.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(ctx, `CREATE TABLE payments(id INTEGER PRIMARY KEY, amount INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}

	calls := 0
	pay := func(ctx context.Context, tx *db.Tx) error {
		calls++
		_, err := tx.Exec(ctx, `INSERT INTO payments(id, amount) VALUES (:id, :amount)`,
			db.Named{"id": calls, "amount": 100})
		return err
	}

	handled, err := in.Handle(ctx, "msg-1", pay)
	if err != nil {
		t.Fatal(err)
	}
	if !handled {
		t.Fatal("first delivery must be handled")
	}
	if calls != 1 {
		t.Fatalf("handler calls: %d, want 1", calls)
	}

	// повторная доставка того же ключа — обработчик не вызывается
	handled, err = in.Handle(ctx, "msg-1", pay)
	if err != nil {
		t.Fatalf("duplicate must not be an error: %v", err)
	}
	if handled {
		t.Fatal("duplicate must be skipped")
	}
	if calls != 1 {
		t.Fatalf("handler calls after duplicate: %d, want 1", calls)
	}

	// бизнес-эффект ровно один, ключ сохранён один раз
	if n, err := d.QueryOne[int64](ctx, `SELECT COUNT(*) FROM payments`); err != nil || n != 1 {
		t.Fatalf("payments: n=%d err=%v", n, err)
	}
	if n, err := d.QueryOne[int64](ctx, `SELECT COUNT(*) FROM flecta_inbox`); err != nil || n != 1 {
		t.Fatalf("inbox rows: n=%d err=%v", n, err)
	}

	// второй ключ обрабатывается независимо
	if handled, err := in.Handle(ctx, "msg-2", pay); err != nil || !handled {
		t.Fatalf("second key: handled=%v err=%v", handled, err)
	}

	// защита от некорректных аргументов
	if _, err := in.Handle(ctx, "", pay); err == nil {
		t.Fatal("empty key must fail")
	}
	if _, err := in.Handle(ctx, "msg-3", nil); err == nil {
		t.Fatal("nil handler must fail")
	}
	if _, err := inbox.New(d, "bad-name", nil); err == nil {
		t.Fatal("invalid table name must fail")
	}
}

// TestInboxHandlerErrorRollsBack: ошибка обработчика откатывает и эффект,
// и запись ключа, поэтому сообщение можно обработать повторно.
func TestInboxHandlerErrorRollsBack(t *testing.T) {
	ctx := context.Background()
	d := openDB(t)

	in, err := inbox.New(d, "flecta_inbox_rollback", discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	if err := in.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(ctx, `CREATE TABLE ledger(id INTEGER PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}

	boom := errors.New("handler failed")
	handled, err := in.Handle(ctx, "msg-2", func(ctx context.Context, tx *db.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO ledger(id) VALUES (1)`); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("want handler error, got %v", err)
	}
	if handled {
		t.Fatal("failed handler must not be reported as handled")
	}

	if n, err := d.QueryOne[int64](ctx, `SELECT COUNT(*) FROM ledger`); err != nil || n != 0 {
		t.Fatalf("ledger must be rolled back: n=%d err=%v", n, err)
	}
	if n, err := d.QueryOne[int64](ctx, `SELECT COUNT(*) FROM flecta_inbox_rollback`); err != nil || n != 0 {
		t.Fatalf("key must be rolled back: n=%d err=%v", n, err)
	}

	// ключ не зафиксирован — повторная обработка проходит
	retries := 0
	handled, err = in.Handle(ctx, "msg-2", func(ctx context.Context, tx *db.Tx) error {
		retries++
		_, err := tx.Exec(ctx, `INSERT INTO ledger(id) VALUES (1)`)
		return err
	})
	if err != nil || !handled {
		t.Fatalf("retry: handled=%v err=%v", handled, err)
	}
	if retries != 1 {
		t.Fatalf("retry calls: %d, want 1", retries)
	}
}

// TestInboxConcurrentSingleHandler: 10 конкурентных доставок одного ключа
// дают ровно один вызов обработчика.
func TestInboxConcurrentSingleHandler(t *testing.T) {
	ctx := context.Background()
	d := openDB(t)
	// SQLite-соединение одно, поэтому транзакции сериализуются и UNIQUE
	// срабатывает без busy-таймаутов.
	in, err := inbox.New(d, "", discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	if err := in.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	const goroutines = 10
	var (
		calls   atomic.Int64
		wg      sync.WaitGroup
		handled [goroutines]bool
		errs    [goroutines]error
		start   = make(chan struct{})
	)

	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			ok, err := in.Handle(ctx, "same-key", func(context.Context, *db.Tx) error {
				calls.Add(1)
				time.Sleep(2 * time.Millisecond) // расширяем окно гонки
				return nil
			})
			handled[i], errs[i] = ok, err
		}(i)
	}
	close(start)
	wg.Wait()

	for i := 0; i < goroutines; i++ {
		if errs[i] != nil {
			t.Fatalf("goroutine %d: %v", i, errs[i])
		}
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("handler calls: %d, want 1", got)
	}

	winners := 0
	for i := 0; i < goroutines; i++ {
		if handled[i] {
			winners++
		}
	}
	if winners != 1 {
		t.Fatalf("handled deliveries: %d, want 1", winners)
	}

	if n, err := d.QueryOne[int64](ctx, `SELECT COUNT(*) FROM flecta_inbox`); err != nil || n != 1 {
		t.Fatalf("inbox rows: n=%d err=%v", n, err)
	}
}
