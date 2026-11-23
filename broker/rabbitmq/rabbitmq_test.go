package rabbitmq

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/broker"
	"github.com/baibeicha/flecta/config"

	amqp "github.com/rabbitmq/amqp091-go"
)

// ─── unit-тесты (без сети) ───────────────────────────────────────────────

func TestEnableIdempotent(t *testing.T) {
	// Повторные вызовы не должны паниковать или регистрировать секцию дважды.
	Enable()
	Enable()
	Enable()
}

func TestEnableRegistersComponent(t *testing.T) {
	Enable()

	// Схема заведомо не AMQP: сборка обязана упасть на разборе URL, а не на
	// резолве секции, — так проверяется вся регистрация из Enable.
	app := flecta.New(flecta.Set("flecta.rabbitmq.url", "http://127.0.0.1:5672"))
	err := app.Build(t.Context())
	if err == nil {
		t.Fatal("invalid URL must fail the build")
	}
	if !strings.Contains(err.Error(), "broker/rabbitmq:") {
		t.Fatalf("want broker/rabbitmq error, got %v", err)
	}
	t.Logf("expected failure: %v", err)
}

func TestSectionDefaultsMatchTags(t *testing.T) {
	// Теги default и константы Default* должны означать одно и то же:
	// config.Loader берёт первые, normalizeSection — вторые.
	def := normalizeSection(&Section{})
	v := reflect.ValueOf(def)
	for i := 0; i < v.NumField(); i++ {
		field := v.Type().Field(i)
		if _, ok := field.Tag.Lookup("json"); !ok {
			t.Fatalf("%s: нет тега json", field.Name)
		}
		tag, ok := field.Tag.Lookup("default")
		if !ok {
			// Единственное поле без default — url: адрес обязателен, и
			// подставлять guest/guest@localhost нельзя (C-03).
			if field.Name != "URL" {
				t.Fatalf("%s: нет тега default", field.Name)
			}
			if !v.Field(i).IsZero() {
				t.Errorf("%s: без тега default ожидался нуль, получено %v", field.Name, v.Field(i))
			}
			continue
		}
		if got := fmt.Sprint(v.Field(i).Interface()); got != tag {
			t.Errorf("%s: тег default %q, значение по умолчанию %q", field.Name, tag, got)
		}
	}
	if !def.URL.IsZero() {
		t.Errorf("URL по умолчанию = %q, want пусто", def.URL.Reveal())
	}
	if def.AllowInsecure {
		t.Error("AllowInsecure по умолчанию должен быть false")
	}
}

func TestNormalizeSection(t *testing.T) {
	want := Section{
		Exchange:     DefaultExchange,
		ExchangeType: DefaultExchangeType,
		QueuePrefix:  DefaultQueuePrefix,
		DLQSuffix:    DefaultDLQSuffix,
		Retries:      DefaultRetries,
		RetryDelay:   DefaultRetryDelay,
		Prefetch:     DefaultPrefetch,
	}
	if got := normalizeSection(&Section{}); got != want {
		t.Fatalf("defaults = %+v, want %+v", got, want)
	}
	if got := normalizeSection(&Section{}).URL; !got.IsZero() {
		t.Fatalf("normalizeSection подставил url %q: адрес обязан задаваться явно", got.Reveal())
	}

	custom := Section{
		URL:          "amqp://rabbit:5672/",
		Exchange:     "app",
		ExchangeType: "direct",
		QueuePrefix:  "app.",
		DLQSuffix:    "_dead",
		Retries:      7,
		RetryDelay:   250 * time.Millisecond,
		Prefetch:     4,
	}
	if got := normalizeSection(&custom); got != custom {
		t.Fatalf("custom = %+v, want %+v", got, custom)
	}

	// Отрицательные значения — ошибка конфигурации, а не повод подставить
	// значение по умолчанию: их ловит validate.
	negative := normalizeSection(&Section{Retries: -1, RetryDelay: -time.Second, Prefetch: -2})
	if negative.Retries != -1 || negative.RetryDelay != -time.Second || negative.Prefetch != -2 {
		t.Fatalf("negative values must be preserved, got %+v", negative)
	}
}

