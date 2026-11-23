package web

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/baibeicha/flecta/config"
	"github.com/baibeicha/flecta/di"
)

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestRecoverMiddleware(t *testing.T) {
	r := NewRouter()
	r.RegisterMiddleware(MWRecover, Recover())
	r.GET("/boom", func(context.Context) error { panic("kaboom") })
	if err := r.FreezeDefault(); err != nil {
		t.Fatal(err)
	}
	rec := do(r, http.MethodGet, "/boom")
	if rec.Code != 500 {
		t.Fatalf("want 500, got %d", rec.Code)
	}
}

func TestRequestIDMiddleware(t *testing.T) {
	r := NewRouter()
	r.RegisterMiddleware(MWRequestID, RequestID())
	r.GET("/id", func(ctx context.Context) (string, error) { return RequestIDFrom(ctx), nil })
	if err := r.FreezeDefault(); err != nil {
		t.Fatal(err)
	}

	rec := do(r, http.MethodGet, "/id")
	header := rec.Header().Get("X-Request-ID")
	if header == "" {
		t.Fatal("response header missing")
	}
	if !strings.Contains(rec.Body.String(), header) {
		t.Fatalf("ctx id %q != header %q", rec.Body.String(), header)
	}

	req := httptest.NewRequest(http.MethodGet, "/id", nil)
	req.Header.Set("X-Request-ID", "fixed-id")
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Header().Get("X-Request-ID") != "fixed-id" {
		t.Fatalf("incoming id not reused")
	}

	// Некорректный клиентский идентификатор заменяется сгенерированным:
	// длина и алфавит [A-Za-z0-9._-] проверяются.
	for _, bad := range []string{
		"bad id",
		"bad\nid",
		"bad/id",
		strings.Repeat("a", maxRequestIDLen+1),
	} {
		req = httptest.NewRequest(http.MethodGet, "/id", nil)
		req.Header.Set("X-Request-ID", bad)
		rec = httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		got := rec.Header().Get("X-Request-ID")
		if got == bad || !validRequestID(got) {
			t.Fatalf("X-Request-ID %q not replaced by a valid id: %q", bad, got)
		}
	}
}

func TestValidRequestID(t *testing.T) {
	valid := []string{
		"a",
		"fixed-id",
		"ABC.123_x-9",
		strings.Repeat("a", maxRequestIDLen),
	}
	for _, id := range valid {
		if !validRequestID(id) {
			t.Fatalf("validRequestID(%q) = false", id)
		}
	}
	invalid := []string{
		"",
		"with space",
		"line\nbreak",
		"quote\"",
		"кириллица",
		strings.Repeat("a", maxRequestIDLen+1),
	}
	for _, id := range invalid {
		if validRequestID(id) {
			t.Fatalf("validRequestID(%q) = true", id)
		}
	}
}

type scopeState struct {
	n         int
	shutdowns atomic.Int64
}

func (s *scopeState) Shutdown(context.Context) error {
	s.shutdowns.Add(1)
	return nil
}

func TestScopesMiddleware(t *testing.T) {
	c := di.New()
	if err := c.Provide(di.Provider{
		Ctor:   func() *scopeState { return &scopeState{} },
		Scoped: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := c.Build(context.Background()); err != nil {
		t.Fatal(err)
	}

	r := NewRouter()
	r.RegisterMiddleware(MWScope, Scopes(c))
	r.GET("/state", func(ctx context.Context) (int, error) {
		sc := Scope(ctx)
		if sc == nil {
			return 0, BadRequest("no scope")
		}
		st, err := sc.Resolve[*scopeState]()
		if err != nil {
			return 0, err
		}
		st.n++
		return st.n, nil
	})
	if err := r.FreezeDefault(); err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 2; i++ {
		rec := do(r, http.MethodGet, "/state")
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), "1") {
			t.Fatalf("request %d: %d %s", i, rec.Code, rec.Body.String())
		}
	}
}

