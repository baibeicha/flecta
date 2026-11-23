package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	jsonv2 "encoding/json/v2"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/broker"
	"github.com/baibeicha/flecta/grpc"
	"github.com/baibeicha/flecta/web"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
)

// TestMicroservices собирает всё приложение с временным конфигом и SQLite,
// поднимает web и gRPC на эфемерных портах и проходит основной сценарий:
// health → создание заказа → чтение → доставка события outbox'ом → gRPC health.
func TestMicroservices(t *testing.T) {
	enableModules()

	cfgPath := writeTestConfig(t, t.TempDir())

	items := append([]any{flecta.WithConfig(cfgPath)}, components()...)
	app := flecta.New(items...)
	if err := app.Build(context.Background()); err != nil {
		t.Fatalf("build: %v", err)
	}
	t.Cleanup(func() {
		if err := app.Close(context.Background()); err != nil {
			t.Errorf("close: %v", err)
		}
	})

	c := app.Container()

	srv, err := c.Resolve[*web.Server]()
	if err != nil {
		t.Fatalf("resolve web server: %v", err)
	}
	if srv.Addr() == "" {
		t.Fatal("web server did not listen")
	}
	baseURL := "http://" + srv.Addr()

	demo, err := c.Resolve[*Demo]()
	if err != nil {
		t.Fatalf("resolve demo: %v", err)
	}
	mem, err := c.Resolve[*broker.Memory]()
	if err != nil {
		t.Fatalf("resolve memory broker: %v", err)
	}

	// Подписка на надёжный поток из outbox — до создания заказа, иначе
	// сообщение может уйти раньше, чем появится слушатель.
	published := make(chan broker.Message, 4)
	sub, err := mem.Subscribe(context.Background(), topicOrderCreated, "test-outbox",
		func(_ context.Context, m broker.Message) error {
			published <- m
			return nil
		}, broker.Buffer(4))
	if err != nil {
		t.Fatalf("subscribe %s: %v", topicOrderCreated, err)
	}
	t.Cleanup(func() {
		if err := sub.Close(); err != nil {
			t.Errorf("close broker subscription: %v", err)
		}
	})

	// GET /healthz — liveness из flecta/web/health.
	status, body := doJSON(t, http.MethodGet, baseURL+"/healthz", nil)
	if status != http.StatusOK {
		t.Fatalf("GET /healthz = %d, want 200; body: %s", status, body)
	}
	var health map[string]string
	if err := jsonv2.Unmarshal(body, &health); err != nil {
		t.Fatalf("decode /healthz: %v", err)
	}
	if health["status"] != "ok" {
		t.Fatalf("GET /healthz = %s, want status ok", body)
	}

	// GET /readyz — проверка зарегистрированного в Demo health-чека БД.
	status, body = doJSON(t, http.MethodGet, baseURL+"/readyz", nil)
	if status != http.StatusOK {
		t.Fatalf("GET /readyz = %d, want 200; body: %s", status, body)
	}

	// POST /orders — insert + outbox.Add в одной транзакции.
	status, body = doJSON(t, http.MethodPost, baseURL+"/orders",
		[]byte(`{"customer":"ann","item":"book","amount":42}`))
	if status != http.StatusCreated {
		t.Fatalf("POST /orders = %d, want 201; body: %s", status, body)
	}
	var created Order
	if err := jsonv2.Unmarshal(body, &created); err != nil {
		t.Fatalf("decode created order: %v", err)
	}
	if created.ID == 0 {
		t.Fatalf("created order has no id: %s", body)
	}
	if created.Customer != "ann" || created.Item != "book" || created.Amount != 42 {
		t.Fatalf("created order = %+v, want ann/book/42", created)
	}

	// GET /orders — заказ действительно лёг в SQLite.
	status, body = doJSON(t, http.MethodGet, baseURL+"/orders", nil)
	if status != http.StatusOK {
		t.Fatalf("GET /orders = %d, want 200; body: %s", status, body)
	}
	var orders []Order
	if err := jsonv2.Unmarshal(body, &orders); err != nil {
		t.Fatalf("decode orders: %v", err)
	}
	if len(orders) != 1 {
		t.Fatalf("GET /orders = %d orders, want 1; body: %s", len(orders), body)
	}
	if orders[0].ID != created.ID || orders[0].Customer != "ann" {
		t.Fatalf("GET /orders[0] = %+v, want id %d", orders[0], created.ID)
	}

	// outbox опубликовал событие в memory broker (at-least-once).
	select {
	case msg := <-published:
		if msg.Topic != topicOrderCreated {
			t.Fatalf("outbox topic = %q, want %q", msg.Topic, topicOrderCreated)
		}
		if want := strconv.FormatInt(created.ID, 10); msg.Key != want {
			t.Fatalf("outbox key = %q, want %q", msg.Key, want)
		}
		if msg.Headers["event"] != "OrderCreated" {
			t.Fatalf("outbox headers = %v, want event=OrderCreated", msg.Headers)
		}
		var event OrderCreated
		if err := jsonv2.Unmarshal(msg.Body, &event); err != nil {
			t.Fatalf("decode outbox event: %v", err)
		}
		if event.ID != created.ID || event.Customer != "ann" || event.Amount != 42 {
			t.Fatalf("outbox event = %+v, want order %d", event, created.ID)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("outbox did not publish %s within timeout", topicOrderCreated)
	}

	// Мост «шина → брокер» тоже доставил событие подписчику Demo.
	waitFor(t, 5*time.Second, "bus bridge delivery", func() bool {
		return demo.Notified() > 0
	})
	if got := demo.Created(); got != 1 {
		t.Fatalf("demo.Created() = %d, want 1", got)
	}

	// Прикладная метрика видна в экспозиции flecta/web/metrics.
	status, body = doJSON(t, http.MethodGet, baseURL+"/metrics", nil)
	if status != http.StatusOK {
		t.Fatalf("GET /metrics = %d, want 200", status)
	}
	if !bytes.Contains(body, []byte(metricOrdersCreated)) {
		t.Fatalf("GET /metrics does not contain %s", metricOrdersCreated)
	}

	// gRPC health-сервис (flecta.grpc.health) вызывается через *grpc.Manager.
	// Сервер слушает эфемерный порт, поэтому клиентская секция менеджера
	// собирается уже по фактическому адресу.
	grpcServer, err := c.Resolve[*grpc.Server]()
	if err != nil {
		t.Fatalf("resolve grpc server: %v", err)
	}
	grpcAddr := grpcServer.Addr()
	if grpcAddr == "" {
		t.Fatal("grpc server did not listen")
	}
	mgr, err := grpc.NewManager(&grpc.Section{
		Clients: map[string]grpc.ClientConfig{
			"default": {Addr: grpcAddr, Insecure: true, AllowPlaintext: true, Timeout: 5 * time.Second},
		},
	})
	if err != nil {
		t.Fatalf("new grpc manager: %v", err)
	}
	t.Cleanup(func() {
		if err := mgr.Close(); err != nil {
			t.Errorf("close grpc manager: %v", err)
		}
	})

	conn, err := mgr.Dial("default")
	if err != nil {
		t.Fatalf("grpc dial: %v", err)
	}
	checkCtx, cancelCheck := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelCheck()
	resp, err := healthpb.NewHealthClient(conn).Check(checkCtx, &healthpb.HealthCheckRequest{})
	if err != nil {
		t.Fatalf("grpc health check: %v", err)
	}
	if resp.GetStatus() != healthpb.HealthCheckResponse_SERVING {
		t.Fatalf("grpc health = %s, want SERVING", resp.GetStatus())
	}

	// Закрытие приложения: outbox, подписки, web и gRPC гасятся графом.
	if err := app.Close(context.Background()); err != nil {
		t.Fatalf("close: %v", err)
	}
}

// writeTestConfig пишет конфиг с временным SQLite и эфемерными портами
// в каталог t.TempDir().
func writeTestConfig(t *testing.T, dir string) string {
	t.Helper()

	dsn := filepath.ToSlash(filepath.Join(dir, "demo.db"))
	cfg := fmt.Sprintf(`{
  "flecta": {
    "log": {"level": "warn"},
    "http": {"addr": "127.0.0.1:0"},
    "grpc": {"addr": "127.0.0.1:0", "insecure": true, "health": true, "reflection": true},
    "db": {"driver": "sqlite", "dsn": %q, "max_open": 1, "max_idle": 1},
    "demo": {
      "outbox_table": "orders_outbox",
      "outbox_batch": 16,
      "outbox_interval": "20ms",
      "workers": 2
    },
    "otel": {"endpoint": ""},
    "metrics": {"path": "/metrics", "enabled": true}
  }
}`, dsn)

	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

// doJSON выполняет HTTP-запрос и возвращает статус и тело ответа.
func doJSON(t *testing.T, method, url string, body []byte) (int, []byte) {
	t.Helper()

	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, url, reader)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("%s %s: read body: %v", method, url, err)
	}
	return resp.StatusCode, data
}

// waitFor ждёт выполнения условия или падает по таймауту.
func waitFor(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", what)
}