func TestValidateSection(t *testing.T) {
	const loopback = "amqp://guest:guest@localhost:5672/"
	tests := []struct {
		name string
		cfg  Section
		want string
	}{
		{
			name: "unknown exchange type",
			cfg:  Section{URL: loopback, ExchangeType: "banana"},
			want: "unknown exchange type",
		},
		{
			name: "empty url",
			cfg:  Section{URL: "   ", ExchangeType: "topic"},
			want: "empty url",
		},
		{
			name: "unsupported scheme",
			cfg:  Section{URL: "http://user:s3cret@127.0.0.1:5672", ExchangeType: "topic"},
			want: "unsupported url scheme",
		},
		{
			name: "plaintext outside loopback",
			cfg:  Section{URL: "amqp://user:s3cret@rabbit:5672/", ExchangeType: "topic"},
			want: "amqps://",
		},
		{
			name: "negative retries",
			cfg:  Section{URL: loopback, ExchangeType: "topic", Retries: -1},
			want: "negative retries",
		},
		{
			name: "negative retry delay",
			cfg:  Section{URL: loopback, ExchangeType: "topic", RetryDelay: -time.Second},
			want: "negative retry delay",
		},
		{
			name: "negative prefetch",
			cfg:  Section{URL: loopback, ExchangeType: "topic", Prefetch: -1},
			want: "negative prefetch",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.cfg.validate()
			if err == nil {
				t.Fatal("invalid section must fail")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("want %q, got %v", tt.want, err)
			}
		})
	}

	if err := normalizeSection(&Section{URL: loopback}).validate(); err != nil {
		t.Fatalf("normalized section must be valid: %v", err)
	}
	for _, kind := range []string{"direct", "fanout", "topic", "headers"} {
		cfg := normalizeSection(&Section{URL: loopback, ExchangeType: kind})
		if err := cfg.validate(); err != nil {
			t.Fatalf("exchange type %q must be valid: %v", kind, err)
		}
	}
}

func TestValidateURLSecurity(t *testing.T) {
	tests := []struct {
		name     string
		url      string
		insecure bool
		wantErr  bool
	}{
		{name: "amqps remote", url: "amqps://user:s3cret@rabbit:5671/"},
		{name: "amqp localhost", url: "amqp://guest:guest@localhost:5672/"},
		{name: "amqp ipv4 loopback", url: "amqp://guest:guest@127.0.0.1:5672/"},
		{name: "amqp ipv6 loopback", url: "amqp://guest:guest@[::1]:5672/"},
		{name: "amqp remote denied", url: "amqp://user:s3cret@rabbit:5672/", wantErr: true},
		{name: "amqp remote allowed by flag", url: "amqp://user:s3cret@rabbit:5672/", insecure: true},
		{name: "empty host is not loopback", url: "amqp:///vhost", wantErr: true},
		{name: "custom scheme denied", url: "amqp+ssl://rabbit:5671/", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := normalizeSection(&Section{URL: config.Secret(tt.url), AllowInsecure: tt.insecure})
			err := cfg.validate()
			if tt.wantErr && err == nil {
				t.Fatalf("%q: expected error", tt.url)
			}
			if !tt.wantErr && err != nil {
				t.Fatalf("%q: unexpected error: %v", tt.url, err)
			}
			if err != nil && strings.Contains(err.Error(), "s3cret") {
				t.Fatalf("password must be redacted: %v", err)
			}
		})
	}
}

func TestNewNilConfig(t *testing.T) {
	_, err := New(nil)
	if err == nil {
		t.Fatal("nil config must fail")
	}
	if !strings.Contains(err.Error(), "nil config") {
		t.Fatalf("want nil config error, got %v", err)
	}
}

