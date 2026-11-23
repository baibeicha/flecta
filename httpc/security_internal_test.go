package httpc

import (
	"net/url"
	"strings"
	"testing"
	"time"
)

// TestRetryAfterConfigNormalization проверяет границы max_retry_after:
// по умолчанию — maxRetryWait, явное значение сохраняется, слишком большое
// клампится жёстким пределом.
func TestRetryAfterConfigNormalization(t *testing.T) {
	tests := []struct {
		name string
		in   time.Duration
		want time.Duration
	}{
		{"unset", 0, maxRetryWait},
		{"explicit", 45 * time.Second, 45 * time.Second},
		{"above hard limit", time.Hour, maxRetryAfterLimit},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c, err := newClient("test", ClientConfig{BaseURL: "https://example.com", MaxRetryAfter: tc.in}, nil)
			if err != nil {
				t.Fatalf("newClient: %v", err)
			}
			if c.cfg.MaxRetryAfter != tc.want {
				t.Fatalf("MaxRetryAfter = %s, want %s", c.cfg.MaxRetryAfter, tc.want)
			}
		})
	}
}

// TestRedactSnippet проверяет редакцию секретов в сниппете тела ответа.
func TestRedactSnippet(t *testing.T) {
	in := `{"token":"abc123","password":"hunter2","api_key":"k-1","ok":"visible",` +
		`"authorization":"Bearer eyJhbGciOiJIUzI1NiJ9","dsn":"postgres://user:secret@db/app"}`
	out := redactSnippet(in)
	for _, leaked := range []string{"abc123", "hunter2", "k-1", "eyJhbGciOiJIUzI1NiJ9", "secret@", "user:"} {
		if strings.Contains(out, leaked) {
			t.Fatalf("snippet leaks %q:\n%s", leaked, out)
		}
	}
	if !strings.Contains(out, "visible") {
		t.Fatalf("non-secret value is lost:\n%s", out)
	}
	if !strings.Contains(out, redactedSnippet) {
		t.Fatalf("no redaction marker:\n%s", out)
	}

	if got := redactSnippet(""); got != "" {
		t.Fatalf("empty snippet = %q", got)
	}
}

// TestRedactSnippetBearer проверяет маскировку голого Bearer-токена.
func TestRedactSnippetBearer(t *testing.T) {
	out := redactSnippet("failed with Bearer abc.def.ghi")
	if strings.Contains(out, "abc.def.ghi") {
		t.Fatalf("bearer token leaked: %q", out)
	}
	if !strings.Contains(out, "Bearer "+redactedSnippet) {
		t.Fatalf("bearer not redacted: %q", out)
	}
}

// TestRedactedURL — S-02: URL для debug-лога не содержит userinfo и значений
// чувствительных query-параметров; остальные части URL сохраняются.
func TestRedactedURL(t *testing.T) {
	const raw = "https://alice:pa55w0rd@api.example.com" +
		"/v1/items/7?token=tok-value&access_token=access-value&api_key=api-key-value" +
		"&apikey=apikey-value&key=key-value&secret=secret-value&password=password-value" +
		"&signature=signature-value&sig=sig-value&expand=roles#frag"

	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	got := redactedURL(u)
	for _, leaked := range []string{
		"alice", "pa55w0rd",
		"tok-value", "access-value", "api-key-value", "apikey-value",
		"key-value", "secret-value", "password-value", "signature-value", "sig-value",
	} {
		if strings.Contains(got, leaked) {
			t.Fatalf("redacted URL leaks %q: %s", leaked, got)
		}
	}
	for _, kept := range []string{"api.example.com", "/v1/items/7", "expand=roles", "#frag"} {
		if !strings.Contains(got, kept) {
			t.Fatalf("redacted URL lost %q: %s", kept, got)
		}
	}
	if !strings.Contains(got, redactedURLMarker) {
		t.Fatalf("redacted URL has no marker: %s", got)
	}
	// Имена параметров остаются: по логу должно быть видно, что запрос был
	// авторизован через token=..., но не чему он равен.
	if !strings.Contains(got, "token=") || !strings.Contains(got, "api_key=") {
		t.Fatalf("redacted URL lost parameter names: %s", got)
	}
	// Редакция не меняет исходный URL вызывающей стороны.
	if u.String() != raw {
		t.Fatalf("source URL was mutated: %s", u.String())
	}

	if got := redactedURL(nil); got != "" {
		t.Fatalf("nil URL = %q, want empty string", got)
	}
}

// TestSensitiveQueryKey проверяет нормализацию имён параметров.
func TestSensitiveQueryKey(t *testing.T) {
	for _, key := range []string{"token", "TOKEN", "access_token", "Access-Token", "api_key", "api-key", "apikey", "APIKey", "key", "secret", "password", "signature", "sig"} {
		if !sensitiveQueryKey(key) {
			t.Fatalf("%q must be sensitive", key)
		}
	}
	for _, key := range []string{"expand", "page", "keys", "tokenizer", "query"} {
		if sensitiveQueryKey(key) {
			t.Fatalf("%q must not be sensitive", key)
		}
	}
}