func TestServerEndToEnd(t *testing.T) {
	c := di.New()
	if err := c.Provide(di.Provider{Value: pingController{}}); err != nil {
		t.Fatal(err)
	}
	if err := c.Build(context.Background()); err != nil {
		t.Fatal(err)
	}

	srv := NewServer(c, &HTTPSection{Addr: "127.0.0.1:0", MaxBodyBytes: 1 << 20, ShutdownTimeout: 0}, discardLogger())
	if err := srv.Init(context.Background()); err != nil {
		t.Fatalf("init: %v", err)
	}
	defer func() { _ = srv.Shutdown(context.Background()) }()

	addr := srv.Addr()
	if addr == "" {
		t.Fatal("no listener address")
	}
	resp, err := http.Get("http://" + addr + "/ping")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"ok":"1"`) {
		t.Fatalf("response: %d %s", resp.StatusCode, body)
	}
}

func TestServerWithoutRoutes(t *testing.T) {
	c := di.New()
	if err := c.Build(context.Background()); err != nil {
		t.Fatal(err)
	}
	srv := NewServer(c, &HTTPSection{Addr: "127.0.0.1:0"}, discardLogger())
	if err := srv.Init(context.Background()); err != nil {
		t.Fatalf("init: %v", err)
	}
	if srv.Addr() != "" {
		t.Fatalf("must not listen without routes: %q", srv.Addr())
	}
	if err := srv.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// newTestServer создаёт сервер без слушателя.
func newTestServer(t *testing.T, cfg *HTTPSection) *Server {
	t.Helper()
	c := di.New()
	if err := c.Build(context.Background()); err != nil {
		t.Fatal(err)
	}
	return NewServer(c, cfg, discardLogger())
}

func TestServerTimeoutDefaults(t *testing.T) {
	srv := newTestServer(t, &HTTPSection{})

	if srv.cfg.ReadHeaderTimeout != defaultReadHeaderTimeout {
		t.Fatalf("ReadHeaderTimeout = %v, want %v", srv.cfg.ReadHeaderTimeout, defaultReadHeaderTimeout)
	}
	if srv.cfg.IdleTimeout != defaultIdleTimeout {
		t.Fatalf("IdleTimeout = %v, want %v", srv.cfg.IdleTimeout, defaultIdleTimeout)
	}
	if srv.cfg.MaxHeaderBytes != defaultMaxHeaderBytes {
		t.Fatalf("MaxHeaderBytes = %d, want %d", srv.cfg.MaxHeaderBytes, defaultMaxHeaderBytes)
	}
	// ReadTimeout/WriteTimeout намеренно не подставляются: 0 — без таймаута.
	if srv.cfg.ReadTimeout != 0 || srv.cfg.WriteTimeout != 0 {
		t.Fatalf("Read/WriteTimeout = %v/%v, want 0/0", srv.cfg.ReadTimeout, srv.cfg.WriteTimeout)
	}

	h := srv.newHTTPServer(nil)
	if h.ReadHeaderTimeout != 10*time.Second {
		t.Fatalf("http.Server.ReadHeaderTimeout = %v, want 10s", h.ReadHeaderTimeout)
	}
	if h.IdleTimeout != 60*time.Second {
		t.Fatalf("http.Server.IdleTimeout = %v, want 60s", h.IdleTimeout)
	}
	if h.MaxHeaderBytes != 64<<10 {
		t.Fatalf("http.Server.MaxHeaderBytes = %d, want 64 KiB", h.MaxHeaderBytes)
	}
	if h.ReadTimeout != 0 || h.WriteTimeout != 0 {
		t.Fatalf("http.Server Read/WriteTimeout = %v/%v, want 0/0", h.ReadTimeout, h.WriteTimeout)
	}
	if h.Handler != srv.Router() {
		t.Fatal("http.Server handler is not the router")
	}
}

// TestServerConfigDefaults проверяет дефолты секции при загрузке конфига:
// теги default должны совпадать с безопасными значениями NewServer.
func TestServerConfigDefaults(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte(`{"flecta":{"http":{}}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	l := config.New(config.WithFile(path))
	if err := l.Register(config.Section{Path: "flecta.http", Type: reflect.TypeFor[HTTPSection]()}); err != nil {
		t.Fatalf("register: %v", err)
	}
	if err := l.Load(context.Background()); err != nil {
		t.Fatalf("load: %v", err)
	}
	v, ok := l.Value(reflect.TypeFor[HTTPSection]())
	if !ok {
		t.Fatal("section not decoded")
	}
	cfg := v.(*HTTPSection)

	if cfg.ReadHeaderTimeout != defaultReadHeaderTimeout {
		t.Fatalf("config read_header_timeout = %v, want %v", cfg.ReadHeaderTimeout, defaultReadHeaderTimeout)
	}
	if cfg.IdleTimeout != defaultIdleTimeout {
		t.Fatalf("config idle_timeout = %v, want %v", cfg.IdleTimeout, defaultIdleTimeout)
	}
	if cfg.MaxHeaderBytes != defaultMaxHeaderBytes {
		t.Fatalf("config max_header_bytes = %d, want %d", cfg.MaxHeaderBytes, defaultMaxHeaderBytes)
	}
	if cfg.MaxUploadBytes != DefaultMaxUploadBytes {
		t.Fatalf("config max_upload_bytes = %d, want %d", cfg.MaxUploadBytes, DefaultMaxUploadBytes)
	}
	if cfg.MaxUploadFiles != DefaultMaxUploadFiles {
		t.Fatalf("config max_upload_files = %d, want %d", cfg.MaxUploadFiles, DefaultMaxUploadFiles)
	}
	if len(cfg.TrustedHosts) != 0 {
		t.Fatalf("config trusted_hosts = %v, want empty", cfg.TrustedHosts)
	}
	if cfg.AllowLegacyTLS {
		t.Fatal("legacy TLS must be disabled by default")
	}
	if cfg.Pprof {
		t.Fatal("pprof must be disabled by default")
	}
	if len(cfg.PprofAllowCIDR) == 0 {
		t.Fatal("pprof_allow_cidr default must not be empty")
	}
	if cfg.SecurityHeadersDisabled {
		t.Fatal("security headers must be enabled by default")
	}
	if cfg.ReadTimeout != 5*time.Second || cfg.WriteTimeout != 10*time.Second {
		t.Fatalf("config read/write_timeout = %v/%v, want 5s/10s", cfg.ReadTimeout, cfg.WriteTimeout)
	}

	// Те же значения попадают в http.Server после NewServer.
	h := NewServer(nil, cfg, discardLogger()).newHTTPServer(nil)
	if h.ReadHeaderTimeout != 10*time.Second || h.IdleTimeout != 60*time.Second || h.MaxHeaderBytes != 64<<10 {
		t.Fatalf("http.Server = %+v", h)
	}
}

func TestServerTimeoutsFromSection(t *testing.T) {
	cfg := &HTTPSection{
		ReadTimeout:       2 * time.Second,
		WriteTimeout:      3 * time.Second,
		ReadHeaderTimeout: 4 * time.Second,
		IdleTimeout:       5 * time.Second,
		MaxHeaderBytes:    8192,
	}
	h := newTestServer(t, cfg).newHTTPServer(nil)

	if h.ReadTimeout != 2*time.Second || h.WriteTimeout != 3*time.Second {
		t.Fatalf("Read/WriteTimeout = %v/%v", h.ReadTimeout, h.WriteTimeout)
	}
	if h.ReadHeaderTimeout != 4*time.Second {
		t.Fatalf("ReadHeaderTimeout = %v, want 4s", h.ReadHeaderTimeout)
	}
	if h.IdleTimeout != 5*time.Second {
		t.Fatalf("IdleTimeout = %v, want 5s", h.IdleTimeout)
	}
	if h.MaxHeaderBytes != 8192 {
		t.Fatalf("MaxHeaderBytes = %d, want 8192", h.MaxHeaderBytes)
	}
}

func TestSecurityHeaders(t *testing.T) {
	c := di.New()
	if err := c.Provide(di.Provider{Value: pingController{}}); err != nil {
		t.Fatal(err)
	}
	if err := c.Build(context.Background()); err != nil {
		t.Fatal(err)
	}

	srv := NewServer(c, &HTTPSection{Addr: "127.0.0.1:0"}, discardLogger())
	if err := srv.Init(context.Background()); err != nil {
		t.Fatalf("init: %v", err)
	}
	defer func() { _ = srv.Shutdown(context.Background()) }()

	want := map[string]string{
		"X-Content-Type-Options":     "nosniff",
		"Referrer-Policy":            "no-referrer",
		"X-Frame-Options":            "DENY",
		"Cross-Origin-Opener-Policy": "same-origin",
	}

	for _, path := range []string{"/ping", "/missing"} {
		resp, err := http.Get("http://" + srv.Addr() + path)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		_ = resp.Body.Close()
		for name, value := range want {
			if got := resp.Header.Get(name); got != value {
				t.Fatalf("%s: %s = %q, want %q", path, name, got, value)
			}
		}
		// HSTS только на TLS: plaintext-ответ его не выставляет.
		if got := resp.Header.Get("Strict-Transport-Security"); got != "" {
			t.Fatalf("%s: HSTS over plaintext = %q, want empty", path, got)
		}
	}
}

func TestSecurityHeadersMiddleware(t *testing.T) {
	r := NewRouter()
	r.RegisterMiddleware(MWSecurityHeaders, SecurityHeaders())
	r.GET("/ok", func(context.Context) error { return nil })
	if err := r.FreezeDefault(); err != nil {
		t.Fatal(err)
	}

	want := map[string]string{
		"X-Content-Type-Options":     "nosniff",
		"Referrer-Policy":            "no-referrer",
		"X-Frame-Options":            "DENY",
		"Cross-Origin-Opener-Policy": "same-origin",
	}
	for _, path := range []string{"/ok", "/missing"} {
		rec := do(r, http.MethodGet, path)
		for name, value := range want {
			if got := rec.Header().Get(name); got != value {
				t.Fatalf("%s: %s = %q, want %q", path, name, got, value)
			}
		}
	}
}

func TestSecurityHeadersHSTS(t *testing.T) {
	handler := SecurityHeaders()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// TLS-соединение: HSTS выставляется.
	tlsReq := httptest.NewRequest(http.MethodGet, "/", nil)
	tlsReq.TLS = &tls.ConnectionState{Version: tls.VersionTLS13}
	tlsRec := httptest.NewRecorder()
	handler.ServeHTTP(tlsRec, tlsReq)
	if got := tlsRec.Header().Get("Strict-Transport-Security"); got != hstsValue {
		t.Fatalf("HSTS over TLS = %q, want %q", got, hstsValue)
	}

	// Plaintext: HSTS не выставляется.
	plainRec := httptest.NewRecorder()
	handler.ServeHTTP(plainRec, httptest.NewRequest(http.MethodGet, "/", nil))
	if got := plainRec.Header().Get("Strict-Transport-Security"); got != "" {
		t.Fatalf("HSTS over plaintext = %q, want empty", got)
	}
}

func TestSecurityHeadersChain(t *testing.T) {
	srv := newTestServer(t, &HTTPSection{})

	ids := srv.Router().Middlewares()
	index := func(id string) int {
		for i, v := range ids {
			if v == id {
				return i
			}
		}
		return -1
	}
	recoverIdx, headersIdx, requestIDIdx := index(MWRecover), index(MWSecurityHeaders), index(MWRequestID)
	if recoverIdx < 0 || headersIdx != recoverIdx+1 || requestIDIdx != headersIdx+1 {
		t.Fatalf("middleware order = %v, want recover, %s, request-id", ids, MWSecurityHeaders)
	}
}

func TestSecurityHeadersDisabled(t *testing.T) {
	srv := newTestServer(t, &HTTPSection{SecurityHeadersDisabled: true})
	for _, id := range srv.Router().Middlewares() {
		if id == MWSecurityHeaders {
			t.Fatalf("security-headers must be disabled: %v", srv.Router().Middlewares())
		}
	}

	r := NewRouter()
	r.GET("/ok", func(context.Context) error { return nil })
	if err := r.FreezeDefault(); err != nil {
		t.Fatal(err)
	}
	if got := do(r, http.MethodGet, "/ok").Header().Get("X-Content-Type-Options"); got != "" {
		t.Fatalf("header without middleware = %q", got)
	}
}

func TestGlobalMiddlewareRegistration(t *testing.T) {
	ResetMiddlewareRegistry()
	t.Cleanup(ResetMiddlewareRegistry)

	RegisterMiddleware("custom", func(next http.Handler) http.Handler { return next }, After(MWScope))
	RegisterMiddleware("first", func(next http.Handler) http.Handler { return next }, Before(MWRecover))

	c := di.New()
	if err := c.Build(context.Background()); err != nil {
		t.Fatal(err)
	}
	srv := NewServer(c, &HTTPSection{}, discardLogger())
	ids := srv.Router().Middlewares()

	index := func(id string) int {
		for i, v := range ids {
			if v == id {
				return i
			}
		}
		return -1
	}
	if index("first") != 0 {
		t.Fatalf("Before(MWRecover) violated: %v", ids)
	}
	if index("custom") != index(MWScope)+1 {
		t.Fatalf("After(MWScope) violated: %v", ids)
	}
}

type pingController struct{}

func (pingController) Routes(r *Router) {
	r.GET("/ping", func(context.Context) (map[string]string, error) {
		return map[string]string{"ok": "1"}, nil
	})
}

type headerProvider struct{}

func (headerProvider) Middleware() Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Provider", "1")
			next.ServeHTTP(w, r)
		})
	}
}