func TestNewRequiresURL(t *testing.T) {
	// Пустой url — ошибка старта, а не молчаливое подключение гостевыми
	// кредами: так приложение не уйдёт в plaintext по недосмотру.
	_, err := New(&Section{})
	if err == nil {
		t.Fatal("empty url must fail")
	}
	if !strings.Contains(err.Error(), "empty url") {
		t.Fatalf("want empty url error, got %v", err)
	}
	if strings.Contains(err.Error(), "guest:guest") {
		t.Fatalf("error must not suggest guest credentials: %v", err)
	}
}

func TestNewConfigErrors(t *testing.T) {
	// Все ошибки конфигурации возвращаются до соединения: сеть не нужна.
	const loopback = "amqp://guest:guest@localhost:5672/"
	tests := []struct {
		name string
		cfg  *Section
		want string
	}{
		{
			name: "unknown exchange type",
			cfg:  &Section{URL: loopback, ExchangeType: "headers-typo"},
			want: "unknown exchange type",
		},
		{
			name: "negative retries",
			cfg:  &Section{URL: loopback, Retries: -3},
			want: "negative retries",
		},
		{
			name: "negative prefetch",
			cfg:  &Section{URL: loopback, Prefetch: -1},
			want: "negative prefetch",
		},
		{
			name: "plaintext remote",
			cfg:  &Section{URL: "amqp://rabbit:5672/"},
			want: "amqps://",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := New(tt.cfg)
			if err == nil {
				t.Fatal("invalid config must fail")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("want %q, got %v", tt.want, err)
			}
		})
	}
}

func TestNewInvalidURL(t *testing.T) {
	// Пароль не должен попасть в текст ошибки: он уходит в логи. Схема
	// http отвергается до dial — ошибка обязана быть внятной и без пароля.
	_, err := New(&Section{URL: "http://user:s3cret@127.0.0.1:5672"})
	if err == nil {
		t.Fatal("invalid URL must fail")
	}
	if !strings.Contains(err.Error(), "unsupported url scheme") {
		t.Fatalf("want unsupported scheme error, got %v", err)
	}
	if strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("password must be redacted, got %v", err)
	}
}

func TestNewDialErrorRedactsPassword(t *testing.T) {
	// Loopback и amqp разрешены, поэтому доходим до dial: закрытый порт даёт
	// ошибку, в тексте которой пароля быть не должно.
	_, err := New(&Section{URL: "amqp://user:s3cret@127.0.0.1:1"})
	if err == nil {
		t.Fatal("unreachable broker must fail")
	}
	if !strings.Contains(err.Error(), "broker/rabbitmq: dial") {
		t.Fatalf("error must be wrapped with broker/rabbitmq prefix, got %v", err)
	}
	if strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("password must be redacted, got %v", err)
	}
}

func TestQueueNames(t *testing.T) {
	tests := []struct {
		name string
		got  string
		want string
	}{
		{"subscription queue", queueName("flecta.", "orders.created", "billing"), "flecta.orders.created.billing"},
		{"no prefix", queueName("", "orders", "g"), "orders.g"},
		{"dlx", dlxName("flecta"), "flecta.dlx"},
		{"dlx of custom exchange", dlxName("app.events"), "app.events.dlx"},
		{"default dlq topic", dlqTopic("orders.created", ".dlq", ""), "orders.created.dlq"},
		{"custom dlq topic", dlqTopic("orders.created", ".dlq", "dead.orders"), "dead.orders"},
		{"default dlq queue", dlqQueueName("flecta.", "orders.created", ".dlq", ""), "flecta.orders.created.dlq"},
		{"custom dlq queue", dlqQueueName("flecta.", "orders.created", ".dlq", "dead.orders"), "flecta.dead.orders.dlq"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.got != tt.want {
				t.Fatalf("got %q, want %q", tt.got, tt.want)
			}
		})
	}
}

