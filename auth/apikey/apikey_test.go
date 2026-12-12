package apikey

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/auth"
	"github.com/baibeicha/flecta/di"
	"github.com/baibeicha/flecta/web"
)

const testAuthSecret = "0123456789abcdef0123456789abcdef"

// TestMain убирает из вывода тестов предупреждение загрузчика конфига о
// том, что файлов нет (тесты собирают граф программными оверрайдами).
func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(m.Run())
}

var authOnce sync.Once

// newAuthApp собирает минимальный граф flecta с включённым auth. Он нужен
// только для успешной проверки ключа: auth.Set требует scoped-компонент
// авторизации, который регистрирует auth.Enable.
func newAuthApp(t *testing.T) *flecta.App {
	t.Helper()
	authOnce.Do(func() { auth.Enable() })
	app := flecta.New(
		flecta.Set("flecta.auth.secret", testAuthSecret),
		flecta.Set("flecta.auth.issuer", "apikey-test"),
		flecta.WithLogger(slog.New(slog.DiscardHandler)),
	)
	ctx := context.Background()
	if err := app.Build(ctx); err != nil {
		t.Fatalf("build auth app: %v", err)
	}
	t.Cleanup(func() { _ = app.Close(context.WithoutCancel(ctx)) })
	return app
}

// seen — что увидел терминальный хендлер.
type seen struct {
	called        bool
	authenticated bool
	subject       string
	token         string
	roles         []string
	scopes        []string
	exp           time.Time
	hasAdmin      bool
	hasRead       bool
}

func capture(s *seen) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.called = true
		az := auth.From(r.Context())
		s.authenticated = az.Authenticated()
		s.subject = az.Subject()
		s.token = az.Token()
		s.exp = az.Expires()
		s.hasAdmin = az.Has("role:admin")
		s.hasRead = az.Has("scope:read")
		if p := az.Principal(); p != nil {
			s.roles = append([]string(nil), p.Roles...)
			s.scopes = append([]string(nil), p.Scopes...)
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

func serveWithScope(app *flecta.App, mw web.Middleware, term http.Handler, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h := web.Scopes(app.Container())(mw(term))
	h.ServeHTTP(rec, req)
	return rec
}

func serveDirect(mw web.Middleware, term http.Handler, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	mw(term).ServeHTTP(rec, req)
	return rec
}

func apiKeyRequest(header, value string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, "/private", nil)
	if header != "" && value != "" {
		req.Header.Set(header, value)
	}
	return req
}

func errorMessage(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var payload struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode error body %q: %v", rec.Body.String(), err)
	}
	return payload.Error
}

func corruptSecret(s string) string {
	b := []byte(s)
	if b[len(b)-1] == 'A' {
		b[len(b)-1] = 'B'
	} else {
		b[len(b)-1] = 'A'
	}
	return string(b)
}