func TestServerAppliesMiddlewareProviders(t *testing.T) {
	c := di.New()
	if err := c.Provide(di.Provider{Value: pingController{}}); err != nil {
		t.Fatal(err)
	}
	if err := c.Provide(di.Provider{Value: headerProvider{}}); err != nil {
		t.Fatal(err)
	}
	if err := c.Build(context.Background()); err != nil {
		t.Fatal(err)
	}

	srv := NewServer(c, &HTTPSection{Addr: "127.0.0.1:0"}, discardLogger())
	if err := srv.Init(context.Background()); err != nil {
		t.Fatalf("init: %v", err)
	}
	defer func() { _ = srv.Shutdown(context.Background()) }()

	// глобальный middleware компонента применяется и к 404
	resp, err := http.Get("http://" + srv.Addr() + "/missing")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.Header.Get("X-Provider") != "1" {
		t.Fatalf("provider middleware not applied: %v", resp.Header)
	}
}

// providerA/B/C — провайдеры с разными приоритетами для проверки порядка.
type providerA struct{ mw Middleware }

func (p providerA) Middleware() Middleware  { return p.mw }
func (providerA) MiddlewarePriority() int   { return 10 }
func (providerA) MiddlewareAfterAuth() bool { return false }

type providerB struct {
	mw        Middleware
	afterAuth bool
}

