package cors_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/baibeicha/flecta/web/cors"
)

// response — результат прогона запроса через middleware.
type response struct {
	status int
	called bool
	header http.Header
}

// run прогоняет запрос через CORS-middleware с хендлером-заглушкой.
func run(t *testing.T, cfg *cors.Section, method, target, origin, requestMethod string) response {
	t.Helper()

	c, err := cors.New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	called := false
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	})

	req := httptest.NewRequest(method, target, nil)
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if requestMethod != "" {
		req.Header.Set("Access-Control-Request-Method", requestMethod)
	}

	rec := httptest.NewRecorder()
	c.Middleware()(next).ServeHTTP(rec, req)

	return response{status: rec.Code, called: called, header: rec.Header()}
}

// hasVary сообщает, содержит ли ответ Vary с указанным значением.
func hasVary(h http.Header, want string) bool {
	for _, line := range h.Values("Vary") {
		for _, part := range strings.Split(line, ",") {
			if strings.EqualFold(strings.TrimSpace(part), want) {
				return true
			}
		}
	}
	return false
}

func TestMiddleware(t *testing.T) {
	allowed := &cors.Section{
		AllowedOrigins: []string{"https://app.example.com"},
		AllowedMethods: []string{"get", "", "post"},
		AllowedHeaders: []string{"content-type", "", "X-Request-ID", "x-request-id"},
		MaxAge:         5 * time.Minute,
	}
	wildcard := &cors.Section{
		AllowedOrigins: []string{"*"},
		AllowedMethods: []string{"GET", "POST"},
		AllowedHeaders: []string{"Content-Type"},
		MaxAge:         time.Hour,
	}
	credentials := &cors.Section{
		AllowedOrigins:   []string{"https://app.example.com"},
		AllowedMethods:   []string{"GET"},
		ExposedHeaders:   []string{"x-request-id", "content-length"},
		AllowCredentials: true,
		MaxAge:           time.Hour,
	}

	corsHeaders := []string{
		"Access-Control-Allow-Origin",
		"Access-Control-Allow-Methods",
		"Access-Control-Allow-Headers",
		"Access-Control-Allow-Credentials",
		"Access-Control-Expose-Headers",
		"Access-Control-Max-Age",
	}

	tests := []struct {
		name          string
		cfg           *cors.Section
		method        string
		origin        string
		requestMethod string
		wantStatus    int
		wantCalled    bool
		wantHeaders   map[string]string
		wantAbsent    []string
		wantVary      bool
	}{
		{
			name:          "preflight allowed origin",
			cfg:           allowed,
			method:        http.MethodOptions,
			origin:        "https://app.example.com",
			requestMethod: "POST",
			wantStatus:    http.StatusNoContent,
			wantCalled:    false,
			wantHeaders: map[string]string{
				"Access-Control-Allow-Origin":  "https://app.example.com",
				"Access-Control-Allow-Methods": "GET, POST",
				"Access-Control-Allow-Headers": "Content-Type, X-Request-Id",
				"Access-Control-Max-Age":       "300",
			},
			wantVary: true,
		},
		{
			name:          "preflight forbidden origin",
			cfg:           allowed,
			method:        http.MethodOptions,
			origin:        "https://evil.example.com",
			requestMethod: "POST",
			wantStatus:    http.StatusNoContent,
			wantCalled:    false,
			wantAbsent:    corsHeaders,
			wantVary:      true,
		},
		{
			name:       "simple GET echoes allowed origin",
			cfg:        allowed,
			method:     http.MethodGet,
			origin:     "https://app.example.com",
			wantStatus: http.StatusOK,
			wantCalled: true,
			wantHeaders: map[string]string{
				"Access-Control-Allow-Origin": "https://app.example.com",
			},
			wantAbsent: []string{
				"Access-Control-Allow-Methods",
				"Access-Control-Allow-Headers",
				"Access-Control-Allow-Credentials",
				"Access-Control-Expose-Headers",
				"Access-Control-Max-Age",
			},
			wantVary: true,
		},
		{
			name:       "origin match is case-insensitive",
			cfg:        allowed,
			method:     http.MethodGet,
			origin:     "https://APP.Example.COM",
			wantStatus: http.StatusOK,
			wantCalled: true,
			wantHeaders: map[string]string{
				"Access-Control-Allow-Origin": "https://APP.Example.COM",
			},
			wantVary: true,
		},
		{
			name:       "wildcard allows any origin",
			cfg:        wildcard,
			method:     http.MethodGet,
			origin:     "https://anywhere.example.net",
			wantStatus: http.StatusOK,
			wantCalled: true,
			wantHeaders: map[string]string{
				"Access-Control-Allow-Origin": "*",
			},
			wantAbsent: []string{
				"Access-Control-Allow-Methods",
				"Access-Control-Allow-Headers",
				"Access-Control-Allow-Credentials",
				"Access-Control-Expose-Headers",
				"Access-Control-Max-Age",
			},
			wantVary: true,
		},
		{
			name:          "wildcard preflight",
			cfg:           wildcard,
			method:        http.MethodOptions,
			origin:        "https://anywhere.example.net",
			requestMethod: "GET",
			wantStatus:    http.StatusNoContent,
			wantCalled:    false,
			wantHeaders: map[string]string{
				"Access-Control-Allow-Origin":  "*",
				"Access-Control-Allow-Methods": "GET, POST",
				"Access-Control-Allow-Headers": "Content-Type",
				"Access-Control-Max-Age":       "3600",
			},
			wantVary: true,
		},
		{
			name:       "credentials and exposed headers",
			cfg:        credentials,
			method:     http.MethodGet,
			origin:     "https://app.example.com",
			wantStatus: http.StatusOK,
			wantCalled: true,
			wantHeaders: map[string]string{
				"Access-Control-Allow-Origin":      "https://app.example.com",
				"Access-Control-Allow-Credentials": "true",
				"Access-Control-Expose-Headers":    "X-Request-Id, Content-Length",
			},
			wantAbsent: []string{
				"Access-Control-Allow-Methods",
				"Access-Control-Allow-Headers",
				"Access-Control-Max-Age",
			},
			wantVary: true,
		},
		{
			name:          "preflight with credentials",
			cfg:           credentials,
			method:        http.MethodOptions,
			origin:        "https://app.example.com",
			requestMethod: "GET",
			wantStatus:    http.StatusNoContent,
			wantCalled:    false,
			wantHeaders: map[string]string{
				"Access-Control-Allow-Origin":      "https://app.example.com",
				"Access-Control-Allow-Methods":     "GET",
				"Access-Control-Allow-Credentials": "true",
				"Access-Control-Max-Age":           "3600",
			},
			wantVary: true,
		},
		{
			name:       "no origin header passes through",
			cfg:        wildcard,
			method:     http.MethodGet,
			origin:     "",
			wantStatus: http.StatusOK,
			wantCalled: true,
			wantAbsent: corsHeaders,
			// Vary: Origin ставится всегда, даже без Origin в запросе.
			wantVary: true,
		},
		{
			name:          "nil config disables CORS",
			cfg:           nil,
			method:        http.MethodOptions,
			origin:        "https://anywhere.example.net",
			requestMethod: "DELETE",
			wantStatus:    http.StatusNoContent,
			wantCalled:    false,
			wantAbsent:    corsHeaders,
			wantVary:      true,
		},
		{
			name:       "OPTIONS without preflight headers is a simple request",
			cfg:        allowed,
			method:     http.MethodOptions,
			origin:     "https://app.example.com",
			wantStatus: http.StatusOK,
			wantCalled: true,
			wantHeaders: map[string]string{
				"Access-Control-Allow-Origin": "https://app.example.com",
			},
			wantAbsent: []string{
				"Access-Control-Allow-Methods",
				"Access-Control-Max-Age",
			},
			wantVary: true,
		},
		{
			name:       "disallowed simple request still reaches handler",
			cfg:        allowed,
			method:     http.MethodGet,
			origin:     "https://evil.example.com",
			wantStatus: http.StatusOK,
			wantCalled: true,
			wantAbsent: corsHeaders,
			wantVary:   true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := run(t, tc.cfg, tc.method, "/resource", tc.origin, tc.requestMethod)

			if got.status != tc.wantStatus {
				t.Errorf("status = %d, want %d", got.status, tc.wantStatus)
			}
			if got.called != tc.wantCalled {
				t.Errorf("next called = %v, want %v", got.called, tc.wantCalled)
			}
			for name, want := range tc.wantHeaders {
				if got := got.header.Get(name); got != want {
					t.Errorf("%s = %q, want %q", name, got, want)
				}
			}
			for _, name := range tc.wantAbsent {
				if got := got.header.Get(name); got != "" {
					t.Errorf("%s = %q, want absent", name, got)
				}
			}
			if varies := hasVary(got.header, "Origin"); varies != tc.wantVary {
				t.Errorf("Vary Origin = %v, want %v (Vary: %v)", varies, tc.wantVary, got.header.Values("Vary"))
			}
		})
	}
}