func TestIssueAndAuthenticate(t *testing.T) {
	app := newAuthApp(t)
	store := NewMemoryStore()
	a, err := New(store, &Section{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()

	id, secret, err := a.Issue(ctx, "deploy-bot", []string{"admin"}, []string{"read", "write"}, time.Hour)
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if id == "" {
		t.Fatal("empty id")
	}
	rawID, err := hex.DecodeString(id)
	if err != nil || len(rawID) != idBytes {
		t.Fatalf("id %q is not %d-byte hex: %v", id, idBytes, err)
	}
	rawSecret, err := base64.RawURLEncoding.DecodeString(secret)
	if err != nil || len(rawSecret) != secretBytes {
		t.Fatalf("secret is not %d-byte base64url: %v", secretBytes, err)
	}

	k, err := store.GetByID(ctx, id)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if k.Hash != hashSecret(secret) {
		t.Fatalf("stored hash %q does not match sha256(secret)", k.Hash)
	}
	if k.Hash == secret || strings.Contains(k.Hash, secret) {
		t.Fatal("store must contain only the secret hash, not the secret")
	}
	if k.Name != "deploy-bot" || !equalStrings(k.Roles, []string{"admin"}) || !equalStrings(k.Scopes, []string{"read", "write"}) {
		t.Fatalf("stored key = %+v", k)
	}
	if k.CreatedAt.IsZero() || k.Revoked || k.ExpiresAt.IsZero() {
		t.Fatalf("key timestamps/state = %+v", k)
	}

	key := keyPrefix + id + "_" + secret
	s := &seen{}
	rec := serveWithScope(app, a.Middleware(), capture(s), apiKeyRequest(defaultHeader, key))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("authenticated request status = %d, body = %s", rec.Code, rec.Body)
	}
	if !s.called || !s.authenticated {
		t.Fatalf("principal not set: %+v", s)
	}
	if want := "apikey:" + id; s.subject != want || s.token != want {
		t.Fatalf("subject/token = %q/%q, want %q", s.subject, s.token, want)
	}
	if !equalStrings(s.roles, []string{"admin"}) || !equalStrings(s.scopes, []string{"read", "write"}) {
		t.Fatalf("roles/scopes = %v/%v", s.roles, s.scopes)
	}
	if !s.hasAdmin || !s.hasRead {
		t.Fatalf("authorities not exposed: admin=%v read=%v", s.hasAdmin, s.hasRead)
	}
	if !s.exp.Equal(k.ExpiresAt) {
		t.Fatalf("principal exp = %v, want %v", s.exp, k.ExpiresAt)
	}

	// В формате ключа secret идёт после второго '_' — base64url может сам
	// содержать '_', и разбор не должен обрезать его.
	if _, parsedSecret, ok := parseKey(key); !ok || parsedSecret != secret {
		t.Fatalf("parseKey(%q) = %q, %v", key, parsedSecret, ok)
	}
}

func TestAuthenticateBadSecret(t *testing.T) {
	store := NewMemoryStore()
	a, _ := New(store, &Section{})
	id, secret, err := a.Issue(context.Background(), "k", nil, nil, time.Hour)
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	bad := keyPrefix + id + "_" + corruptSecret(secret)
	s := &seen{}
	rec := serveDirect(a.Middleware(), capture(s), apiKeyRequest(defaultHeader, bad))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
	if msg := errorMessage(t, rec); msg != "invalid api key" {
		t.Fatalf("message = %q", msg)
	}
	if s.called {
		t.Fatal("next handler must not be called")
	}
}

func TestAuthenticateRevoked(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	a, _ := New(store, &Section{})
	id, secret, err := a.Issue(ctx, "k", nil, nil, time.Hour)
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if err := store.Revoke(ctx, id); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	s := &seen{}
	rec := serveDirect(a.Middleware(), capture(s), apiKeyRequest(defaultHeader, keyPrefix+id+"_"+secret))
	if rec.Code != http.StatusUnauthorized || errorMessage(t, rec) != "invalid api key" {
		t.Fatalf("revoked key: %d %s", rec.Code, rec.Body)
	}
	if s.called {
		t.Fatal("next handler must not be called")
	}
}

func TestAuthenticateExpired(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	a, _ := New(store, &Section{})
	id, secret, err := a.Issue(ctx, "k", nil, nil, time.Millisecond)
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	time.Sleep(5 * time.Millisecond)
	s := &seen{}
	rec := serveDirect(a.Middleware(), capture(s), apiKeyRequest(defaultHeader, keyPrefix+id+"_"+secret))
	if rec.Code != http.StatusUnauthorized || errorMessage(t, rec) != "invalid api key" {
		t.Fatalf("expired key: %d %s", rec.Code, rec.Body)
	}
	if s.called {
		t.Fatal("next handler must not be called")
	}
}

func TestAuthenticateNoExpiry(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	a, _ := New(store, &Section{})
	id, _, err := a.Issue(ctx, "k", nil, nil, 0)
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	k, err := store.GetByID(ctx, id)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if !k.ExpiresAt.IsZero() {
		t.Fatalf("ttl=0 must mean no expiry, got %v", k.ExpiresAt)
	}
	if _, _, err := a.Issue(ctx, "bad", nil, nil, -time.Second); err == nil {
		t.Fatal("negative ttl must be rejected")
	}
}

func TestMissingHeaderPassesThrough(t *testing.T) {
	store := NewMemoryStore()
	a, _ := New(store, &Section{})
	for _, header := range []string{"", defaultHeader, "X-Other"} {
		t.Run("header="+header, func(t *testing.T) {
			s := &seen{}
			var req *http.Request
			if header == "" {
				req = apiKeyRequest("", "")
			} else {
				req = apiKeyRequest(header, "")
			}
			rec := serveDirect(a.Middleware(), capture(s), req)
			if rec.Code != http.StatusNoContent {
				t.Fatalf("status = %d, want next to run", rec.Code)
			}
			if !s.called || s.authenticated {
				t.Fatalf("missing key must pass through anonymously: %+v", s)
			}
		})
	}
}

func TestInvalidKeyFormats(t *testing.T) {
	store := NewMemoryStore()
	a, _ := New(store, &Section{})
	long := strings.Repeat("a", maxKeyLen)
	cases := map[string]string{
		"no prefix":      "not-a-key",
		"prefix only":    "flk_",
		"empty id":       "flk__secret",
		"no secret":      "flk_" + strings.Repeat("a", 32),
		"non-hex id":     "flk_xyz_secret",
		"too long":       long,
		"unknown id":     "flk_" + strings.Repeat("ab", 16) + "_secret",
		"trailing colon": "flk_" + strings.Repeat("ab", 16) + "_secret:",
	}
	for name, value := range cases {
		t.Run(name, func(t *testing.T) {
			s := &seen{}
			rec := serveDirect(a.Middleware(), capture(s), apiKeyRequest(defaultHeader, value))
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401", rec.Code)
			}
			if got := errorMessage(t, rec); got != "invalid api key" {
				t.Fatalf("message = %q", got)
			}
			if s.called {
				t.Fatal("next handler must not be called")
			}
		})
	}
}