func (p providerB) Middleware() Middleware    { return p.mw }
func (providerB) MiddlewarePriority() int     { return 20 }
func (p providerB) MiddlewareAfterAuth() bool { return p.afterAuth }

type providerC struct{ mw Middleware }

func (p providerC) Middleware() Middleware  { return p.mw }
func (providerC) MiddlewarePriority() int   { return 30 }
func (providerC) MiddlewareAfterAuth() bool { return false }

func noopProviderMiddleware(next http.Handler) http.Handler { return next }

// TestMiddlewareProviderOrder проверяет, что провайдеры вставляются по
// возрастанию MiddlewarePriority (меньше — снаружи), а провайдеры после auth
// (и все следующие по приоритету) оказываются внутри MWAuth.
func TestMiddlewareProviderOrder(t *testing.T) {
	newServer := func(t *testing.T, withAuth, afterAuth bool) *Server {
		t.Helper()
		ResetMiddlewareRegistry()
		t.Cleanup(ResetMiddlewareRegistry)

		c := di.New()
		provide := func(p di.Provider) {
			t.Helper()
			if err := c.Provide(p); err != nil {
				t.Fatal(err)
			}
		}
		provide(di.Provider{Value: providerC{mw: noopProviderMiddleware}})
		provide(di.Provider{Value: providerA{mw: noopProviderMiddleware}})
		provide(di.Provider{Value: providerB{mw: noopProviderMiddleware, afterAuth: afterAuth}})
		if err := c.Build(context.Background()); err != nil {
			t.Fatal(err)
		}

		srv := NewServer(c, &HTTPSection{Addr: "127.0.0.1:0"}, discardLogger())
		if withAuth {
			srv.Router().RegisterMiddleware(MWAuth, func(next http.Handler) http.Handler { return next })
		}
		if err := srv.Init(context.Background()); err != nil {
			t.Fatalf("init: %v", err)
		}
		t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })
		return srv
	}

	index := func(ids []string, id string) int {
		for i, v := range ids {
			if v == id {
				return i
			}
		}
		return -1
	}

	t.Run("ascending before auth", func(t *testing.T) {
		srv := newServer(t, true, false)
		ids := srv.Router().Middlewares()
		a, b, auth := index(ids, "provider-0"), index(ids, "provider-1"), index(ids, MWAuth)
		if a < 0 || b < 0 || auth < 0 || !(a < b && b < auth) {
			t.Fatalf("provider order = %v, want provider-0 < provider-1 < %s", ids, MWAuth)
		}
	})

	t.Run("subject provider inside auth", func(t *testing.T) {
		srv := newServer(t, true, true)
		ids := srv.Router().Middlewares()
		a, b, c, auth := index(ids, "provider-0"), index(ids, "provider-1"), index(ids, "provider-2"), index(ids, MWAuth)
		if a < 0 || b < 0 || c < 0 || auth < 0 {
			t.Fatalf("missing provider in %v", ids)
		}
		if !(a < auth && auth < b && b < c) {
			t.Fatalf("provider order = %v, want provider-0 < %s < provider-1 < provider-2", ids, MWAuth)
		}
	})

	t.Run("without auth ascending after body limit", func(t *testing.T) {
		srv := newServer(t, false, true)
		ids := srv.Router().Middlewares()
		limit, a, b, c := index(ids, MWBodyLimit), index(ids, "provider-0"), index(ids, "provider-1"), index(ids, "provider-2")
		if limit < 0 || a < 0 || b < 0 || c < 0 {
			t.Fatalf("missing middleware in %v", ids)
		}
		if !(limit < a && a < b && b < c) {
			t.Fatalf("provider order = %v, want %s < provider-0 < provider-1 < provider-2", ids, MWBodyLimit)
		}
	})
}

