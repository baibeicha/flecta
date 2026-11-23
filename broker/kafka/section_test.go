package kafka

import (
	"context"
	"crypto/tls"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/broker"
	"github.com/twmb/franz-go/pkg/kgo"
)

// noBroker — адрес, до которого тест не должен доходить: New не подключается,
// а операции после Close или с некорректным аргументом возвращаются раньше.
const noBroker = "127.0.0.1:19092"

func TestSectionDefaults(t *testing.T) {
	b, err := New(&Section{AllowPlaintext: true, Brokers: []string{noBroker}})
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	defer func() { _ = b.Close(context.Background()) }()

	want := Section{
		Brokers:        []string{noBroker},
		ClientID:       DefaultClientID,
		Group:          DefaultGroup,
		DLQSuffix:      DefaultDLQSuffix,
		RetrySuffix:    DefaultRetrySuffix,
		Retries:        DefaultRetries,
		RetryDelay:     DefaultRetryDelay,
		AllowPlaintext: true,
	}
	if !reflect.DeepEqual(b.cfg, want) {
		t.Fatalf("cfg = %+v, want %+v", b.cfg, want)
	}
}

func TestSectionKeepsExplicitValues(t *testing.T) {
	cfg := &Section{
		Brokers:        []string{"a:9092", "b:9092"},
		ClientID:       "client",
		Group:          "group",
		DLQSuffix:      "-dead",
		RetrySuffix:    "-again",
		Retries:        7,
		RetryDelay:     3 * time.Second,
		AllowPlaintext: true,
	}
	b, err := New(cfg)
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	defer func() { _ = b.Close(context.Background()) }()

	if !reflect.DeepEqual(b.cfg, *cfg) {
		t.Fatalf("cfg = %+v, want %+v", b.cfg, *cfg)
	}
	// Исходная секция не мутируется.
	if cfg.ClientID != "client" || cfg.Retries != 7 {
		t.Fatalf("секция изменена: %+v", cfg)
	}
}

func TestNewErrors(t *testing.T) {
	if _, err := New(nil); err == nil {
		t.Fatal("nil config прошёл без ошибки")
	}
	if _, err := New(&Section{}); err == nil {
		t.Fatal("пустой список брокеров прошёл без ошибки")
	}
	if _, err := New(&Section{AllowPlaintext: true, Brokers: []string{noBroker, ""}}); err == nil {
		t.Fatal("пустой адрес брокера прошёл без ошибки")
	}
}

func TestNewOptions(t *testing.T) {
	b, err := New(&Section{AllowPlaintext: true, Brokers: []string{noBroker}},
		WithTLS(&tls.Config{MinVersion: tls.VersionTLS13}),
		nil,
		WithSASL("user", "pass"),
		WithTLS(nil),
	)
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	defer func() { _ = b.Close(context.Background()) }()

	if got := len(b.dialOpts); got != 2 {
		t.Fatalf("dialOpts = %d, want 2", got)
	}
}

// TestPublishValidation проверяет, что партия с пустым топиком отклоняется
// целиком до обращения к кластеру.
func TestPublishValidation(t *testing.T) {
	b, err := New(&Section{AllowPlaintext: true, Brokers: []string{noBroker}})
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	defer func() { _ = b.Close(context.Background()) }()

	if err := b.Publish(context.Background()); err != nil {
		t.Fatalf("пустая партия: %v", err)
	}
	err = b.Publish(context.Background(),
		broker.Message{Topic: "orders", Body: []byte("ok")},
		broker.Message{Body: []byte("без топика")},
	)
	if err == nil {
		t.Fatal("сообщение без топика прошло без ошибки")
	}
}

func TestSubOptions(t *testing.T) {
	b := &Broker{cfg: Section{Retries: 5, RetryDelay: 2 * time.Second}}

	o := b.subOptions(nil)
	if o.MaxRetries != 5 {
		t.Fatalf("MaxRetries = %d, want 5 (из секции)", o.MaxRetries)
	}
	if o.RetryDelay != 2*time.Second {
		t.Fatalf("RetryDelay = %v, want 2s (из секции)", o.RetryDelay)
	}
	if o.Workers != 1 {
		t.Fatalf("Workers = %d, want 1", o.Workers)
	}

	o = b.subOptions([]broker.SubOption{
		broker.MaxRetries(0),
		broker.RetryDelay(10 * time.Millisecond),
		broker.Workers(4),
	})
	if o.MaxRetries != 0 {
		t.Fatalf("MaxRetries = %d, want 0 (явная опция)", o.MaxRetries)
	}
	if o.RetryDelay != 10*time.Millisecond {
		t.Fatalf("RetryDelay = %v, want 10ms (явная опция)", o.RetryDelay)
	}
	if o.Workers != 4 {
		t.Fatalf("Workers = %d, want 4", o.Workers)
	}
}