func TestDeadLetterForDLQTopic(t *testing.T) {
	b := &Broker{cfg: normalizeSection(&Section{})}

	dlq, queue := b.deadLetter("orders.created", broker.SubOptions{})
	if dlq != "orders.created"+DefaultDLQSuffix {
		t.Fatalf("dlq = %q, want orders.created%s", dlq, DefaultDLQSuffix)
	}
	if queue != "flecta.orders.created.dlq" {
		t.Fatalf("queue = %q", queue)
	}

	// DLQ-топик не получает DLQ: иначе каскад <topic>.dlq.dlq растёт с
	// каждой ошибкой обработчика DLQ.
	for _, custom := range []string{"", "dead.orders"} {
		dlq, queue = b.deadLetter("orders.created.dlq", broker.SubOptions{DLQTopic: custom})
		if dlq != "" || queue != "" {
			t.Fatalf("DLQ-топик (custom=%q): dlq = %q, queue = %q, want оба пустыми", custom, dlq, queue)
		}
	}

	// Суффикс, совпадающий с самим топиком, тоже распознаётся.
	if got, _ := (&Broker{cfg: Section{DLQSuffix: ".dead"}}).deadLetter("a.dead", broker.SubOptions{}); got != "" {
		t.Fatalf("dlq = %q, want пусто", got)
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
		{"orders", "", false},
	}
	for _, tt := range tests {
		if got := hasDLQSuffix(tt.topic, tt.suffix); got != tt.want {
			t.Errorf("hasDLQSuffix(%q, %q) = %v, want %v", tt.topic, tt.suffix, got, tt.want)
		}
	}
}

func TestSubOptions(t *testing.T) {
	b := &Broker{cfg: normalizeSection(&Section{Retries: 5, RetryDelay: 2 * time.Second})}

	// Значения секции — база для подписки без опций.
	o := b.subOptions(nil)
	if o.MaxRetries != 5 {
		t.Errorf("MaxRetries = %d, want 5", o.MaxRetries)
	}
	if o.RetryDelay != 2*time.Second {
		t.Errorf("RetryDelay = %s, want 2s", o.RetryDelay)
	}
	if o.Workers != 1 || o.Buffer != 64 {
		t.Errorf("core defaults must survive: %+v", o)
	}

	// Опции вызывающего перекрывают секцию.
	o = b.subOptions([]broker.SubOption{
		broker.MaxRetries(1),
		broker.RetryDelay(10 * time.Millisecond),
		broker.Workers(3),
		broker.WithDLQ("dead"),
	})
	if o.MaxRetries != 1 || o.RetryDelay != 10*time.Millisecond || o.Workers != 3 || o.DLQTopic != "dead" {
		t.Errorf("options must override section: %+v", o)
	}

	// MaxRetries(0) выключает повторы, даже если в секции их больше.
	if o = b.subOptions([]broker.SubOption{broker.MaxRetries(0)}); o.MaxRetries != 0 {
		t.Errorf("MaxRetries(0) must disable retries, got %d", o.MaxRetries)
	}

	// Нулевая секция (Broker без New) не должна включать повторы наугад.
	if o = (&Broker{}).subOptions(nil); o.RetryDelay != DefaultRetryDelay {
		t.Errorf("RetryDelay = %s, want core default", o.RetryDelay)
	}
}

