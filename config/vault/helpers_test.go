package vault_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/baibeicha/flecta/config/vault"
)

// newServer поднимает фейковый Vault и закрывает его после теста.
func newServer(t *testing.T, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}

// newClient собирает клиента на srv. mount и kv_version не заданы намеренно:
// так тесты проверяют дефолты секции.
func newClient(t *testing.T, srv *httptest.Server, opts ...vault.Option) *vault.Client {
	t.Helper()
	return newClientWith(t, &vault.Section{
		Addr:    srv.URL,
		Token:   "test-token",
		Path:    "app",
		Timeout: 2 * time.Second,
	}, opts...)
}

// newClientWith собирает клиента по явной секции.
func newClientWith(t *testing.T, sec *vault.Section, opts ...vault.Option) *vault.Client {
	t.Helper()
	c, err := vault.NewWithOptions(sec, opts...)
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// writeJSON отвечает заданным статусом и телом.
func writeJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

// writeKV2 отвечает KV v2-конвертом: {"data":{"data":fields}}.
func writeKV2(w http.ResponseWriter, fields map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"data": fields}})
}

// writeKV1 отвечает KV v1-конвертом: {"data":fields}.
func writeKV1(w http.ResponseWriter, fields map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"data": fields})
}

// writeConfig пишет JSON-конфиг во временный каталог и возвращает путь.
func writeConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

// waitValue ждёт значение из канала и падает по таймауту.
func waitValue[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		var zero T
		t.Fatal("timeout waiting for value")
		return zero
	}
}