func TestPolicy(t *testing.T) {
	b := &Broker{cfg: Section{RetrySuffix: ".retry", DLQSuffix: ".dlq"}}

	p := b.policy("orders", broker.SubOptions{MaxRetries: 4, RetryDelay: time.Second})
	if p.topic != "orders" || p.retryTopic != "orders.retry" || p.dlqTopic != "orders.dlq" {
		t.Fatalf("policy = %+v", p)
	}
	if p.retries != 4 || p.delay != time.Second {
		t.Fatalf("policy = %+v", p)
	}

	p = b.policy("orders", broker.SubOptions{MaxRetries: 1, DLQTopic: "dead"})
	if p.dlqTopic != "dead" {
		t.Fatalf("dlqTopic = %q, want %q", p.dlqTopic, "dead")
	}

	// DLQ-топик не получает DLQ: каскад <topic>.dlq.dlq запрещён, явный
	// WithDLQ запрет не перекрывает.
	for _, custom := range []string{"", "dead.orders"} {
		p = b.policy("orders.dlq", broker.SubOptions{MaxRetries: 1, DLQTopic: custom})
		if p.dlqTopic != "" {
			t.Fatalf("policy(DLQ topic, custom=%q).dlqTopic = %q, want пусто", custom, p.dlqTopic)
		}
		if p.retryTopic != "orders.dlq.retry" {
			t.Fatalf("retryTopic = %q, want orders.dlq.retry", p.retryTopic)
		}
	}
}

func TestHasDLQSuffix(t *testing.T) {
	tests := []struct {
		topic  string
		suffix string
		want   bool
	}{
		{"orders", ".dlq", false},
		{"orders.dlq", ".dlq", true},
		{"orders.dlq.dlq", ".dlq", true},
		{"orders.dlq", "", false},
	}
	for _, tt := range tests {
		if got := hasDLQSuffix(tt.topic, tt.suffix); got != tt.want {
			t.Errorf("hasDLQSuffix(%q, %q) = %v, want %v", tt.topic, tt.suffix, got, tt.want)
		}
	}
}

func TestRecordConversion(t *testing.T) {
	m := broker.Message{
		Topic:   "orders.retry",
		Key:     "42",
		Body:    []byte("payload"),
		Headers: map[string]string{"b": "2", "a": "1"},
		Attempt: 2,
	}
	r := toRecord(m)
	if r.Topic != m.Topic || string(r.Key) != m.Key || string(r.Value) != string(m.Body) {
		t.Fatalf("record = %+v", r)
	}
	// Заголовки сортируются, flecta-attempt проставляется из Attempt.
	wantHeaders := []kgo.RecordHeader{
		{Key: "a", Value: []byte("1")},
		{Key: "b", Value: []byte("2")},
		{Key: broker.HeaderAttempt, Value: []byte("2")},
	}
	if !reflect.DeepEqual(r.Headers, wantHeaders) {
		t.Fatalf("headers = %+v, want %+v", r.Headers, wantHeaders)
	}

	// Заголовок попытки доверяется только из retry-топика подписки.
	back := fromRecord(r, "orders.retry", 3)
	if back.Topic != m.Topic || back.Key != m.Key || string(back.Body) != string(m.Body) {
		t.Fatalf("message = %+v", back)
	}
	if back.Attempt != 2 {
		t.Fatalf("Attempt = %d, want 2", back.Attempt)
	}
	if back.Headers["a"] != "1" || back.Headers["b"] != "2" {
		t.Fatalf("headers = %+v", back.Headers)
	}
	if back.Headers[broker.HeaderAttempt] != "2" {
		t.Fatalf("%s = %q, want 2", broker.HeaderAttempt, back.Headers[broker.HeaderAttempt])
	}

	// Явно заданный заголовок попытки не перетирается.
	withHeader := toRecord(broker.Message{Topic: "orders", Attempt: 5, Headers: map[string]string{broker.HeaderAttempt: "1"}})
	if got := headerValue(withHeader, broker.HeaderAttempt); got != "1" {
		t.Fatalf("%s = %q, want %q", broker.HeaderAttempt, got, "1")
	}

	// Пустое сообщение даёт запись без ключа и заголовков.
	empty := toRecord(broker.Message{Topic: "orders"})
	if len(empty.Headers) != 0 || len(empty.Key) != 0 {
		t.Fatalf("empty record = %+v", empty)
	}
	if fromRecord(empty, "", 0).Headers != nil {
		t.Fatal("headers пустой записи должны быть nil")
	}
}