func TestRedactURL(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"without password", "amqp://user@localhost:5672/", "amqp://user@localhost:5672/"},
		{"with password", "amqp://user:s3cret@rabbit:5672/vh", "amqp://user@rabbit:5672/vh"},
		{"guest default", "amqp://guest:guest@localhost:5672/", "amqp://guest@localhost:5672/"},
		{"no userinfo", "amqp://localhost:5672/", "amqp://localhost:5672/"},
		{"invalid", "://bad", "<invalid url>"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := redactURL(tt.in); got != tt.want {
				t.Fatalf("redactURL(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestPublication(t *testing.T) {
	m := broker.Message{
		Topic:   "orders.created",
		Key:     "order-1",
		Headers: map[string]string{"content-type": "application/json", "x-test": "one"},
		Body:    []byte(`{"id":1}`),
		Attempt: 2,
	}
	p := publication(m)

	if p.ContentType != "application/json" {
		t.Errorf("ContentType = %q, want application/json", p.ContentType)
	}
	if p.DeliveryMode != amqp.Persistent {
		t.Errorf("DeliveryMode = %d, want persistent", p.DeliveryMode)
	}
	if got := p.Headers[broker.HeaderKey]; got != "order-1" {
		t.Errorf("%s = %v, want order-1", broker.HeaderKey, got)
	}
	if got := p.Headers[broker.HeaderAttempt]; got != "2" {
		t.Errorf("%s = %v, want 2", broker.HeaderAttempt, got)
	}
	if got := p.Headers["x-test"]; got != "one" {
		t.Errorf("x-test = %v, want one", got)
	}
	if string(p.Body) != `{"id":1}` {
		t.Errorf("Body = %q", p.Body)
	}
	if p.Timestamp.IsZero() {
		t.Error("Timestamp must be set")
	}

	// Пустое сообщение: тип по умолчанию, служебных заголовков нет.
	empty := publication(broker.Message{Topic: "t"})
	if empty.ContentType != defaultContentType {
		t.Errorf("ContentType = %q, want %q", empty.ContentType, defaultContentType)
	}
	if _, ok := empty.Headers[broker.HeaderKey]; ok {
		t.Error("empty key must not add flecta-key")
	}
	if _, ok := empty.Headers[broker.HeaderAttempt]; ok {
		t.Error("zero attempt must not add flecta-attempt")
	}
	if empty.Headers == nil {
		t.Error("Headers must be a table")
	}

	// Время создания сохраняется, если задано.
	ts := time.Unix(1_700_000_000, 0).UTC()
	at := publication(broker.Message{Topic: "t", Timestamp: ts})
	if !at.Timestamp.Equal(ts) {
		t.Errorf("Timestamp = %s, want %s", at.Timestamp, ts)
	}
}

func TestMessageFromDelivery(t *testing.T) {
	ts := time.Unix(1_700_000_000, 0).UTC()
	d := amqp.Delivery{
		RoutingKey:  "orders.created",
		Headers:     amqp.Table{"x-test": "one", "retries": int32(3), broker.HeaderAttempt: "2", broker.HeaderKey: "order-1"},
		ContentType: "application/json",
		Timestamp:   ts,
		Body:        []byte(`{"id":1}`),
	}
	m := messageFromDelivery(d)

	if m.Topic != "orders.created" {
		t.Errorf("Topic = %q", m.Topic)
	}
	if m.Key != "order-1" {
		t.Errorf("Key = %q", m.Key)
	}
	if m.Attempt != 2 {
		t.Errorf("Attempt = %d, want 2", m.Attempt)
	}
	if !m.Timestamp.Equal(ts) {
		t.Errorf("Timestamp = %s, want %s", m.Timestamp, ts)
	}
	if string(m.Body) != `{"id":1}` {
		t.Errorf("Body = %q", m.Body)
	}
	if m.Headers["x-test"] != "one" || m.Headers["retries"] != "3" || m.Headers["content-type"] != "application/json" {
		t.Errorf("Headers = %v", m.Headers)
	}

	// content-type из headers важнее свойства доставки.
	d.Headers["content-type"] = "text/plain"
	if got := messageFromDelivery(d).Headers["content-type"]; got != "text/plain" {
		t.Errorf("content-type = %q, want text/plain", got)
	}

	// Доставка без заголовков и свойств: headers остаются nil, attempt = 0.
	bare := messageFromDelivery(amqp.Delivery{RoutingKey: "t"})
	if bare.Headers != nil {
		t.Errorf("Headers = %v, want nil", bare.Headers)
	}
	if bare.Attempt != 0 || bare.Key != "" {
		t.Errorf("bare message = %+v", bare)
	}

	// Мусор в flecta-attempt не должен ломать сообщение.
	broken := messageFromDelivery(amqp.Delivery{
		RoutingKey: "t",
		Headers:    amqp.Table{broker.HeaderAttempt: "not-a-number"},
	})
	if broken.Attempt != 0 {
		t.Errorf("Attempt = %d, want 0", broken.Attempt)
	}
}

func TestHeadersFromTable(t *testing.T) {
	if headersFromTable(nil) != nil {
		t.Error("nil table must give nil map")
	}
	if headersFromTable(amqp.Table{"skip": nil}) != nil {
		t.Error("table with only nil values must give nil map")
	}

	var when = time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
	headers := headersFromTable(amqp.Table{
		"s":    "text",
		"b":    true,
		"i8":   int8(1),
		"i16":  int16(2),
		"i32":  int32(3),
		"i64":  int64(4),
		"u32":  uint32(5),
		"f32":  float32(1.5),
		"f64":  float64(2.25),
		"raw":  []byte("bytes"),
		"when": when,
	})
	want := map[string]string{
		"s":    "text",
		"b":    "true",
		"i8":   "1",
		"i16":  "2",
		"i32":  "3",
		"i64":  "4",
		"u32":  "5",
		"f32":  "1.5",
		"f64":  "2.25",
		"raw":  "bytes",
		"when": when.Format(time.RFC3339Nano),
	}
	if len(headers) != len(want) {
		t.Fatalf("headers = %v, want %d entries", headers, len(want))
	}
	for k, v := range want {
		if headers[k] != v {
			t.Errorf("%s = %q, want %q", k, headers[k], v)
		}
	}
	if got := headerString(amqp.Decimal{Scale: 2, Value: 12345}); got != "{2 12345}" {
		t.Errorf("decimal = %q", got)
	}
}

func TestPublishValidation(t *testing.T) {
	b := &Broker{}

	if err := b.Publish(context.Background()); err != nil {
		t.Fatalf("no messages must be a no-op: %v", err)
	}
	err := b.Publish(context.Background(), broker.Message{})
	if err == nil {
		t.Fatal("empty topic must fail")
	}
	if !strings.Contains(err.Error(), "empty topic") {
		t.Fatalf("want empty topic error, got %v", err)
	}

	b.closed.Store(true)
	if err := b.Publish(context.Background(), broker.Message{Topic: "t"}); !errors.Is(err, broker.ErrClosed) {
		t.Fatalf("closed broker: want broker.ErrClosed, got %v", err)
	}
}

func TestSubscribeValidation(t *testing.T) {
	handler := func(context.Context, broker.Message) error { return nil }
	b := &Broker{}

	if _, err := b.Subscribe(context.Background(), "t", "g", nil); err == nil || !strings.Contains(err.Error(), "nil handler") {
		t.Fatalf("nil handler: got %v", err)
	}
	if _, err := b.Subscribe(context.Background(), "  ", "g", handler); err == nil || !strings.Contains(err.Error(), "empty topic") {
		t.Fatalf("empty topic: got %v", err)
	}
	if _, err := b.Subscribe(context.Background(), "t", "  ", handler); err == nil || !strings.Contains(err.Error(), "empty group") {
		t.Fatalf("empty group: got %v", err)
	}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := b.Subscribe(canceled, "t", "g", handler); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled context: got %v", err)
	}

	closed := &Broker{}
	closed.closed.Store(true)
	if _, err := closed.Subscribe(context.Background(), "t", "g", handler); !errors.Is(err, broker.ErrClosed) {
		t.Fatalf("closed broker: got %v", err)
	}
}

func TestCloseWithoutConnection(t *testing.T) {
	// Идемпотентность и отсутствие паники на брокере без соединения: такой
	// путь нужен, чтобы Close был безопасен после неудачного New/Subscribe.
	b := &Broker{}
	if err := b.Close(context.Background()); err != nil {
		t.Fatalf("first close: %v", err)
	}
	if err := b.Close(context.Background()); err != nil {
		t.Fatalf("second close: %v", err)
	}
	if err := b.Shutdown(context.Background()); err != nil {
		t.Fatalf("shutdown after close: %v", err)
	}
}

func TestAfterClosedBroker(t *testing.T) {
	b := &Broker{}
	b.closed.Store(true)
	called := false
	if err := b.after(time.Millisecond, func() { called = true }); !errors.Is(err, broker.ErrClosed) {
		t.Fatalf("want broker.ErrClosed, got %v", err)
	}
	time.Sleep(20 * time.Millisecond)
	if called {
		t.Fatal("callback must not run after close")
	}
}