func TestHeaderIsNotLogged(t *testing.T) {
	app := newAuthApp(t)
	store := NewMemoryStore()
	a, _ := New(store, &Section{})
	ctx := context.Background()
	id, secret, err := a.Issue(ctx, "secret-name", []string{"admin"}, nil, time.Hour)
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	key := keyPrefix + id + "_" + secret

	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(old) })

	// Невалидный ключ: middleware не должен логировать заголовок.
	bad := keyPrefix + id + "_" + corruptSecret(secret)
	rec := serveDirect(a.Middleware(), capture(&seen{}), apiKeyRequest(defaultHeader, bad))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("invalid key status = %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), secret) || strings.Contains(rec.Body.String(), bad) {
		t.Fatalf("response leaks the key: %s", rec.Body)
	}

	// Валидный ключ через полную цепочку (auth.Set) тоже ничего не логирует.
	rec = serveWithScope(app, a.Middleware(), capture(&seen{}), apiKeyRequest(defaultHeader, key))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("valid key status = %d, body = %s", rec.Code, rec.Body)
	}

	logged := buf.String()
	for _, v := range []string{secret, key, bad} {
		if strings.Contains(logged, v) {
			t.Fatalf("header/secret was logged: %q", logged)
		}
	}
}

func TestEnableRegistersAuthenticator(t *testing.T) {
	authOnce.Do(func() { auth.Enable() })
	Enable()

	build := func(t *testing.T, set ...any) *flecta.App {
		t.Helper()
		items := []any{
			flecta.Set("flecta.auth.secret", testAuthSecret),
			flecta.WithLogger(slog.New(slog.DiscardHandler)),
		}
		items = append(items, set...)
		app := flecta.New(items...)
		ctx := context.Background()
		if err := app.Build(ctx); err != nil {
			t.Fatalf("Build: %v", err)
		}
		t.Cleanup(func() { _ = app.Close(context.WithoutCancel(ctx)) })
		return app
	}

	t.Run("defaults", func(t *testing.T) {
		app := build(t)
		a, err := app.Container().Resolve[*Authenticator]()
		if err != nil {
			t.Fatalf("Resolve[*Authenticator]: %v", err)
		}
		if a == nil || a.store == nil || a.cfg == nil {
			t.Fatalf("incomplete authenticator: %+v", a)
		}
		if a.cfg.Header != defaultHeader {
			t.Fatalf("header = %q, want %q", a.cfg.Header, defaultHeader)
		}
		if _, ok := a.store.(*MemoryStore); !ok {
			t.Fatalf("store = %T, want *MemoryStore", a.store)
		}
		var _ web.MiddlewareProvider = a
		if a.MiddlewarePriority() != 6 {
			t.Fatalf("priority = %d, want 6", a.MiddlewarePriority())
		}
		if _, err := app.Container().Resolve[Store](); err != nil {
			t.Fatalf("Resolve[Store]: %v", err)
		}
	})

	t.Run("custom header", func(t *testing.T) {
		app := build(t, flecta.Set("flecta.apikey.header", "X-Custom-Key"))
		a, err := app.Container().Resolve[*Authenticator]()
		if err != nil {
			t.Fatalf("Resolve[*Authenticator]: %v", err)
		}
		if a.cfg.Header != "X-Custom-Key" {
			t.Fatalf("header = %q", a.cfg.Header)
		}
	})
}