func TestSubdomainWildcard(t *testing.T) {
	cfg := &cors.Section{
		AllowedOrigins: []string{"https://*.example.com"},
		AllowedMethods: []string{"GET"},
	}

	tests := []struct {
		name        string
		origin      string
		wantAllowed bool
	}{
		{name: "one level subdomain", origin: "https://api.example.com", wantAllowed: true},
		{name: "any level subdomain", origin: "https://a.b.example.com", wantAllowed: true},
		{name: "bare domain", origin: "https://example.com", wantAllowed: false},
		{name: "suffix lookalike", origin: "https://evilexample.com", wantAllowed: false},
		{name: "empty subdomain", origin: "https://.example.com", wantAllowed: false},
		{name: "other scheme", origin: "http://api.example.com", wantAllowed: false},
		{name: "other domain", origin: "https://api.example.org", wantAllowed: false},
		{name: "case-insensitive", origin: "https://API.Example.COM", wantAllowed: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := run(t, cfg, http.MethodGet, "/resource", tc.origin, "")

			if got.status != http.StatusOK {
				t.Errorf("status = %d, want %d", got.status, http.StatusOK)
			}
			if !got.called {
				t.Error("next was not called")
			}
			allowed := got.header.Get("Access-Control-Allow-Origin") == tc.origin
			if allowed != tc.wantAllowed {
				t.Errorf("origin %q allowed = %v, want %v (header %q)",
					tc.origin, allowed, tc.wantAllowed, got.header.Get("Access-Control-Allow-Origin"))
			}
		})
	}
}