func TestServerPprof(t *testing.T) {
	c := di.New()
	if err := c.Build(context.Background()); err != nil {
		t.Fatal(err)
	}
	srv := NewServer(c, &HTTPSection{Addr: "127.0.0.1:0", Pprof: true}, discardLogger())
	if err := srv.Init(context.Background()); err != nil {
		t.Fatalf("init: %v", err)
	}
	defer func() { _ = srv.Shutdown(context.Background()) }()

	resp, err := http.Get("http://" + srv.Addr() + "/debug/pprof/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(body), "goroutine") {
		t.Fatalf("pprof: %d %.200s", resp.StatusCode, body)
	}
}

// selfSignedCert пишет в dir самоподписанный сертификат и ключ в PEM.
func selfSignedCert(t *testing.T, dir string) (certFile, keyFile string) {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "flecta.test"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              []string{"localhost"},
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}

	certFile = filepath.Join(dir, "cert.pem")
	keyFile = filepath.Join(dir, "key.pem")
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	if err := os.WriteFile(certFile, certPEM, 0o600); err != nil {
		t.Fatalf("write cert: %v", err)
	}
	if err := os.WriteFile(keyFile, keyPEM, 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	return certFile, keyFile
}

func TestServerPprofInBasePath(t *testing.T) {
	c := di.New()
	if err := c.Build(context.Background()); err != nil {
		t.Fatal(err)
	}
	srv := NewServer(c, &HTTPSection{Addr: "127.0.0.1:0", Pprof: true, BasePath: "/api"}, discardLogger())
	if err := srv.Init(context.Background()); err != nil {
		t.Fatalf("init: %v", err)
	}
	defer func() { _ = srv.Shutdown(context.Background()) }()

	// pprof монтируется внутри BasePath.
	resp, err := http.Get("http://" + srv.Addr() + "/api/debug/pprof/")
	if err != nil {
		t.Fatalf("pprof under base path: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "goroutine") {
		t.Fatalf("pprof under base path: %d %.200s", resp.StatusCode, body)
	}

	// Именованный профиль тоже доступен через BasePath.
	resp, err = http.Get("http://" + srv.Addr() + "/api/debug/pprof/goroutine?debug=1")
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "goroutine profile") {
		t.Fatalf("named profile: %d %.200s", resp.StatusCode, body)
	}

	// В корне роутера маршрута нет.
	resp, err = http.Get("http://" + srv.Addr() + "/debug/pprof/")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("pprof outside base path: %d, want 404", resp.StatusCode)
	}
}