func TestMiddlewareProviderInsertedBeforeAuth(t *testing.T) {
	c := di.New()
	a, err := New(NewMemoryStore(), &Section{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := c.Provide(di.Provider{Value: a}); err != nil {
		t.Fatalf("provide authenticator: %v", err)
	}
	if err := c.Build(context.Background()); err != nil {
		t.Fatalf("build: %v", err)
	}
	srv := web.NewServer(c, &web.HTTPSection{Addr: "127.0.0.1:0"}, slog.New(slog.DiscardHandler))
	if !srv.Router().HasMiddleware(web.MWAuth) {
		srv.Router().RegisterMiddleware(web.MWAuth, func(next http.Handler) http.Handler { return next })
	}
	if err := srv.Init(context.Background()); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })

	ids := srv.Router().Middlewares()
	idx := func(id string) int {
		for i, v := range ids {
			if v == id {
				return i
			}
		}
		return -1
	}
	provider, authIdx := idx("provider-0"), idx(web.MWAuth)
	if provider < 0 || authIdx < 0 || provider >= authIdx {
		t.Fatalf("middleware chain = %v, want provider-0 before %s", ids, web.MWAuth)
	}
}

func TestMemoryStore(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	secret := "s3cret"
	k := &Key{
		ID:        "abc123",
		Name:      "first",
		Hash:      hashSecret(secret),
		Roles:     []string{"admin"},
		Scopes:    []string{"read"},
		CreatedAt: time.Now(),
	}
	if err := store.Create(ctx, k, secret); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := store.Create(ctx, k, secret); err != ErrExists {
		t.Fatalf("duplicate Create = %v, want ErrExists", err)
	}

	got, err := store.GetByID(ctx, "abc123")
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if got.Name != "first" || got.Hash != hashSecret(secret) || !equalStrings(got.Roles, []string{"admin"}) {
		t.Fatalf("got = %+v", got)
	}
	// Хранилище отдаёт копии: изменение результата не меняет состояние.
	got.Roles[0] = "root"
	got.Revoked = true
	again, _ := store.GetByID(ctx, "abc123")
	if again.Revoked || !equalStrings(again.Roles, []string{"admin"}) {
		t.Fatalf("store was mutated through returned key: %+v", again)
	}

	if _, err := store.GetByID(ctx, "missing"); err != ErrNotFound {
		t.Fatalf("missing GetByID = %v, want ErrNotFound", err)
	}
	if err := store.Revoke(ctx, "missing"); err != ErrNotFound {
		t.Fatalf("missing Revoke = %v, want ErrNotFound", err)
	}
	if err := store.Revoke(ctx, "abc123"); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if err := store.Revoke(ctx, "abc123"); err != nil {
		t.Fatalf("idempotent Revoke: %v", err)
	}
	revoked, _ := store.GetByID(ctx, "abc123")
	if !revoked.Revoked {
		t.Fatal("key is not revoked")
	}

	list, err := store.List(ctx)
	if err != nil || len(list) != 1 || list[0].ID != "abc123" {
		t.Fatalf("List = %+v, %v", list, err)
	}

	// Store не требует, чтобы Hash уже был заполнен: если его нет, он
	// вычисляется из переданного секрета. Готовый Hash сохраняется как есть.
	computed := &Key{ID: "computed", CreatedAt: time.Now()}
	if err := store.Create(ctx, computed, "computed-secret"); err != nil {
		t.Fatalf("Create with empty hash: %v", err)
	}
	stored, err := store.GetByID(ctx, "computed")
	if err != nil || stored.Hash != hashSecret("computed-secret") {
		t.Fatalf("computed hash = %q, %v", stored.Hash, err)
	}
	explicit := &Key{ID: "explicit", Hash: "abc", CreatedAt: time.Now()}
	if err := store.Create(ctx, explicit, ""); err != nil {
		t.Fatalf("Create with explicit hash: %v", err)
	}
	if stored, _ := store.GetByID(ctx, "explicit"); stored.Hash != "abc" {
		t.Fatalf("explicit hash = %q", stored.Hash)
	}
	if err := store.Create(ctx, nil, "x"); err == nil {
		t.Fatal("nil key must be rejected")
	}
	if err := store.Create(ctx, &Key{}, "x"); err == nil {
		t.Fatal("empty id must be rejected")
	}
}

