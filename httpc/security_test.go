package httpc_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/baibeicha/flecta/httpc"
)

// TestRetryAfterClamped проверяет, что Retry-After не усыпляет вызов дольше
// max_retry_after: сервер просит год, клиент ждёт настроенные 40 мс.
func TestRetryAfterClamped(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "31536000")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = io.WriteString(w, `{"id":1,"name":"ann"}`)
	}))
	defer srv.Close()

	client := defaultClient(t, httpc.ClientConfig{
		BaseURL:       srv.URL,
		Retries:       1,
		RetryWait:     5 * time.Second,
		MaxRetryAfter: 40 * time.Millisecond,
	})

	started := time.Now()
	got, err := httpc.Get[user](context.Background(), client, "/users/1")
	elapsed := time.Since(started)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.ID != 1 || calls.Load() != 2 {
		t.Fatalf("response = %+v after %d calls", got, calls.Load())
	}
	if elapsed > 2*time.Second {
		t.Fatalf("elapsed = %s, Retry-After must be clamped to max_retry_after", elapsed)
	}
}

// TestErrorHidesBodyByDefault проверяет H-07: тело чужого ответа не попадает в
// Error() без debug, а с debug — редактируется.
func TestErrorHidesBodyByDefault(t *testing.T) {
	const body = `{"message":"boom","token":"supersecret-token","password":"hunter2"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, body)
	}))
	defer srv.Close()

	quiet := defaultClient(t, httpc.ClientConfig{BaseURL: srv.URL})
	_, err := httpc.Get[user](context.Background(), quiet, "/fail")
	if err == nil {
		t.Fatal("want HTTP error")
	}
	var httpErr *httpc.Error
	if !errors.As(err, &httpErr) {
		t.Fatalf("error type = %T, want *httpc.Error", err)
	}
	if string(httpErr.Body) != body {
		t.Fatalf("Body = %q, want the raw response body", httpErr.Body)
	}
	for _, leaked := range []string{"supersecret-token", "hunter2", "boom"} {
		if strings.Contains(err.Error(), leaked) {
			t.Fatalf("Error() = %q leaks %q", err.Error(), leaked)
		}
	}

	debug := defaultClient(t, httpc.ClientConfig{BaseURL: srv.URL, Debug: true})
	if _, err := httpc.Get[user](context.Background(), debug, "/fail"); err == nil {
		t.Fatal("want HTTP error")
	} else {
		msg := err.Error()
		if !strings.Contains(msg, "boom") {
			t.Fatalf("debug Error() = %q, want body snippet", msg)
		}
		for _, leaked := range []string{"supersecret-token", "hunter2"} {
			if strings.Contains(msg, leaked) {
				t.Fatalf("debug Error() = %q leaks %q", msg, leaked)
			}
		}
		if !strings.Contains(msg, "[REDACTED]") {
			t.Fatalf("debug Error() = %q, want redacted values", msg)
		}
	}
}

// TestDebugLogRedactsURLSecrets — S-02: debug-лог запроса печатает URL без
// userinfo и без значений секретных query-параметров.
func TestDebugLogRedactsURLSecrets(t *testing.T) {
	const (
		logUser = "log-user"
		logPass = "log-pass"
	)
	secrets := []string{
		logUser, logPass,
		"tok-value", "access-value", "api-key-value", "apikey-value",
		"key-value", "secret-value", "password-value", "signature-value", "sig-value",
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	srvHost := strings.TrimPrefix(srv.URL, "http://")
	m, err := httpc.NewManager(&httpc.Section{Clients: map[string]httpc.ClientConfig{
		"default": {BaseURL: srv.URL, AllowAbsoluteURLs: true, AllowedHosts: []string{srvHost}, Retries: 1, RetryWait: time.Millisecond},
	}}, logger)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	client, err := m.Default()
	if err != nil {
		t.Fatalf("Default: %v", err)
	}

	target, err := url.Parse(srv.URL + "/fail?token=tok-value&access_token=access-value" +
		"&api_key=api-key-value&apikey=apikey-value&key=key-value&secret=secret-value" +
		"&password=password-value&signature=signature-value&sig=sig-value&expand=roles")
	if err != nil {
		t.Fatalf("parse target: %v", err)
	}
	target.User = url.UserPassword(logUser, logPass)

	if _, err := httpc.Get[user](context.Background(), client, target.String()); err == nil {
		t.Fatal("want HTTP error")
	}

	text := logs.String()
	if text == "" {
		t.Fatal("no debug logs written")
	}
	for _, leaked := range secrets {
		if strings.Contains(text, leaked) {
			t.Fatalf("debug log leaks %q:\n%s", leaked, text)
		}
	}
	if !strings.Contains(text, "***") {
		t.Fatalf("debug log has no redaction marker:\n%s", text)
	}
	if !strings.Contains(text, "expand=roles") {
		t.Fatalf("debug log lost non-secret query parameter:\n%s", text)
	}
}