func TestServerPprofCIDRDenied(t *testing.T) {
	c := di.New()
	if err := c.Build(context.Background()); err != nil {
		t.Fatal(err)
	}
	srv := NewServer(c, &HTTPSection{
		Addr:           "127.0.0.1:0",
		Pprof:          true,
		PprofAllowCIDR: []string{"203.0.113.0/24"},
	}, discardLogger())
	if err := srv.Init(context.Background()); err != nil {
		t.Fatalf("init: %v", err)
	}
	defer func() { _ = srv.Shutdown(context.Background()) }()

	resp, err := http.Get("http://" + srv.Addr() + "/debug/pprof/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(body), "forbidden") {
		t.Fatalf("pprof outside allowlist: %d %.100s, want 403", resp.StatusCode, body)
	}
}

func TestParsePprofNets(t *testing.T) {
	nets, err := parsePprofNets(nil)
	if err != nil {
		t.Fatalf("defaults: %v", err)
	}
	if len(nets) == 0 {
		t.Fatal("default pprof networks are empty")
	}
	for _, raw := range []string{"127.0.0.0/8", "10.0.0.0/8", "::1/128"} {
		prefix, err := netip.ParsePrefix(raw)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, p := range nets {
			if p == prefix.Masked() {
				found = true
			}
		}
		if !found {
			t.Fatalf("default pprof networks do not include %s: %v", raw, nets)
		}
	}
	if _, err := parsePprofNets([]string{" 10.0.0.0/8 ", ""}); err != nil {
		t.Fatalf("explicit list: %v", err)
	}
	if _, err := parsePprofNets([]string{"nope"}); err == nil {
		t.Fatal("invalid CIDR must be an error")
	}
}