func TestNewValidation(t *testing.T) {
	if _, err := New(nil, &Section{}); err == nil {
		t.Fatal("nil store must be rejected")
	}
	if _, err := New(NewMemoryStore(), &Section{Header: "bad header"}); err == nil {
		t.Fatal("invalid header must be rejected")
	}
	a, err := New(NewMemoryStore(), &Section{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if a.cfg.Header != defaultHeader {
		t.Fatalf("default header = %q", a.cfg.Header)
	}
	// nil-секция эквивалентна пустой: заголовок по умолчанию.
	a, err = New(NewMemoryStore(), nil)
	if err != nil {
		t.Fatalf("New(nil section): %v", err)
	}
	if a.cfg.Header != defaultHeader {
		t.Fatalf("nil section header = %q", a.cfg.Header)
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// Проверяем, что SHA-256 в тесте считается от той же строки, что и в пакете:
// ловит случайное изменение схемы хэширования.
func TestHashScheme(t *testing.T) {
	secret := "abc"
	sum := sha256.Sum256([]byte(secret))
	if got, want := hashSecret(secret), hex.EncodeToString(sum[:]); got != want {
		t.Fatalf("hashSecret = %q, want %q", got, want)
	}
	if !secretMatches(hashSecret(secret), secret) {
		t.Fatal("secretMatches must accept a matching secret")
	}
	if secretMatches(hashSecret(secret), secret+"x") {
		t.Fatal("secretMatches must reject a different secret")
	}
	if secretMatches("not-hex", secret) {
		t.Fatal("malformed hash must not match")
	}
}

func TestAuthenticatorVerifyDirect(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	a, err := New(store, &Section{Header: "X-Custom-Key"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if a.Header() != "X-Custom-Key" {
		t.Fatalf("Header = %q, want X-Custom-Key", a.Header())
	}
	id, secret, err := a.Issue(ctx, "egress-svc", []string{"worker"}, []string{"openai:use"}, time.Hour)
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	p, err := a.Verify(ctx, keyPrefix+id+"_"+secret)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if p.Subject != "apikey:"+id {
		t.Fatalf("Subject = %q, want %q", p.Subject, "apikey:"+id)
	}
	if _, err := a.Verify(ctx, keyPrefix+id+"_"+corruptSecret(secret)); err == nil {
		t.Fatal("expected Verify to reject corrupted secret")
	}

	// Dotted format: flk__<id>.<secret>
	p2, err := a.Verify(ctx, "flk__"+id+"."+secret)
	if err != nil {
		t.Fatalf("Verify dotted format: %v", err)
	}
	if p2.Subject != "apikey:"+id {
		t.Fatalf("dotted Subject = %q, want %q", p2.Subject, "apikey:"+id)
	}
}

func TestDottedKeyFormatAndFields(t *testing.T) {
	app := newAuthApp(t)
	store := NewMemoryStore()
	a, err := New(store, &Section{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)

	k := &Key{
		ID:         "tenant-key-1",
		TenantID:   "tenant-a",
		Prefix:     "flk__",
		Name:       "dotted",
		Roles:      []string{"admin"},
		Scopes:     []string{"read"},
		CreatedAt:  now,
		LastUsedAt: now,
		Metadata:   map[string]string{"env": "prod"},
	}
	if err := store.Create(ctx, k, "my-secret-value"); err != nil {
		t.Fatalf("Create: %v", err)
	}
	// Mutating original metadata must not affect stored key.
	k.Metadata["env"] = "mutated"

	gotKey, err := store.GetByID(ctx, "tenant-key-1")
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if gotKey.TenantID != "tenant-a" || gotKey.Prefix != "flk__" || !gotKey.LastUsedAt.Equal(now) {
		t.Fatalf("unexpected key fields: %+v", gotKey)
	}
	if gotKey.Metadata["env"] != "prod" {
		t.Fatalf("metadata = %v, want env=prod", gotKey.Metadata)
	}

	// Verify via Middleware with flk__<id>.<secret>
	var s seen
	req := apiKeyRequest(defaultHeader, "flk__tenant-key-1.my-secret-value")
	rec := serveWithScope(app, a.Middleware(), capture(&s), req)
	if rec.Code != http.StatusNoContent || !s.called || !s.authenticated {
		t.Fatalf("dotted middleware auth failed: code=%d called=%v auth=%v", rec.Code, s.called, s.authenticated)
	}
	if s.subject != "apikey:tenant-key-1" {
		t.Fatalf("subject = %q, want apikey:tenant-key-1", s.subject)
	}

	// Invalid dotted variants must be rejected.
	for _, bad := range []string{"flk__.secret", "flk__tenant-key-1.", "flk__secret"} {
		if _, _, ok := parseKey(bad); ok {
			t.Fatalf("parseKey(%q) = ok, want false", bad)
		}
	}
}

func TestPepperHMACAndLegacyFallback(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	peppered, err := New(store, &Section{Pepper: "super-secret-pepper"})
	if err != nil {
		t.Fatalf("New peppered: %v", err)
	}

	id, secret, err := peppered.Issue(ctx, "hmac-key", []string{"admin"}, []string{"read"}, time.Hour)
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	stored, err := store.GetByID(ctx, id)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if !strings.HasPrefix(stored.Hash, hmacPrefix) {
		t.Fatalf("expected hmac256: prefix, got %q", stored.Hash)
	}
	if stored.Hash != hashSecretHMAC(secret, "super-secret-pepper") {
		t.Fatalf("unexpected hmac hash %q", stored.Hash)
	}

	// Verify succeeds with matching pepper.
	if _, err := peppered.Verify(ctx, keyPrefix+id+"_"+secret); err != nil {
		t.Fatalf("Verify with matching pepper: %v", err)
	}
	// Wrong secret fails.
	if _, err := peppered.Verify(ctx, keyPrefix+id+"_"+corruptSecret(secret)); err == nil {
		t.Fatal("Verify must fail for wrong secret")
	}

	// Wrong or empty pepper fails for hmac256: key.
	wrongPepper, _ := New(store, &Section{Pepper: "other-pepper"})
	if _, err := wrongPepper.Verify(ctx, keyPrefix+id+"_"+secret); err == nil {
		t.Fatal("Verify must fail with wrong pepper")
	}
	noPepper, _ := New(store, &Section{})
	if _, err := noPepper.Verify(ctx, keyPrefix+id+"_"+secret); err == nil {
		t.Fatal("Verify must fail when pepper is empty for hmac256 key")
	}

	// Legacy raw hex SHA-256 key still verifies even when pepper is configured.
	legID, legSecret, err := noPepper.Issue(ctx, "legacy-key", []string{"reader"}, nil, time.Hour)
	if err != nil {
		t.Fatalf("legacy Issue: %v", err)
	}
	legStored, _ := store.GetByID(ctx, legID)
	if strings.HasPrefix(legStored.Hash, hmacPrefix) {
		t.Fatalf("legacy key must not have hmac prefix: %q", legStored.Hash)
	}
	if _, err := peppered.Verify(ctx, keyPrefix+legID+"_"+legSecret); err != nil {
		t.Fatalf("peppered Verify must accept legacy SHA-256 hash: %v", err)
	}
}

func TestIssueForTenantAndVerifyExtra(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	a, err := New(store, &Section{Pepper: "tenant-pepper"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	id, secret, err := a.IssueForTenant(ctx, IssueRequest{
		TenantID: "t-42",
		Name:     "svc-a",
		Prefix:   "flk_live_",
		Roles:    []string{"service"},
		Scopes:   []string{"jobs:write"},
		Metadata: map[string]string{"tier": "pro"},
		TTL:      time.Hour,
	})
	if err != nil {
		t.Fatalf("IssueForTenant: %v", err)
	}

	k, err := store.GetByID(ctx, id)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if k.TenantID != "t-42" || k.Prefix != "flk_live_" || k.Metadata["tier"] != "pro" {
		t.Fatalf("unexpected stored key: %+v", k)
	}

	p, err := a.Verify(ctx, keyPrefix+id+"_"+secret)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if p.Extra["tenant_id"] != "t-42" {
		t.Fatalf("Extra[tenant_id] = %v, want t-42", p.Extra["tenant_id"])
	}
	if p.Extra["key_id"] != id {
		t.Fatalf("Extra[key_id] = %v, want %s", p.Extra["key_id"], id)
	}
	if p.Extra["key_prefix"] != "flk_live_" {
		t.Fatalf("Extra[key_prefix] = %v, want flk_live_", p.Extra["key_prefix"])
	}

	// Without TenantID, tenant_id must not be set in Extra.
	id2, secret2, err := a.Issue(ctx, "no-tenant", nil, nil, 0)
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	p2, err := a.Verify(ctx, keyPrefix+id2+"_"+secret2)
	if err != nil {
		t.Fatalf("Verify no-tenant: %v", err)
	}
	if _, ok := p2.Extra["tenant_id"]; ok {
		t.Fatalf("tenant_id should not be set when empty: %v", p2.Extra)
	}
	if p2.Extra["key_id"] != id2 {
		t.Fatalf("Extra[key_id] = %v, want %s", p2.Extra["key_id"], id2)
	}
	if p2.Extra["key_prefix"] != "" {
		t.Fatalf("Extra[key_prefix] = %v, want empty", p2.Extra["key_prefix"])
	}
}
