package sqlite_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/baibeicha/flecta/broker"
	"github.com/baibeicha/flecta/db"
	"github.com/baibeicha/flecta/outbox"
)

const outboxTable = "flecta_outbox"

// outboxTestPublisher — publisher с переключаемой ошибкой и записью
// доставленных сообщений; потокобезопасен.
type outboxTestPublisher struct {
	mu   sync.Mutex
	fail bool
	msgs []broker.Message
}

func (p *outboxTestPublisher) Publish(_ context.Context, msgs ...broker.Message) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.fail {
		return errors.New("broker down")
	}
	p.msgs = append(p.msgs, msgs...)
	return nil
}

func (p *outboxTestPublisher) setFail(fail bool) {
	p.mu.Lock()
	p.fail = fail
	p.mu.Unlock()
}

func (p *outboxTestPublisher) messages() []broker.Message {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]broker.Message(nil), p.msgs...)
}

func (p *outboxTestPublisher) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.msgs)
}

// newOutboxV3 открывает изолированную in-memory базу, создаёт outbox, применяет
// опции и миграцию.
func newOutboxV3(t *testing.T, pub broker.Publisher, cfg outbox.Section, opts ...outbox.Option) (*db.DB, *outbox.Outbox) {
	t.Helper()
	if cfg.Table == "" {
		cfg.Table = outboxTable
	}
	d := openDB(t)
	o, err := outbox.New(d, pub, &cfg, nil, opts...)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	return d, o
}

func addOutboxMessages(t *testing.T, ctx context.Context, d *db.DB, o *outbox.Outbox, msgs ...broker.Message) {
	t.Helper()
	if err := d.Tx(ctx, func(tx *db.Tx) error { return o.Add(ctx, tx, msgs...) }); err != nil {
		t.Fatal(err)
	}
}

