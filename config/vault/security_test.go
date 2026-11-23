package vault_test

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/baibeicha/flecta/config/vault"
)

// ─── V-01: редиректы не уносят X-Vault-Token на чужой хост ────────────────

func TestRedirectToForeignHostBlocked(t *testing.T) {
	var (
		mu       sync.Mutex
		foreign  int
		gotToken string
	)
	foreignSrv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		foreign++
		mu.Unlock()
		writeKV2(w, map[string]any{"leaked": "yes"})
	})
	redirectSrv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotToken = r.Header.Get("X-Vault-Token")
		mu.Unlock()
		http.Redirect(w, r, foreignSrv.URL+"/v1/secret/data/app", http.StatusTemporaryRedirect)
	})

	c := newClientWith(t, &vault.Section{
		Addr:    redirectSrv.URL,
		Token:   "test-token",
		Path:    "app",
		Timeout: 2 * time.Second,
	})
	_, err := c.Get(t.Context(), "app")
	if err == nil {
		t.Fatal("redirect to a foreign host must not be followed")
	}
	var verr *vault.Error
	if !errors.As(err, &verr) || verr.StatusCode != http.StatusTemporaryRedirect {
		t.Fatalf("error = %v, want *vault.Error with status 307", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if foreign != 0 {
		t.Fatalf("foreign host received %d requests, want 0", foreign)
	}
	if gotToken != "test-token" {
		t.Fatalf("origin token = %q, want test-token", gotToken)
	}
}

func TestRedirectSameHostFollowed(t *testing.T) {
	var hits int
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		hits++
		if r.URL.Path == "/v1/secret/data/app" {
			http.Redirect(w, r, "/v1/secret/data/app2", http.StatusTemporaryRedirect)
			return
		}
		writeKV2(w, map[string]any{"ok": "1"})
	})

	c := newClient(t, srv)
	got, err := c.Get(t.Context(), "app")
	if err != nil {
		t.Fatalf("get after same-host redirect: %v", err)
	}
	if got["ok"] != "1" {
		t.Fatalf("secret = %#v, want ok=1", got)
	}
	if hits != 2 {
		t.Fatalf("requests = %d, want 2 (redirect + target)", hits)
	}
}

// redirectTransport отдаёт один редирект и запоминает, куда клиент пытался
// пойти дальше. Позволяет проверить проверку схемы без реального TLS.
type redirectTransport struct {
	mu       sync.Mutex
	targets  []string
	location string
}

func (t *redirectTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	t.mu.Lock()
	t.targets = append(t.targets, req.URL.String())
	first := len(t.targets) == 1
	t.mu.Unlock()

	if first {
		return &http.Response{
			StatusCode: http.StatusTemporaryRedirect,
			Header:     http.Header{"Location": []string{t.location}},
			Body:       io.NopCloser(strings.NewReader("")),
			Request:    req,
		}, nil
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"data":{"data":{"ok":"1"}}}`)),
		Request:    req,
	}, nil
}

func (t *redirectTransport) requests() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]string(nil), t.targets...)
}

func TestRedirectHTTPSDowngradeBlocked(t *testing.T) {
	rt := &redirectTransport{location: "http://vault.internal/v1/secret/data/app"}
	c := newClientWith(t, &vault.Section{
		Addr:    "https://vault.internal",
		Token:   "test-token",
		Path:    "app",
		Timeout: time.Second,
	}, vault.WithHTTPClient(&http.Client{Transport: rt}))

	if _, err := c.Get(t.Context(), "app"); err == nil {
		t.Fatal("https→http redirect must not be followed")
	}
	reqs := rt.requests()
	if len(reqs) != 1 {
		t.Fatalf("requests = %v, want only the original one", reqs)
	}
	if !strings.HasPrefix(reqs[0], "https://vault.internal/") {
		t.Fatalf("unexpected first request: %q", reqs[0])
	}
}

func TestRedirectForeignHostBlockedWithCustomClient(t *testing.T) {
	rt := &redirectTransport{location: "https://evil.example.com/v1/secret/data/app"}
	// Пользовательский CheckRedirect разрешает всё; встроенная защита должна
	// сработать раньше и не выпустить токен на чужой хост.
	custom := &http.Client{
		Transport:     rt,
		CheckRedirect: func(*http.Request, []*http.Request) error { return nil },
	}
	c := newClientWith(t, &vault.Section{
		Addr:    "https://vault.internal",
		Token:   "test-token",
		Path:    "app",
		Timeout: time.Second,
	}, vault.WithHTTPClient(custom))

	if _, err := c.Get(t.Context(), "app"); err == nil {
		t.Fatal("foreign-host redirect must not be followed")
	}
	if reqs := rt.requests(); len(reqs) != 1 {
		t.Fatalf("requests = %v, want only the original one", reqs)
	}
}

// ─── V-02: http только для loopback или allow_http ───────────────────────

func TestNewRejectsPlaintextRemote(t *testing.T) {
	cases := []*vault.Section{
		{Addr: "http://vault.internal:8200", Path: "app"},
		{Addr: "http://10.0.0.5:8200", Path: "app"},
	}
	for _, cfg := range cases {
		c, err := vault.New(cfg)
		if err == nil {
			t.Fatalf("%s: New() must reject plaintext", cfg.Addr)
		}
		if c != nil {
			t.Fatalf("%s: client = %#v, want nil", cfg.Addr, c)
		}
		if !strings.Contains(err.Error(), "allow_http") {
			t.Fatalf("%s: error %q does not mention allow_http", cfg.Addr, err)
		}
	}
}

func TestNewAllowsPlaintextWithFlag(t *testing.T) {
	c, err := vault.New(&vault.Section{
		Addr:      "http://vault.internal:8200",
		Path:      "app",
		AllowHTTP: true,
	})
	if err != nil {
		t.Fatalf("New with allow_http: %v", err)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
}

func TestNewAllowsPlaintextLoopback(t *testing.T) {
	for _, addr := range []string{
		"http://127.0.0.1:8200",
		"http://localhost:8200",
		"http://[::1]:8200",
	} {
		c, err := vault.New(&vault.Section{Addr: addr, Path: "app"})
		if err != nil {
			t.Fatalf("%s: New() error = %v", addr, err)
		}
		if err := c.Close(); err != nil {
			t.Fatalf("%s: close: %v", addr, err)
		}
	}
}