func TestOriginNotReflected(t *testing.T) {
	cfg := &cors.Section{
		AllowedOrigins:   []string{"https://app.example.com", "https://*.example.org"},
		AllowedMethods:   []string{"GET", "POST"},
		AllowCredentials: true,
	}

	// Ни один из этих Origin не в allow-list (или не является корректным
	// origin), поэтому отражать его в Access-Control-Allow-Origin нельзя.
	for _, origin := range []string{
		"https://evil.com",
		"https://evilexample.org",
		"https://app.example.com.evil.com",
		"https://evil.com/.example.org",
		"https://app.example.com/path",
		"https://user@app.example.com",
		"null",
	} {
		t.Run(origin, func(t *testing.T) {
			for _, preflight := range []bool{false, true} {
				method, requestMethod := http.MethodGet, ""
				if preflight {
					method, requestMethod = http.MethodOptions, "POST"
				}
				got := run(t, cfg, method, "/resource", origin, requestMethod)

				if v := got.header.Get("Access-Control-Allow-Origin"); v != "" {
					t.Fatalf("preflight=%v: origin %q reflected as %q", preflight, origin, v)
				}
				if v := got.header.Get("Access-Control-Allow-Credentials"); v != "" {
					t.Fatalf("preflight=%v: credentials header for %q: %q", preflight, origin, v)
				}
				if !hasVary(got.header, "Origin") {
					t.Fatalf("preflight=%v: Vary: Origin missing for %q", preflight, origin)
				}
			}
		})
	}

	// Разрешённый origin по-прежнему отражается, а wildcard-конфигурация
	// отвечает "*" и не отражает значение запроса.
	allowed := run(t, cfg, http.MethodGet, "/resource", "https://app.example.com", "")
	if v := allowed.header.Get("Access-Control-Allow-Origin"); v != "https://app.example.com" {
		t.Fatalf("allowed origin = %q", v)
	}
	any := run(t, &cors.Section{AllowedOrigins: []string{"*"}}, http.MethodGet, "/resource", "https://evil.com", "")
	if v := any.header.Get("Access-Control-Allow-Origin"); v != "*" {
		t.Fatalf("wildcard origin = %q, want *", v)
	}
}