func lastOutboxID(t *testing.T, d *db.DB) int64 {
	t.Helper()
	id, err := d.QueryOne[int64](context.Background(), `SELECT id FROM flecta_outbox ORDER BY id DESC LIMIT 1`)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func forceOutboxDue(t *testing.T, d *db.DB, id int64) {
	t.Helper()
	if _, err := d.Exec(context.Background(),
		`UPDATE flecta_outbox SET next_attempt_at = :ts WHERE id = :id`,
		db.Named{"ts": time.Now().Add(-time.Minute), "id": id}); err != nil {
		t.Fatal(err)
	}
}

type outboxRowState struct {
	Attempts      int        `db:"attempts"`
	NextAttemptAt *time.Time `db:"next_attempt_at"`
	DeadLetterAt  *time.Time `db:"dead_letter_at"`
	PublishedAt   *time.Time `db:"published_at"`
	LastError     *string    `db:"last_error"`
}

func readOutboxRow(t *testing.T, d *db.DB, id int64) outboxRowState {
	t.Helper()
	row, err := d.QueryOne[outboxRowState](context.Background(),
		`SELECT attempts, next_attempt_at, dead_letter_at, published_at, last_error
		   FROM flecta_outbox WHERE id = :id`, db.Named{"id": id})
	if err != nil {
		t.Fatal(err)
	}
	return row
}

// seedDeadMessage доводит сообщение до DLQ: публикация падает, попытка
// исчерпывается, затем повторная публикация в DLQ проходит успешно.
func seedDeadMessage(t *testing.T, ctx context.Context, d *db.DB, o *outbox.Outbox, pub *outboxTestPublisher, m broker.Message) int64 {
	t.Helper()
	pub.setFail(true)
	addOutboxMessages(t, ctx, d, o, m)
	id := lastOutboxID(t, d)
	if n, err := o.RunOnce(ctx); err == nil || n != 0 {
		t.Fatalf("failed publish: n=%d err=%v", n, err)
	}
	forceOutboxDue(t, d, id)
	pub.setFail(false)
	if n, err := o.RunOnce(ctx); err != nil || n != 0 {
		t.Fatalf("move to DLQ: n=%d err=%v", n, err)
	}
	return id
}

// TestOutboxDeadLetter: max_attempts=1 и падающая публикация переводят
// сообщение в DLQ, а last_error сохраняет причину.
func TestOutboxDeadLetter(t *testing.T) {
	ctx := context.Background()
	pub := &outboxTestPublisher{}
	d, o := newOutboxV3(t, pub, outbox.Section{Table: outboxTable, Batch: 10, MaxAttempts: 1})

	addOutboxMessages(t, ctx, d, o, broker.Message{
		Topic:   "orders",
		Key:     "order-1",
		Headers: map[string]string{"trace": "abc"},
		Body:    []byte("payload"),
	})
	id := lastOutboxID(t, d)

	pub.setFail(true)
	if n, err := o.RunOnce(ctx); err == nil || n != 0 {
		t.Fatalf("failed publish: n=%d err=%v", n, err)
	}
	row := readOutboxRow(t, d, id)
	if row.Attempts != 1 || row.PublishedAt != nil || row.DeadLetterAt != nil {
		t.Fatalf("after failed publish: %+v", row)
	}
	if row.LastError == nil || !strings.Contains(*row.LastError, "broker down") {
		t.Fatalf("last_error after failed publish: %v", row.LastError)
	}

	forceOutboxDue(t, d, id)
	pub.setFail(false)
	if n, err := o.RunOnce(ctx); err != nil || n != 0 {
		t.Fatalf("move to DLQ: n=%d err=%v", n, err)
	}
	row = readOutboxRow(t, d, id)
	if row.DeadLetterAt == nil || row.PublishedAt != nil {
		t.Fatalf("after DLQ move: %+v", row)
	}

	msgs := pub.messages()
	if len(msgs) != 1 {
		t.Fatalf("published messages: %d, want 1 DLQ message", len(msgs))
	}
	dlq := msgs[0]
	if dlq.Topic != "orders"+outbox.DefaultDLQSuffix {
		t.Fatalf("DLQ topic: %q", dlq.Topic)
	}
	if got := dlq.Headers[broker.HeaderTopic]; got != "orders" {
		t.Fatalf("original topic header: %q", got)
	}
	if got := dlq.Headers[broker.HeaderErrorCode]; got != "outbox_max_attempts" {
		t.Fatalf("error code header: %q", got)
	}
	if string(dlq.Body) != "payload" {
		t.Fatalf("DLQ body: %q", dlq.Body)
	}
}

// TestOutboxStats: счётчики pending/ready/dead/published не пересекаются, а
// Oldest показывает возраст самой старой необработанной записи.
func TestOutboxStats(t *testing.T) {
	ctx := context.Background()
	pub := &outboxTestPublisher{}
	d, o := newOutboxV3(t, pub, outbox.Section{Table: outboxTable, Batch: 10, MaxAttempts: 1})

	// 1 dead
	seedDeadMessage(t, ctx, d, o, pub, broker.Message{Topic: "orders", Body: []byte("dead")})

	// 1 published (attempts становится 1 при max_attempts=1, но dead не считается)
	addOutboxMessages(t, ctx, d, o, broker.Message{Topic: "orders", Body: []byte("published")})
	if n, err := o.RunOnce(ctx); err != nil || n != 1 {
		t.Fatalf("publish: n=%d err=%v", n, err)
	}

	// 1 pending, ещё не готовое: created_at в прошлом, next_attempt_at в будущем
	addOutboxMessages(t, ctx, d, o, broker.Message{Topic: "orders", Body: []byte("waiting")})
	waitingID := lastOutboxID(t, d)
	if _, err := d.Exec(ctx,
		`UPDATE flecta_outbox SET created_at = :created, next_attempt_at = :next WHERE id = :id`,
		db.Named{"created": time.Now().Add(-2 * time.Hour), "next": time.Now().Add(time.Hour), "id": waitingID}); err != nil {
		t.Fatal(err)
	}

	// 1 pending, готовое к публикации
	addOutboxMessages(t, ctx, d, o, broker.Message{Topic: "orders", Body: []byte("ready")})

	stats, err := o.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Pending != 2 || stats.Ready != 1 || stats.Dead != 1 || stats.Published != 1 {
		t.Fatalf("stats: %+v, want pending=2 ready=1 dead=1 published=1", stats)
	}
	if stats.Oldest < time.Hour {
		t.Fatalf("oldest: %v, want about 2h", stats.Oldest)
	}
	total, err := d.QueryOne[int64](ctx, `SELECT COUNT(*) FROM flecta_outbox`)
	if err != nil {
		t.Fatal(err)
	}
	// Ready — подмножество Pending, поэтому в сумму входит только Pending.
	if got := stats.Pending + stats.Dead + stats.Published; got != total {
		t.Fatalf("categories do not cover rows: pending+dead+published=%d, rows=%d", got, total)
	}

	// публикуется только готовое сообщение
	if n, err := o.RunOnce(ctx); err != nil || n != 1 {
		t.Fatalf("publish ready: n=%d err=%v", n, err)
	}
	stats, err = o.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Pending != 1 || stats.Ready != 0 || stats.Dead != 1 || stats.Published != 2 {
		t.Fatalf("stats after ready publish: %+v", stats)
	}

	// после публикации отложенного очереди нет и Oldest обнуляется
	forceOutboxDue(t, d, waitingID)
	if n, err := o.RunOnce(ctx); err != nil || n != 1 {
		t.Fatalf("publish waiting: n=%d err=%v", n, err)
	}
	stats, err = o.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Pending != 0 || stats.Ready != 0 || stats.Dead != 1 || stats.Published != 3 {
		t.Fatalf("final stats: %+v", stats)
	}
	if stats.Oldest != 0 {
		t.Fatalf("oldest for empty pending: %v", stats.Oldest)
	}
}

// TestOutboxListDead: список DLQ отдаёт поля сообщения, уважает limit и
// сортировку по id.
func TestOutboxListDead(t *testing.T) {
	ctx := context.Background()
	pub := &outboxTestPublisher{}
	d, o := newOutboxV3(t, pub, outbox.Section{Table: outboxTable, Batch: 10, MaxAttempts: 1})

	firstID := seedDeadMessage(t, ctx, d, o, pub, broker.Message{
		Topic:   "orders",
		Key:     "a",
		Headers: map[string]string{"trace": "one"},
		Body:    []byte("first"),
	})
	secondID := seedDeadMessage(t, ctx, d, o, pub, broker.Message{
		Topic:   "payments",
		Key:     "b",
		Headers: map[string]string{"trace": "two"},
		Body:    []byte("second"),
	})

	if _, err := o.ListDead(ctx, 0); err == nil {
		t.Fatal("non-positive limit must fail")
	}

	limited, err := o.ListDead(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(limited) != 1 || limited[0].ID != firstID {
		t.Fatalf("limited list: %+v", limited)
	}

	all, err := o.ListDead(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 {
		t.Fatalf("dead messages: %d, want 2", len(all))
	}
	if all[0].ID != firstID || all[1].ID != secondID {
		t.Fatalf("order: ids %d, %d; want %d, %d", all[0].ID, all[1].ID, firstID, secondID)
	}
	m := all[0]
	if m.Topic != "orders" || m.Key != "a" || string(m.Body) != "first" {
		t.Fatalf("dead message: %+v", m)
	}
	if m.Attempts != 1 {
		t.Fatalf("attempts: %d, want 1", m.Attempts)
	}
	if m.Headers["trace"] != "one" {
		t.Fatalf("headers: %v", m.Headers)
	}
	if m.CreatedAt.IsZero() {
		t.Fatal("created_at must be set")
	}
	if !strings.Contains(m.LastError, "broker down") {
		t.Fatalf("last error: %q", m.LastError)
	}
}

// TestOutboxReplayDead: ReplayDead сбрасывает попытки и DLQ-отметку, после чего
// RunOnce публикует сообщение повторно.
func TestOutboxReplayDead(t *testing.T) {
	ctx := context.Background()
	pub := &outboxTestPublisher{}
	d, o := newOutboxV3(t, pub, outbox.Section{Table: outboxTable, Batch: 10, MaxAttempts: 1})

	id := seedDeadMessage(t, ctx, d, o, pub, broker.Message{
		Topic: "orders",
		Key:   "k",
		Body:  []byte("payload"),
	})

	if n, err := o.ReplayDead(ctx, 0); err == nil || n != 0 {
		t.Fatalf("non-positive limit: n=%d err=%v", n, err)
	}
	if n, err := o.ReplayDead(ctx, 10); err != nil || n != 1 {
		t.Fatalf("replay: n=%d err=%v", n, err)
	}

	row := readOutboxRow(t, d, id)
	// next_attempt_at NOT NULL, поэтому replay ставит created_at — для выборки
	// (COALESCE) это эквивалентно NULL.
	if row.Attempts != 0 || row.NextAttemptAt == nil || row.NextAttemptAt.After(time.Now()) ||
		row.DeadLetterAt != nil || row.PublishedAt != nil || row.LastError != nil {
		t.Fatalf("row after replay: %+v", row)
	}
	if dead, err := o.ListDead(ctx, 10); err != nil || len(dead) != 0 {
		t.Fatalf("dead after replay: %d, err=%v", len(dead), err)
	}
	stats, err := o.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Pending != 1 || stats.Ready != 1 || stats.Dead != 0 || stats.Published != 0 {
		t.Fatalf("stats after replay: %+v", stats)
	}

	// повторный replay идемпотентен
	if n, err := o.ReplayDead(ctx, 10); err != nil || n != 0 {
		t.Fatalf("second replay: n=%d err=%v", n, err)
	}

	if n, err := o.RunOnce(ctx); err != nil || n != 1 {
		t.Fatalf("republish: n=%d err=%v", n, err)
	}
	stats, err = o.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Published != 1 || stats.Pending != 0 || stats.Dead != 0 {
		t.Fatalf("stats after republish: %+v", stats)
	}

	msgs := pub.messages()
	if len(msgs) != 2 {
		t.Fatalf("published messages: %d, want DLQ + republished", len(msgs))
	}
	last := msgs[len(msgs)-1]
	if last.Topic != "orders" || last.Key != "k" || string(last.Body) != "payload" {
		t.Fatalf("republished message: %+v", last)
	}
}

// TestOutboxPurgeDead: PurgeDead удаляет только dead-letter-строки старше
// before; опубликованные и живые сообщения остаются.
func TestOutboxPurgeDead(t *testing.T) {
	ctx := context.Background()
	pub := &outboxTestPublisher{}
	d, o := newOutboxV3(t, pub, outbox.Section{Table: outboxTable, Batch: 10, MaxAttempts: 1})

	seedDeadMessage(t, ctx, d, o, pub, broker.Message{Topic: "orders", Body: []byte("dead")})

	addOutboxMessages(t, ctx, d, o, broker.Message{Topic: "orders", Body: []byte("published")})
	if n, err := o.RunOnce(ctx); err != nil || n != 1 {
		t.Fatalf("publish: n=%d err=%v", n, err)
	}

	addOutboxMessages(t, ctx, d, o, broker.Message{Topic: "orders", Body: []byte("later")})
	laterID := lastOutboxID(t, d)
	if _, err := d.Exec(ctx,
		`UPDATE flecta_outbox SET next_attempt_at = :next WHERE id = :id`,
		db.Named{"next": time.Now().Add(time.Hour), "id": laterID}); err != nil {
		t.Fatal(err)
	}

	if n, err := o.PurgeDead(ctx, time.Now().Add(-time.Hour)); err != nil || n != 0 {
		t.Fatalf("purge with past before: n=%d err=%v", n, err)
	}
	if n, err := o.PurgeDead(ctx, time.Now().Add(time.Hour)); err != nil || n != 1 {
		t.Fatalf("purge dead: n=%d err=%v", n, err)
	}

	total, err := d.QueryOne[int64](ctx, `SELECT COUNT(*) FROM flecta_outbox`)
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 {
		t.Fatalf("rows after purge dead: %d, want 2", total)
	}
	published, err := d.QueryOne[int64](ctx, `SELECT COUNT(*) FROM flecta_outbox WHERE published_at IS NOT NULL`)
	if err != nil {
		t.Fatal(err)
	}
	if published != 1 {
		t.Fatalf("published after purge dead: %d, want 1", published)
	}
	if dead, err := o.ListDead(ctx, 10); err != nil || len(dead) != 0 {
		t.Fatalf("dead after purge: %d, err=%v", len(dead), err)
	}
	row := readOutboxRow(t, d, laterID)
	if row.PublishedAt != nil || row.DeadLetterAt != nil {
		t.Fatalf("pending row touched by purge dead: %+v", row)
	}

	// повторный purge идемпотентен
	if n, err := o.PurgeDead(ctx, time.Now().Add(time.Hour)); err != nil || n != 0 {
		t.Fatalf("second purge dead: n=%d err=%v", n, err)
	}
}

// TestOutboxShard: два инстанса с разными shard делят строки по id % total и
// вместе публикуют каждое сообщение ровно один раз.
func TestOutboxShard(t *testing.T) {
	ctx := context.Background()
	d := openDB(t)
	pub0 := &outboxTestPublisher{}
	pub1 := &outboxTestPublisher{}
	cfg := outbox.Section{Table: outboxTable, Batch: 100}

	o0, err := outbox.New(d, pub0, &cfg, nil, outbox.WithShard(0, 2))
	if err != nil {
		t.Fatal(err)
	}
	o1, err := outbox.New(d, pub1, &cfg, nil, outbox.WithShard(1, 2))
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range []*outbox.Outbox{o0, o1} {
		if err := o.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
	}

	const messages = 8
	msgs := make([]broker.Message, 0, messages)
	for i := 0; i < messages; i++ {
		msgs = append(msgs, broker.Message{
			Topic: "orders",
			Key:   fmt.Sprintf("key-%d", i),
			Body:  []byte(fmt.Sprintf("msg-%d", i)),
		})
	}
	addOutboxMessages(t, ctx, d, o0, msgs...)

	// id каждой строки нужен, чтобы проверить, что шард забрал свои строки.
	type rowRef struct {
		ID   int64  `db:"id"`
		Body []byte `db:"body"`
	}
	refs, err := d.Query[rowRef](ctx, `SELECT id, body FROM flecta_outbox`)
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != messages {
		t.Fatalf("rows: %d, want %d", len(refs), messages)
	}
	idByBody := make(map[string]int64, len(refs))
	for _, r := range refs {
		idByBody[string(r.Body)] = r.ID
	}

	var (
		wg     sync.WaitGroup
		counts [2]int
		errs   [2]error
		start  = make(chan struct{})
	)
	for i, o := range []*outbox.Outbox{o0, o1} {
		wg.Add(1)
		go func(i int, o *outbox.Outbox) {
			defer wg.Done()
			<-start
			counts[i], errs[i] = o.RunOnce(ctx)
		}(i, o)
	}
	close(start)
	wg.Wait()

	for i := range errs {
		if errs[i] != nil {
			t.Fatalf("shard %d: %v", i, errs[i])
		}
	}
	if counts[0]+counts[1] != messages {
		t.Fatalf("published by shards: %d+%d, want %d", counts[0], counts[1], messages)
	}
	if counts[0] == 0 || counts[1] == 0 {
		t.Fatalf("both shards must work: %d+%d", counts[0], counts[1])
	}

	checkShard := func(name string, pub *outboxTestPublisher, want int64) {
		t.Helper()
		got := pub.messages()
		if len(got) != counts[want] {
			t.Fatalf("%s published: %d, want %d", name, len(got), counts[want])
		}
		for _, m := range got {
			id, ok := idByBody[string(m.Body)]
			if !ok {
				t.Fatalf("%s: unknown body %q", name, m.Body)
			}
			if id%2 != want {
				t.Fatalf("%s published id=%d (id%%2=%d), want %d", name, id, id%2, want)
			}
		}
	}
	checkShard("shard 0", pub0, 0)
	checkShard("shard 1", pub1, 1)

	seen := make(map[string]int, messages)
	for _, m := range append(pub0.messages(), pub1.messages()...) {
		seen[string(m.Body)]++
	}
	if len(seen) != messages {
		t.Fatalf("unique messages: %d, want %d", len(seen), messages)
	}
	for body, n := range seen {
		if n != 1 {
			t.Fatalf("message %q published %d times", body, n)
		}
	}

	// повторный проход обоих инстансов ничего не публикует
	for i, o := range []*outbox.Outbox{o0, o1} {
		if n, err := o.RunOnce(ctx); err != nil || n != 0 {
			t.Fatalf("second pass shard %d: n=%d err=%v", i, n, err)
		}
	}

	stats, err := o0.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Published != messages || stats.Pending != 0 || stats.Ready != 0 || stats.Dead != 0 {
		t.Fatalf("stats after sharded publish: %+v", stats)
	}
}

// TestOutboxWithShardValidation: некорректные index/total отклоняются, total=1
// означает отсутствие фильтра.
func TestOutboxWithShardValidation(t *testing.T) {
	ctx := context.Background()
	d := openDB(t)
	pub := &outboxTestPublisher{}
	cfg := outbox.Section{Table: outboxTable, Batch: 10}

	cases := []struct {
		name  string
		index int
		total int
	}{
		{"negative index", -1, 2},
		{"index equals total", 2, 2},
		{"index above total", 3, 2},
		{"zero total", 0, 0},
		{"negative total", 0, -1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := outbox.New(d, pub, &cfg, nil, outbox.WithShard(tc.index, tc.total)); err == nil {
				t.Fatalf("WithShard(%d, %d) must fail", tc.index, tc.total)
			}
		})
	}

	o, err := outbox.New(d, pub, &cfg, nil, outbox.WithShard(0, 1))
	if err != nil {
		t.Fatal(err)
	}
	if err := o.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	addOutboxMessages(t, ctx, d, o,
		broker.Message{Topic: "orders", Body: []byte("a")},
		broker.Message{Topic: "orders", Body: []byte("b")},
		broker.Message{Topic: "orders", Body: []byte("c")})
	if n, err := o.RunOnce(ctx); err != nil || n != 3 {
		t.Fatalf("total=1 must not filter: n=%d err=%v", n, err)
	}
}