func TestFromRecordAttemptTrust(t *testing.T) {
	rec := func(topic, attempt string) *kgo.Record {
		headers := []kgo.RecordHeader{{Key: "x", Value: []byte("1")}}
		if attempt != "" {
			headers = append(headers, kgo.RecordHeader{Key: broker.HeaderAttempt, Value: []byte(attempt)})
		}
		return &kgo.Record{Topic: topic, Headers: headers}
	}

	tests := []struct {
		name       string
		record     *kgo.Record
		retryTopic string
		max        int
		want       int
		wantHeader string
	}{
		{
			name:       "main topic: header ignored",
			record:     rec("orders", "99"),
			retryTopic: "orders.retry",
			max:        3,
			want:       0,
			wantHeader: "99", // заголовок остаётся видимым, но не влияет на политику
		},
		{
			name:       "retry topic: header trusted",
			record:     rec("orders.retry", "2"),
			retryTopic: "orders.retry",
			max:        3,
			want:       2,
			wantHeader: "2",
		},
		{
			name:       "retry topic: above max ignored",
			record:     rec("orders.retry", "99"),
			retryTopic: "orders.retry",
			max:        3,
			want:       0,
			wantHeader: "99",
		},
		{
			name:       "retry topic: garbage ignored",
			record:     rec("orders.retry", "many"),
			retryTopic: "orders.retry",
			max:        3,
			want:       0,
			wantHeader: "many",
		},
		{
			name:       "empty retry topic: header ignored",
			record:     rec("orders", "2"),
			retryTopic: "",
			max:        3,
			want:       0,
			wantHeader: "2",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := fromRecord(tt.record, tt.retryTopic, tt.max)
			if m.Attempt != tt.want {
				t.Fatalf("Attempt = %d, want %d", m.Attempt, tt.want)
			}
			if got := m.Headers[broker.HeaderAttempt]; got != tt.wantHeader {
				t.Fatalf("%s = %q, want %q", broker.HeaderAttempt, got, tt.wantHeader)
			}
			if m.Headers["x"] != "1" {
				t.Fatalf("посторонний заголовок потерян: %+v", m.Headers)
			}
		})
	}
}

func headerValue(r *kgo.Record, key string) string {
	for _, h := range r.Headers {
		if h.Key == key {
			return string(h.Value)
		}
	}
	return ""
}

// TestEnableIdempotent проверяет, что Enable регистрирует компоненты один раз
// и что брокер собирается из секции flecta.kafka.
func TestEnableIdempotent(t *testing.T) {
	// Тест живёт в глобальном реестре flecta, поэтому возвращает его и
	// страж Enable в исходное состояние: иначе повторный запуск (-count=2)
	// не зарегистрирует компоненты заново.
	reset := func() {
		flecta.ResetRegistry()
		enableOnce = sync.Once{}
	}
	reset()
	t.Cleanup(reset)

	Enable()
	Enable() // повторная регистрация дала бы дубликат при Build

	path := filepath.Join(t.TempDir(), "config.json")
	cfg := `{"flecta":{"kafka":{"brokers":["` + noBroker + `"],"allow_plaintext":true}}}`
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	app := flecta.New(flecta.WithConfig(path))
	ctx := context.Background()
	if err := app.Build(ctx); err != nil {
		t.Fatalf("build: %v", err)
	}

	kb, err := app.Container().Resolve[*Broker]()
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if !reflect.DeepEqual(kb.cfg.Brokers, []string{noBroker}) {
		t.Fatalf("brokers = %v", kb.cfg.Brokers)
	}
	// Значения из тегов default проставил config.Loader.
	if kb.cfg.ClientID != DefaultClientID || kb.cfg.Group != DefaultGroup {
		t.Fatalf("cfg = %+v", kb.cfg)
	}
	if kb.cfg.Retries != DefaultRetries || kb.cfg.RetryDelay != DefaultRetryDelay {
		t.Fatalf("cfg = %+v", kb.cfg)
	}

	if err := app.Close(ctx); err != nil {
		t.Fatalf("close: %v", err)
	}
	// app.Close вызвал Shutdown брокера; повторный Close идемпотентен.
	if err := kb.Close(ctx); err != nil {
		t.Fatalf("close broker: %v", err)
	}
}
