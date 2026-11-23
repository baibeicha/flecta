package consul_test

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/baibeicha/flecta/config/consul"
)

// newServer поднимает фейковый Consul и закрывает его после теста.
func newServer(t *testing.T, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}

// newClient собирает клиента на srv. Prefix не задан намеренно: так тесты
// проверяют дефолт flecta.
func newClient(t *testing.T, srv *httptest.Server, opts ...consul.Option) *consul.Client {
	t.Helper()
	return newClientWith(t, &consul.Section{
		Addr:    srv.URL,
		Token:   "test-token",
		Timeout: 2 * time.Second,
	}, opts...)
}

// newClientWith собирает клиента по явной секции.
func newClientWith(t *testing.T, sec *consul.Section, opts ...consul.Option) *consul.Client {
	t.Helper()
	c, err := consul.NewWithOptions(sec, opts...)
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// kvEntry — элемент ответа Consul KV. Остальные поля API (Flags, индексы)
// клиенту не нужны, поэтому в фейке их нет.
type kvEntry struct {
	Key   string  `json:"Key"`
	Value *string `json:"Value"`
}

// entry кодирует значение в base64, как это делает Consul.
func entry(key, raw string) kvEntry {
	v := base64.StdEncoding.EncodeToString([]byte(raw))
	return kvEntry{Key: key, Value: &v}
}

// nullEntry — ключ с null-значением (пустое значение или каталог).
func nullEntry(key string) kvEntry { return kvEntry{Key: key} }

// writeEntries отвечает JSON-массивом KV.
func writeEntries(w http.ResponseWriter, entries ...kvEntry) {
	w.Header().Set("Content-Type", "application/json")
	if entries == nil {
		entries = []kvEntry{}
	}
	_ = json.NewEncoder(w).Encode(entries)
}

// writeJSON отвечает заданным статусом и телом.
func writeJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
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

// contains сообщает, есть ли строка в срезе.
func contains(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}