func TestDefaultConfigDisablesCORS(t *testing.T) {
	// По умолчанию (nil или пустая секция) CORS выключен: origin не
	// отражается и preflight не получает CORS-заголовков.
	for _, cfg := range []*cors.Section{nil, {}} {
		got := run(t, cfg, http.MethodGet, "/resource", "https://app.example.com", "")
		if v := got.header.Get("Access-Control-Allow-Origin"); v != "" {
			t.Fatalf("default config reflected origin %q", v)
		}
		if !got.called {
			t.Fatal("default config must pass requests to the handler")
		}

		preflight := run(t, cfg, http.MethodOptions, "/resource", "https://app.example.com", "GET")
		if preflight.status != http.StatusNoContent || preflight.called {
			t.Fatalf("preflight: status=%d called=%v", preflight.status, preflight.called)
		}
		if v := preflight.header.Get("Access-Control-Allow-Origin"); v != "" {
			t.Fatalf("preflight reflected origin %q", v)
		}
	}
}

func TestVaryOriginAlways(t *testing.T) {
	cfg := &cors.Section{AllowedOrigins: []string{"https://app.example.com"}}

	for _, origin := range []string{"", "https://app.example.com", "https://evil.com"} {
		got := run(t, cfg, http.MethodGet, "/resource", origin, "")
		if !hasVary(got.header, "Origin") {
			t.Fatalf("origin %q: Vary: Origin missing (%v)", origin, got.header.Values("Vary"))
		}
	}
}

func TestNew(t *testing.T) {
	tests := []struct {
		name    string
		cfg     *cors.Section
		wantErr error
	}{
		{name: "nil config", cfg: nil},
		{name: "empty config", cfg: &cors.Section{}},
		{name: "wildcard without credentials", cfg: &cors.Section{AllowedOrigins: []string{"*"}}},
		{
			name:    "credentials without origins",
			cfg:     &cors.Section{AllowCredentials: true},
			wantErr: cors.ErrCredentialsWithoutOrigins,
		},
		{
			name:    "credentials with empty origins list",
			cfg:     &cors.Section{AllowedOrigins: []string{}, AllowCredentials: true},
			wantErr: cors.ErrCredentialsWithoutOrigins,
		},
		{
			name:    "credentials with blank origins",
			cfg:     &cors.Section{AllowedOrigins: []string{"", "  "}, AllowCredentials: true},
			wantErr: cors.ErrCredentialsWithoutOrigins,
		},
		{
			name:    "wildcard with credentials",
			cfg:     &cors.Section{AllowedOrigins: []string{"*"}, AllowCredentials: true},
			wantErr: cors.ErrWildcardCredentials,
		},
		{
			name: "wildcard in list with credentials",
			cfg: &cors.Section{
				AllowedOrigins:   []string{"https://app.example.com", "*"},
				AllowCredentials: true,
			},
			wantErr: cors.ErrWildcardCredentials,
		},
		{
			name: "subdomain wildcard with credentials is allowed",
			cfg: &cors.Section{
				AllowedOrigins:   []string{"https://*.example.com"},
				AllowCredentials: true,
			},
		},
		{
			name:    "multiple wildcards in pattern",
			cfg:     &cors.Section{AllowedOrigins: []string{"https://*.*.example.com"}},
			wantErr: cors.ErrInvalidOriginPattern,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c, err := cors.New(tc.cfg)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("New error = %v, want %v", err, tc.wantErr)
				}
				if c != nil {
					t.Fatalf("New returned %v along with error", c)
				}
				return
			}
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			if c == nil {
				t.Fatal("New returned nil CORS")
			}
		})
	}
}