func TestServerTLS(t *testing.T) {
	c := di.New()
	if err := c.Provide(di.Provider{Value: pingController{}}); err != nil {
		t.Fatal(err)
	}
	if err := c.Build(context.Background()); err != nil {
		t.Fatal(err)
	}

	certFile, keyFile := selfSignedCert(t, t.TempDir())
	srv := NewServer(c, &HTTPSection{Addr: "127.0.0.1:0", TLSCert: certFile, TLSKey: keyFile}, discardLogger())
	if err := srv.Init(context.Background()); err != nil {
		t.Fatalf("init: %v", err)
	}
	defer func() { _ = srv.Shutdown(context.Background()) }()

	tr := &http.Transport{
		TLSClientConfig:   &tls.Config{InsecureSkipVerify: true},
		ForceAttemptHTTP2: true,
	}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, Timeout: 5 * time.Second}

	resp, err := client.Get("https://" + srv.Addr() + "/ping")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"ok":"1"`) {
		t.Fatalf("response: %d %s", resp.StatusCode, body)
	}
	if resp.TLS == nil {
		t.Fatal("connection is not TLS")
	}
	if resp.TLS.Version < tls.VersionTLS12 {
		t.Fatalf("tls version = %x, want >= 1.2", resp.TLS.Version)
	}
	if got := resp.Header.Get("Strict-Transport-Security"); got != hstsValue {
		t.Fatalf("HSTS = %q, want %q", got, hstsValue)
	}
	// ServeTLS включает HTTP/2 автоматически.
	if resp.ProtoMajor != 2 {
		t.Fatalf("protocol = %s, want HTTP/2", resp.Proto)
	}
}

func TestTLSSettings(t *testing.T) {
	c := di.New()
	if err := c.Build(context.Background()); err != nil {
		t.Fatal(err)
	}
	certFile, keyFile := selfSignedCert(t, t.TempDir())

	srv := NewServer(c, &HTTPSection{TLSCert: certFile, TLSKey: keyFile, TLSMinVersion: "1.3"}, discardLogger())
	conf, err := srv.tlsSettings()
	if err != nil {
		t.Fatalf("tlsSettings: %v", err)
	}
	if conf == nil {
		t.Fatal("tls config is nil")
	}
	if conf.MinVersion != tls.VersionTLS13 {
		t.Fatalf("MinVersion = %x, want 1.3", conf.MinVersion)
	}
	if len(conf.Certificates) != 1 {
		t.Fatalf("certificates = %d, want 1", len(conf.Certificates))
	}

	plain := NewServer(c, &HTTPSection{}, discardLogger())
	if plain.cfg.TLSMinVersion != defaultTLSMinVersion {
		t.Fatalf("default tls version = %q, want %q", plain.cfg.TLSMinVersion, defaultTLSMinVersion)
	}
	if conf, err := plain.tlsSettings(); err != nil || conf != nil {
		t.Fatalf("tlsSettings without cert/key = %v, %v; want nil, nil", conf, err)
	}

	versions := map[string]uint16{
		"":         tls.VersionTLS12,
		"1.2":      tls.VersionTLS12,
		"TLS1.2":   tls.VersionTLS12,
		" tls1.3 ": tls.VersionTLS13,
		"1.1":      tls.VersionTLS11,
		"1.0":      tls.VersionTLS10,
	}
	for in, want := range versions {
		got, err := parseTLSVersion(in)
		if err != nil {
			t.Fatalf("parseTLSVersion(%q): %v", in, err)
		}
		if got != want {
			t.Fatalf("parseTLSVersion(%q) = %x, want %x", in, got, want)
		}
	}
	if _, err := parseTLSVersion("2.0"); err == nil {
		t.Fatal("parseTLSVersion(2.0) must fail")
	}
}

func TestServerLegacyTLSRequiresOptIn(t *testing.T) {
	c := di.New()
	if err := c.Build(context.Background()); err != nil {
		t.Fatal(err)
	}
	certFile, keyFile := selfSignedCert(t, t.TempDir())

	legacy := &HTTPSection{TLSCert: certFile, TLSKey: keyFile, TLSMinVersion: "1.1"}
	srv := NewServer(c, legacy, discardLogger())
	if _, err := srv.tlsSettings(); err == nil {
		t.Fatal("TLS 1.1 without allow_legacy_tls must be an error")
	}

	legacy.AllowLegacyTLS = true
	var logs bytes.Buffer
	srv = NewServer(c, legacy, slog.New(slog.NewTextHandler(&logs, nil)))
	conf, err := srv.tlsSettings()
	if err != nil {
		t.Fatalf("tlsSettings with allow_legacy_tls: %v", err)
	}
	if conf == nil || conf.MinVersion != tls.VersionTLS11 {
		t.Fatalf("MinVersion = %v, want TLS 1.1", conf)
	}
	if !strings.Contains(logs.String(), "insecure TLS") {
		t.Fatalf("legacy TLS must be logged as a warning: %s", logs.String())
	}

	// Без опции минимум остаётся 1.2.
	modern := NewServer(c, &HTTPSection{TLSCert: certFile, TLSKey: keyFile}, discardLogger())
	conf, err = modern.tlsSettings()
	if err != nil {
		t.Fatalf("tlsSettings default: %v", err)
	}
	if conf == nil || conf.MinVersion != tls.VersionTLS12 {
		t.Fatalf("default MinVersion = %v, want TLS 1.2", conf)
	}
}

func TestServerConfigErrors(t *testing.T) {
	newServer := func(cfg *HTTPSection) *Server {
		t.Helper()
		c := di.New()
		if err := c.Build(context.Background()); err != nil {
			t.Fatal(err)
		}
		return NewServer(c, cfg, discardLogger())
	}
	dir := t.TempDir()
	certFile, keyFile := selfSignedCert(t, dir)

	tests := []struct {
		name string
		cfg  *HTTPSection
	}{
		{"cert without key", &HTTPSection{Addr: "127.0.0.1:0", TLSCert: certFile}},
		{"key without cert", &HTTPSection{Addr: "127.0.0.1:0", TLSKey: keyFile}},
		{"missing files", &HTTPSection{
			Addr:    "127.0.0.1:0",
			TLSCert: filepath.Join(dir, "absent.pem"),
			TLSKey:  filepath.Join(dir, "absent.key"),
		}},
		{"unknown tls version", &HTTPSection{Addr: "127.0.0.1:0", TLSMinVersion: "1.5"}},
		{"legacy tls without opt-in", &HTTPSection{Addr: "127.0.0.1:0", TLSMinVersion: "1.0", TLSCert: certFile, TLSKey: keyFile}},
		{"invalid trusted proxy", &HTTPSection{Addr: "127.0.0.1:0", TrustedProxies: []string{"nope"}}},
		{"invalid pprof cidr", &HTTPSection{Addr: "127.0.0.1:0", Pprof: true, PprofAllowCIDR: []string{"not-a-cidr"}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := newServer(tc.cfg)
			if err := srv.Init(context.Background()); err == nil {
				t.Fatal("Init() error = nil, want config error")
			}
			if addr := srv.Addr(); addr != "" {
				t.Fatalf("server must not listen, addr = %q", addr)
			}
			if err := srv.Shutdown(context.Background()); err != nil {
				t.Fatalf("shutdown: %v", err)
			}
		})
	}
}

func TestClientIP(t *testing.T) {
	mw, err := TrustedProxies([]string{"10.0.0.0/8", "192.0.2.10", "::1"})
	if err != nil {
		t.Fatalf("TrustedProxies: %v", err)
	}
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, ClientIP(r.Context()))
	}))

	request := func(remoteAddr string, xff ...string) *http.Request {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = remoteAddr
		for _, v := range xff {
			req.Header.Add("X-Forwarded-For", v)
		}
		return req
	}
	do := func(req *http.Request) string {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Body.String()
	}

	tests := []struct {
		name       string
		remoteAddr string
		xff        []string
		want       string
	}{
		{"xff ignored without trust", "203.0.113.9:1234", []string{"198.51.100.1"}, "203.0.113.9"},
		{"xff accepted from trusted peer", "10.1.2.3:1234", []string{"198.51.100.1"}, "198.51.100.1"},
		{"chain walks from nearest hop", "10.1.2.3:1234", []string{"198.51.100.7, 10.2.2.2"}, "198.51.100.7"},
		{"spoofed head is not trusted", "10.1.2.3:1234", []string{"198.51.100.99, 198.51.100.7"}, "198.51.100.7"},
		{"all hops trusted", "10.1.2.3:1234", []string{"10.9.9.9, 10.2.2.2"}, "10.9.9.9"},
		{"multiple headers", "10.1.2.3:1234", []string{"198.51.100.7", "10.2.2.2"}, "198.51.100.7"},
		{"single trusted ip", "192.0.2.10:80", []string{"198.51.100.7"}, "198.51.100.7"},
		{"ipv6 trusted peer", "[::1]:1234", []string{"198.51.100.7"}, "198.51.100.7"},
		{"ipv6 client", "10.1.2.3:1234", []string{"2001:db8::1"}, "2001:db8::1"},
		{"unparsable xff entry", "10.1.2.3:1234", []string{"not-an-ip"}, "10.1.2.3"},
		{"empty remote addr", "", []string{"198.51.100.7"}, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := do(request(tc.remoteAddr, tc.xff...)); got != tc.want {
				t.Fatalf("ClientIP = %q, want %q", got, tc.want)
			}
		})
	}

	if got := ClientIP(context.Background()); got != "" {
		t.Fatalf("ClientIP(background) = %q, want empty", got)
	}
	// Запрос есть, доверенных прокси нет: X-Forwarded-For игнорируется.
	plain := request("203.0.113.9:1234", "198.51.100.1")
	if got := ClientIP(WithRequest(context.Background(), plain)); got != "203.0.113.9" {
		t.Fatalf("ClientIP without trust = %q, want %q", got, "203.0.113.9")
	}
}

func TestTrustedHostsMiddleware(t *testing.T) {
	handler := TrustedHosts([]string{"good.example", "*.wild.example", "example.org:8080"})(
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))

	tests := []struct {
		host string
		want int
	}{
		{"good.example", http.StatusOK},
		{"GOOD.example:8443", http.StatusOK},
		{"good.example.", http.StatusOK},
		{"api.wild.example", http.StatusOK},
		{"a.b.wild.example", http.StatusOK},
		{"wild.example", http.StatusBadRequest},
		{"evil.example", http.StatusBadRequest},
		{"example.org", http.StatusOK},
		{"example.org:9999", http.StatusOK},
		{"", http.StatusBadRequest},
		{"[::1]:8080", http.StatusBadRequest},
	}
	for _, tc := range tests {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Host = tc.host
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Fatalf("Host %q: status = %d, want %d", tc.host, rec.Code, tc.want)
		}
	}
}

func TestTrustedHostsDisabled(t *testing.T) {
	for _, hosts := range [][]string{nil, {}, {"", " "}} {
		handler := TrustedHosts(hosts)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Host = "evil.example"
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("hosts %v: status = %d, want 200", hosts, rec.Code)
		}
	}
}

func TestServerTrustedHosts(t *testing.T) {
	c := di.New()
	if err := c.Provide(di.Provider{Value: pingController{}}); err != nil {
		t.Fatal(err)
	}
	if err := c.Build(context.Background()); err != nil {
		t.Fatal(err)
	}

	srv := NewServer(c, &HTTPSection{
		Addr:         "127.0.0.1:0",
		TrustedHosts: []string{"good.example"},
	}, discardLogger())
	if err := srv.Init(context.Background()); err != nil {
		t.Fatalf("init: %v", err)
	}
	defer func() { _ = srv.Shutdown(context.Background()) }()

	get := func(host string) int {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, "http://"+srv.Addr()+"/ping", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = host
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("host %q: %v", host, err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}

	if got := get("good.example"); got != http.StatusOK {
		t.Fatalf("trusted host: %d, want 200", got)
	}
	if got := get("evil.example"); got != http.StatusBadRequest {
		t.Fatalf("untrusted host: %d, want 400", got)
	}
}

func TestTrustedProxiesValidation(t *testing.T) {
	if _, err := TrustedProxies([]string{"10.0.0.0/8", "definitely-not-an-ip"}); err == nil {
		t.Fatal("invalid trusted proxy must be an error")
	}
	mw, err := TrustedProxies([]string{" 10.0.0.0/8 ", "", "192.0.2.10", "2001:db8::/32"})
	if err != nil {
		t.Fatalf("TrustedProxies: %v", err)
	}
	if mw == nil {
		t.Fatal("TrustedProxies returned nil middleware")
	}
	if _, err := TrustedProxies(nil); err != nil {
		t.Fatalf("TrustedProxies(nil): %v", err)
	}
}

func TestSecurityHeadersCSP(t *testing.T) {
	r := NewRouter()
	r.RegisterMiddleware(MWSecurityHeaders, SecurityHeadersWithCSP("default-src 'none'"))
	r.GET("/csp", func(context.Context) error { return nil })
	if err := r.FreezeDefault(); err != nil {
		t.Fatal(err)
	}
	rec := do(r, http.MethodGet, "/csp")
	if got := rec.Header().Get("Content-Security-Policy"); got != "default-src 'none'" {
		t.Fatalf("CSP = %q", got)
	}

	// Без политики заголовок не выставляется (opt-in).
	r2 := NewRouter()
	r2.RegisterMiddleware(MWSecurityHeaders, SecurityHeaders())
	r2.GET("/", func(context.Context) error { return nil })
	if err := r2.FreezeDefault(); err != nil {
		t.Fatal(err)
	}
	rec = do(r2, http.MethodGet, "/")
	if got := rec.Header().Get("Content-Security-Policy"); got != "" {
		t.Fatalf("CSP must be empty without opt-in, got %q", got)
	}
}
