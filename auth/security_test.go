package auth

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/baibeicha/flecta/auth/jwt"
	"github.com/baibeicha/flecta/config"
)

// csrfCfg — stateless-конфиг с cookie-режимом и включённым CSRF.
func csrfCfg() *Section {
	cfg := statelessCfg()
	cfg.CSRF = true
	cfg.Cookie = &CookieSection{
		Enabled:     true,
		Name:        "sid",
		RefreshName: "sid_refresh",
		CSRFName:    "csrf_token",
		Path:        "/",
		Secure:      true,
		HTTPOnly:    true,
		SameSite:    "lax",
	}
	return cfg
}

// cookieCfg — stateless-конфиг с включённой cookie-аутентификацией.
// Cookie-режим требует csrf (A-02), поэтому конфиг совпадает с csrfCfg.
func cookieCfg() *Section { return csrfCfg() }

// cookieDisabledCfg — cookie-секция присутствует (как после применения
// default-тегов), но cookie-режим выключен.
func cookieDisabledCfg() *Section {
	cfg := statelessCfg()
	cfg.Cookie = &CookieSection{
		Name:        "sid",
		RefreshName: "sid_refresh",
		Path:        "/",
		Secure:      true,
		HTTPOnly:    true,
		SameSite:    "lax",
	}
	return cfg
}

func decodeClaims(t *testing.T, token string) map[string]any {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("malformed jwt: %q", token)
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("payload: %v", err)
	}
	var claims map[string]any
	if err := json.Unmarshal(raw, &claims); err != nil {
		t.Fatalf("claims: %v", err)
	}
	return claims
}

func claimString(t *testing.T, claims map[string]any, name string) string {
	t.Helper()
	v, _ := claims[name].(string)
	return v
}

func cookieHeader(cookies ...*http.Cookie) string {
	parts := make([]string, 0, len(cookies))
	for _, c := range cookies {
		if c.Name != "" && c.Value != "" {
			parts = append(parts, c.Name+"="+c.Value)
		}
	}
	return strings.Join(parts, "; ")
}

// TestTokenUseClaims проверяет claim tok и раздельные TTL access/refresh.
func TestTokenUseClaims(t *testing.T) {
	cfg := statelessCfg()
	h := newStack(t, cfg, WithAuthenticator(authenticator))

	access, refresh := loginPair(t, h, "alice", "wonder")
	if access == "" || refresh == "" {
		t.Fatalf("login must return token and refresh_token")
	}

	ac := decodeClaims(t, access)
	if got := claimString(t, ac, "tok"); got != "access" {
		t.Fatalf("access tok=%q", got)
	}
	if got := int64(ac["exp"].(float64) - ac["iat"].(float64)); got != int64(cfg.TTL.Seconds()) {
		t.Fatalf("access ttl=%ds want %ds", got, int64(cfg.TTL.Seconds()))
	}

	rc := decodeClaims(t, refresh)
	if got := claimString(t, rc, "tok"); got != "refresh" {
		t.Fatalf("refresh tok=%q", got)
	}
	if got := int64(rc["exp"].(float64) - rc["iat"].(float64)); got != int64(cfg.RefreshTTL.Seconds()) {
		t.Fatalf("refresh ttl=%ds want %ds", got, int64(cfg.RefreshTTL.Seconds()))
	}
	if claimString(t, rc, "jti") == "" || claimString(t, ac, "jti") == "" {
		t.Fatal("jti must be present")
	}
	if claimString(t, ac, "jti") == claimString(t, rc, "jti") {
		t.Fatal("access and refresh must have distinct jti")
	}
}

// TestTokenUseNotForgeable: Principal.Extra не может подменить claim tok.
func TestTokenUseNotForgeable(t *testing.T) {
	h := newStack(t, statelessCfg(), WithAuthenticator(func(context.Context, Credentials) (*Principal, error) {
		p := NewPrincipal("mallory")
		p.Extra = map[string]any{"tok": tokenUseRefresh}
		return p, nil
	}))

	access, refresh := loginPair(t, h, "any", "any")
	if got := claimString(t, decodeClaims(t, access), "tok"); got != tokenUseAccess {
		t.Fatalf("access tok=%q", got)
	}
	if got := claimString(t, decodeClaims(t, refresh), "tok"); got != tokenUseRefresh {
		t.Fatalf("refresh tok=%q", got)
	}

	rec := call(h, http.MethodGet, "/whoami", "", map[string]string{"Authorization": "Bearer " + access})
	if rec.Code != 200 {
		t.Fatalf("access: %d %s", rec.Code, rec.Body.String())
	}
	rec = call(h, http.MethodGet, "/whoami", "", map[string]string{"Authorization": "Bearer " + refresh})
	if rec.Code != 401 {
		t.Fatalf("refresh as access: want 401, got %d", rec.Code)
	}
}

// TestRefreshRotation: старый refresh отзывается, access не годится для refresh,
// refresh не годится как access.
func TestRefreshRotation(t *testing.T) {
	h := newStack(t, statelessCfg(), WithAuthenticator(authenticator))

	access, refresh := loginPair(t, h, "alice", "wonder")

	pair := refreshCall(t, h, "", refresh)
	if pair.access == "" || pair.refresh == "" {
		t.Fatalf("pair: %+v", pair)
	}
	if pair.access == access || pair.refresh == refresh {
		t.Fatal("rotation must mint fresh tokens")
	}
	if claimString(t, decodeClaims(t, pair.refresh), "tok") != "refresh" {
		t.Fatal("rotated refresh must keep tok=refresh")
	}

	// Повторное использование старого refresh отклоняется.
	rec := call(h, http.MethodPost, "/auth/refresh", `{"refresh_token":"`+refresh+`"}`, nil)
	if rec.Code != 401 {
		t.Fatalf("old refresh: want 401, got %d %s", rec.Code, rec.Body.String())
	}

	// Цепочка ротаций продолжается новым refresh.
	next := refreshCall(t, h, "", pair.refresh)
	if next.access == "" || next.refresh == "" {
		t.Fatalf("next pair: %+v", next)
	}

	// Клиент без cookie может прислать refresh как Bearer.
	bearer := refreshCall(t, h, next.refresh, "")
	if bearer.access == "" || bearer.refresh == "" {
		t.Fatalf("bearer refresh pair: %+v", bearer)
	}

	// Access-токен нельзя обменять на пару.
	freshAccess, _ := loginPair(t, h, "bob", "builder")
	rec = call(h, http.MethodPost, "/auth/refresh", `{"refresh_token":"`+freshAccess+`"}`, nil)
	if rec.Code != 401 {
		t.Fatalf("access as refresh: want 401, got %d %s", rec.Code, rec.Body.String())
	}

	// Refresh-токен нельзя предъявить как access.
	rec = call(h, http.MethodGet, "/whoami", "", map[string]string{"Authorization": "Bearer " + refresh})
	if rec.Code != 401 {
		t.Fatalf("refresh as access: want 401, got %d %s", rec.Code, rec.Body.String())
	}
}

// TestExpiredRefreshRejected: refresh с истёкшим exp не обновляется.
func TestExpiredRefreshRejected(t *testing.T) {
	cfg := statelessCfg()
	cfg.RefreshTTL = -time.Minute
	h := newStack(t, cfg, WithAuthenticator(authenticator))

	_, refresh := loginPair(t, h, "alice", "wonder")
	rec := call(h, http.MethodPost, "/auth/refresh", `{"refresh_token":"`+refresh+`"}`, nil)
	if rec.Code != 401 {
		t.Fatalf("expired refresh: want 401, got %d %s", rec.Code, rec.Body.String())
	}
}

// TestLogoutRevocation: logout отзывает access и refresh, 204.
func TestLogoutRevocation(t *testing.T) {
	h := newStack(t, statelessCfg(), WithAuthenticator(authenticator))

	access, refresh := loginPair(t, h, "alice", "wonder")

	rec := call(h, http.MethodPost, "/auth/logout", `{"refresh_token":"`+refresh+`"}`,
		map[string]string{"Authorization": "Bearer " + access})
	if rec.Code != 204 {
		t.Fatalf("logout: %d %s", rec.Code, rec.Body.String())
	}

	// Access после logout недействителен (jti в denylist).
	rec = call(h, http.MethodGet, "/whoami", "", map[string]string{"Authorization": "Bearer " + access})
	if rec.Code != 401 {
		t.Fatalf("access after logout: want 401, got %d %s", rec.Code, rec.Body.String())
	}
	// Refresh после logout тоже.
	rec = call(h, http.MethodPost, "/auth/refresh", `{"refresh_token":"`+refresh+`"}`, nil)
	if rec.Code != 401 {
		t.Fatalf("refresh after logout: want 401, got %d %s", rec.Code, rec.Body.String())
	}
	// Logout идемпотентен и без токенов.
	rec = call(h, http.MethodPost, "/auth/logout", "", nil)
	if rec.Code != 204 {
		t.Fatalf("anonymous logout: want 204, got %d", rec.Code)
	}
}

// TestLogoutRevokesCookiePair: в cookie-режиме logout отзывает оба токена
// и чистит обе cookie.
func TestLogoutRevokesCookiePair(t *testing.T) {
	h := newStack(t, cookieCfg(), WithAuthenticator(authenticator))
	rec := call(h, http.MethodPost, "/auth/login", `{"username":"alice","password":"wonder"}`, nil)
	cookies := rec.Result().Cookies()
	sid := cookieValue(cookies, "sid")
	refreshID := cookieValue(cookies, "sid_refresh")
	if sid == "" || refreshID == "" {
		t.Fatalf("login cookies: %+v", cookies)
	}

	rec = call(h, http.MethodPost, "/auth/logout", "",
		withCSRF(t, h, "sid="+sid+"; sid_refresh="+refreshID))
	if rec.Code != 204 {
		t.Fatalf("logout: %d %s", rec.Code, rec.Body.String())
	}
	if c := findCookie(rec.Result().Cookies(), "sid_refresh"); c == nil || c.MaxAge >= 0 {
		t.Fatalf("refresh cookie not cleared: %+v", c)
	}

	rec = call(h, http.MethodGet, "/whoami", "", map[string]string{"Cookie": "sid=" + sid})
	if rec.Code != 401 {
		t.Fatalf("access cookie after logout: want 401, got %d", rec.Code)
	}
	rec = call(h, http.MethodPost, "/auth/refresh", "", withCSRF(t, h, "sid_refresh="+refreshID))
	if rec.Code != 401 {
		t.Fatalf("refresh cookie after logout: want 401, got %d", rec.Code)
	}
}

// TestLogoutToleratesNonJSONBody: тело logout необязательно и может быть
// не-JSON (раньше logout его вообще не читал).
func TestLogoutToleratesNonJSONBody(t *testing.T) {
	h := newStack(t, statelessCfg(), WithAuthenticator(authenticator))
	access, refresh := loginPair(t, h, "alice", "wonder")

	req := httptest.NewRequest(http.MethodPost, "/auth/logout", strings.NewReader("refresh_token="+refresh))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", "Bearer "+access)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 204 {
		t.Fatalf("logout with form body: %d %s", rec.Code, rec.Body.String())
	}

	// Access отозван; refresh из form-тела не читается и остаётся валидным —
	// это ожидаемо: тело намеренно трактуется только как JSON.
	rec = call(h, http.MethodGet, "/whoami", "", map[string]string{"Authorization": "Bearer " + access})
	if rec.Code != 401 {
		t.Fatalf("access after logout: want 401, got %d", rec.Code)
	}
	rec = call(h, http.MethodPost, "/auth/refresh", `{"refresh_token":"`+refresh+`"}`, nil)
	if rec.Code != 200 {
		t.Fatalf("refresh after form logout: want 200, got %d %s", rec.Code, rec.Body.String())
	}
}

// recordingRevoker фиксирует отозванные jti для проверки WithRevoker.
type recordingRevoker struct {
	mu sync.Mutex
	m  map[string]time.Time
}

func (r *recordingRevoker) Revoke(_ context.Context, jti string, until time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.m == nil {
		r.m = map[string]time.Time{}
	}
	r.m[jti] = until
	return nil
}

func (r *recordingRevoker) Revoked(_ context.Context, jti string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	until, ok := r.m[jti]
	return ok && time.Now().Before(until), nil
}

func (r *recordingRevoker) has(jti string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.m[jti]
	return ok
}

// TestWithRevoker: кастомный Revoker видит logout и блокирует токены.
func TestWithRevoker(t *testing.T) {
	r := &recordingRevoker{}
	h := newStack(t, statelessCfg(), WithAuthenticator(authenticator), WithRevoker(r))

	access, refresh := loginPair(t, h, "bob", "builder")
	accessJTI := claimString(t, decodeClaims(t, access), "jti")
	refreshJTI := claimString(t, decodeClaims(t, refresh), "jti")
	if r.has(accessJTI) || r.has(refreshJTI) {
		t.Fatal("tokens must not be revoked before logout")
	}

	rec := call(h, http.MethodPost, "/auth/logout", `{"refresh_token":"`+refresh+`"}`,
		map[string]string{"Authorization": "Bearer " + access})
	if rec.Code != 204 {
		t.Fatalf("logout: %d", rec.Code)
	}
	if !r.has(accessJTI) || !r.has(refreshJTI) {
		t.Fatalf("revoked: access=%v refresh=%v", r.has(accessJTI), r.has(refreshJTI))
	}

	rec = call(h, http.MethodGet, "/whoami", "", map[string]string{"Authorization": "Bearer " + access})
	if rec.Code != 401 {
		t.Fatalf("revoked access: want 401, got %d", rec.Code)
	}
}

// TestMemoryRevoker — юнит-тест in-memory denylist и истечения записей.
func TestMemoryRevoker(t *testing.T) {
	ctx := context.Background()
	r := NewMemoryRevoker()

	if ok, err := r.Revoked(ctx, "missing"); err != nil || ok {
		t.Fatalf("missing: ok=%v err=%v", ok, err)
	}
	if ok, _ := r.Revoked(ctx, ""); ok {
		t.Fatal("empty jti must not be revoked")
	}
	if err := r.Revoke(ctx, "x", time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if ok, err := r.Revoked(ctx, "x"); err != nil || !ok {
		t.Fatalf("x: ok=%v err=%v", ok, err)
	}
	// Повторный Revoke с уже истёкшим until снимает запись.
	if err := r.Revoke(ctx, "x", time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	if ok, _ := r.Revoked(ctx, "x"); ok {
		t.Fatal("expired revocation must be forgotten")
	}
}

// TestCSRFProtection: при csrf=true unsafe-запрос с cookie требует
// X-CSRF-Token; Bearer-запросы не требуются; GET /auth/csrf выдаёт токен.
func TestCSRFProtection(t *testing.T) {
	h := newStack(t, csrfCfg(), WithAuthenticator(authenticator))

	// Логин не требует CSRF-токена (он сам устанавливает cookie).
	rec := call(h, http.MethodPost, "/auth/login", `{"username":"alice","password":"wonder"}`, nil)
	if rec.Code != 200 {
		t.Fatalf("login: %d %s", rec.Code, rec.Body.String())
	}
	var login struct {
		Token        string `json:"token"`
		RefreshToken string `json:"refresh_token"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &login)
	sid := cookieValue(rec.Result().Cookies(), "sid")
	refreshID := cookieValue(rec.Result().Cookies(), "sid_refresh")
	if sid == "" || refreshID == "" {
		t.Fatalf("login cookies: %+v", rec.Result().Cookies())
	}

	// GET /auth/csrf выдаёт cookie + JSON.
	rec = call(h, http.MethodGet, "/auth/csrf", "", nil)
	if rec.Code != 200 {
		t.Fatalf("csrf: %d %s", rec.Code, rec.Body.String())
	}
	var csrf struct {
		Token string `json:"csrf_token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &csrf); err != nil || csrf.Token == "" {
		t.Fatalf("csrf token: %s (%v)", rec.Body.String(), err)
	}
	csrfCookie := rec.Result().Cookies()
	if cookieValue(csrfCookie, "csrf_token") != csrf.Token {
		t.Fatalf("csrf cookie %+v != %q", csrfCookie, csrf.Token)
	}

	// Cookie без CSRF-заголовка — 403.
	rec = call(h, http.MethodPost, "/mutate", "", map[string]string{"Cookie": "sid=" + sid})
	if rec.Code != 403 {
		t.Fatalf("cookie without csrf: want 403, got %d %s", rec.Code, rec.Body.String())
	}
	// Неверный CSRF-токен — 403.
	rec = call(h, http.MethodPost, "/mutate", "", map[string]string{
		"Cookie":   "sid=" + sid + "; csrf_token=" + csrf.Token,
		HeaderCSRF: "nope",
	})
	if rec.Code != 403 {
		t.Fatalf("wrong csrf: want 403, got %d", rec.Code)
	}
	// Правильный CSRF-токен (cookie + заголовок) — 200.
	rec = call(h, http.MethodPost, "/mutate", "", map[string]string{
		"Cookie":   "sid=" + sid + "; csrf_token=" + csrf.Token,
		HeaderCSRF: csrf.Token,
	})
	if rec.Code != 200 {
		t.Fatalf("cookie with csrf: want 200, got %d %s", rec.Code, rec.Body.String())
	}
	// Bearer-запрос не требует CSRF-токена.
	rec = call(h, http.MethodPost, "/mutate", "", map[string]string{"Authorization": "Bearer " + login.Token})
	if rec.Code != 200 {
		t.Fatalf("bearer: want 200, got %d %s", rec.Code, rec.Body.String())
	}
	// Bearer приоритетнее cookie: CSRF не требуется.
	rec = call(h, http.MethodPost, "/mutate", "", map[string]string{
		"Cookie":        "sid=" + sid,
		"Authorization": "Bearer " + login.Token,
	})
	if rec.Code != 200 {
		t.Fatalf("bearer+cookie: want 200, got %d", rec.Code)
	}
	// Refresh по refresh-cookie защищён CSRF: без заголовка 403, с — 200.
	rec = call(h, http.MethodPost, "/auth/refresh", "", map[string]string{"Cookie": "sid_refresh=" + refreshID})
	if rec.Code != 403 {
		t.Fatalf("cookie refresh without csrf: want 403, got %d %s", rec.Code, rec.Body.String())
	}
	rec = call(h, http.MethodPost, "/auth/refresh", "", map[string]string{
		"Cookie":   "sid_refresh=" + refreshID + "; csrf_token=" + csrf.Token,
		HeaderCSRF: csrf.Token,
	})
	if rec.Code != 200 {
		t.Fatalf("cookie refresh with csrf: want 200, got %d %s", rec.Code, rec.Body.String())
	}
}

// TestCookiesDisabledByDefault: cookie-секция есть (как после применения
// default-тегов), но cookie.enabled=false (A-02). Login не ставит cookie,
// cookie из запроса не аутентифицирует, /auth/csrf без csrf — 404.
func TestCookiesDisabledByDefault(t *testing.T) {
	cfg := cookieDisabledCfg()
	cfg.Mode = "stateful"
	store := NewMemoryStore()
	h := newStack(t, cfg, WithAuthenticator(authenticator), WithStore(store))

	rec := call(h, http.MethodPost, "/auth/login", `{"username":"alice","password":"wonder"}`, nil)
	if rec.Code != 200 {
		t.Fatalf("login: %d %s", rec.Code, rec.Body.String())
	}
	if cookies := rec.Result().Cookies(); len(cookies) != 0 {
		t.Fatalf("cookie.enabled=false must not issue cookies: %+v", cookies)
	}
	var resp struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.Token == "" {
		t.Fatalf("login token: %s (%v)", rec.Body.String(), err)
	}

	// Сессия из ответа login жива: Bearer-токен работает.
	if rec := call(h, http.MethodGet, "/whoami", "", bearer(resp.Token)); rec.Code != 200 {
		t.Fatalf("bearer session: %d %s", rec.Code, rec.Body.String())
	}

	// Cookie, даже валидная серверная сессия, не принимается как credential.
	sid, err := newSessionID()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Put(context.Background(), sid, &Session{
		Subject: "mallory",
		Expires: time.Now().Add(time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	if rec := call(h, http.MethodGet, "/whoami", "", map[string]string{"Cookie": "sid=" + sid}); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"subject":""`) {
		t.Fatalf("cookie must be ignored when disabled: %d %s", rec.Code, rec.Body.String())
	}

	// CSRF выключен: роут не регистрируется.
	if rec := call(h, http.MethodGet, "/auth/csrf", "", nil); rec.Code != 404 {
		t.Fatalf("csrf route without csrf: want 404, got %d", rec.Code)
	}
}

// TestStatefulWithoutCookieSection: stateful-сессии без cookie-секции живут
// (Bearer из ответа login), cookie не ставятся (A-02).
func TestStatefulWithoutCookieSection(t *testing.T) {
	cfg := statelessCfg()
	cfg.Mode = "stateful"
	h := newStack(t, cfg, WithAuthenticator(authenticator))

	rec := call(h, http.MethodPost, "/auth/login", `{"username":"alice","password":"wonder"}`, nil)
	if rec.Code != 200 {
		t.Fatalf("login: %d %s", rec.Code, rec.Body.String())
	}
	if cookies := rec.Result().Cookies(); len(cookies) != 0 {
		t.Fatalf("no-cookie stateful mode must not issue cookies: %+v", cookies)
	}
	var login struct {
		Token        string `json:"token"`
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &login); err != nil || login.Token == "" || login.RefreshToken == "" {
		t.Fatalf("token pair: %s (%v)", rec.Body.String(), err)
	}

	if rec := call(h, http.MethodGet, "/whoami", "", bearer(login.Token)); rec.Code != 200 {
		t.Fatalf("session access: %d %s", rec.Code, rec.Body.String())
	}

	// Refresh по телу работает и ротирует пару без cookie.
	rec = call(h, http.MethodPost, "/auth/refresh", `{"refresh_token":"`+login.RefreshToken+`"}`, nil)
	if rec.Code != 200 {
		t.Fatalf("refresh: %d %s", rec.Code, rec.Body.String())
	}
	if cookies := rec.Result().Cookies(); len(cookies) != 0 {
		t.Fatalf("refresh must not issue cookies: %+v", cookies)
	}
	var next tokenPairJSON
	if err := json.Unmarshal(rec.Body.Bytes(), &next); err != nil || next.Token == "" || next.RefreshToken == "" {
		t.Fatalf("rotated pair: %s (%v)", rec.Body.String(), err)
	}
	if rec := call(h, http.MethodGet, "/whoami", "", bearer(next.Token)); rec.Code != 200 {
		t.Fatalf("rotated access: %d %s", rec.Code, rec.Body.String())
	}
}

// tokenPairJSON — пара токенов из ответа login/refresh.
type tokenPairJSON struct {
	Token        string `json:"token"`
	RefreshToken string `json:"refresh_token"`
}

// TestCookieFlags: access/refresh/csrf cookie с нужными флагами; logout чистит.
func TestCookieFlags(t *testing.T) {
	t.Run("stateless", func(t *testing.T) {
		h := newStack(t, csrfCfg(), WithAuthenticator(authenticator))
		rec := call(h, http.MethodPost, "/auth/login", `{"username":"alice","password":"wonder"}`, nil)
		if rec.Code != 200 {
			t.Fatalf("login: %d %s", rec.Code, rec.Body.String())
		}
		assertCookieFlags(t, rec.Result().Cookies(), true)

		// CSRF cookie: читается из JS, Secure как у сессии, SameSite=Lax.
		csrfRec := call(h, http.MethodGet, "/auth/csrf", "", nil)
		csrfCookie := findCookie(csrfRec.Result().Cookies(), "csrf_token")
		if csrfCookie == nil {
			t.Fatalf("no csrf cookie: %+v", csrfRec.Result().Cookies())
		}
		if csrfCookie.HttpOnly {
			t.Fatal("csrf cookie must be readable by JS (HttpOnly=false)")
		}
		if !csrfCookie.Secure || csrfCookie.SameSite != http.SameSiteLaxMode {
			t.Fatalf("csrf cookie flags: %+v", csrfCookie)
		}

		// Logout чистит обе cookie.
		rec = call(h, http.MethodPost, "/auth/logout", "", nil)
		cookies := rec.Result().Cookies()
		for _, name := range []string{"sid", "sid_refresh"} {
			c := findCookie(cookies, name)
			if c == nil || c.MaxAge >= 0 {
				t.Fatalf("%s not cleared: %+v", name, c)
			}
		}
	})

	t.Run("stateful", func(t *testing.T) {
		cfg := statelessCfg()
		cfg.Mode = "stateful"
		cfg.CSRF = true
		cfg.Cookie = &CookieSection{
			Enabled: true, Name: "sid", RefreshName: "sid_refresh", Path: "/",
			Secure: true, HTTPOnly: true, SameSite: "strict",
		}
		h := newStack(t, cfg, WithAuthenticator(authenticator))
		rec := call(h, http.MethodPost, "/auth/login", `{"username":"bob","password":"builder"}`, nil)
		cookies := rec.Result().Cookies()
		assertCookieFlags(t, cookies, true)
		if findCookie(cookies, "sid").SameSite != http.SameSiteStrictMode {
			t.Fatalf("stateful same_site: %+v", findCookie(cookies, "sid"))
		}
	})

	t.Run("csrf_lax", func(t *testing.T) {
		// CSRF-cookie всегда SameSite=Lax, даже если сессия strict.
		cfg := csrfCfg()
		cfg.Cookie.SameSite = "strict"
		h := newStack(t, cfg, WithAuthenticator(authenticator))
		rec := call(h, http.MethodGet, "/auth/csrf", "", nil)
		c := findCookie(rec.Result().Cookies(), "csrf_token")
		if c == nil {
			t.Fatalf("no csrf cookie: %+v", rec.Result().Cookies())
		}
		if c.SameSite != http.SameSiteLaxMode {
			t.Fatalf("csrf same_site=%v, want Lax", c.SameSite)
		}
		if !c.Secure || c.HttpOnly {
			t.Fatalf("csrf flags: %+v", c)
		}
	})
}

func assertCookieFlags(t *testing.T, cookies []*http.Cookie, requireSecure bool) {
	t.Helper()
	access := findCookie(cookies, "sid")
	refresh := findCookie(cookies, "sid_refresh")
	if access == nil || access.Value == "" {
		t.Fatalf("no access cookie: %+v", cookies)
	}
	if refresh == nil || refresh.Value == "" {
		t.Fatalf("no refresh cookie: %+v", cookies)
	}
	if refresh.Value == access.Value {
		t.Fatal("refresh cookie must differ from access cookie")
	}
	for _, c := range []*http.Cookie{access, refresh} {
		if !c.HttpOnly {
			t.Fatalf("%s must be HttpOnly", c.Name)
		}
		if requireSecure && !c.Secure {
			t.Fatalf("%s must be Secure", c.Name)
		}
		if c.SameSite != http.SameSiteLaxMode && c.SameSite != http.SameSiteStrictMode {
			t.Fatalf("%s same_site=%v", c.Name, c.SameSite)
		}
		if c.Path != "/" {
			t.Fatalf("%s path=%q", c.Name, c.Path)
		}
		if c.MaxAge <= 0 {
			t.Fatalf("%s max_age=%d", c.Name, c.MaxAge)
		}
	}
}

func findCookie(cookies []*http.Cookie, name string) *http.Cookie {
	for _, c := range cookies {
		if c.Name == name {
			return c
		}
	}
	return nil
}

// ─────────────────────────────────────────────────────────────────────────
// A-03: обязательные iss/aud и строгая проверка audience
// ─────────────────────────────────────────────────────────────────────────

// TestValidateRequiresIssuerExpiryAudience — юнит-тесты Claims.Validate.
func TestValidateRequiresIssuerExpiryAudience(t *testing.T) {
	now := time.Now()
	base := jwt.Claims{
		Issuer:    "test",
		Audience:  []string{"test"},
		ExpiresAt: now.Add(time.Hour),
	}

	noIssuer := base
	noIssuer.Issuer = ""
	if err := noIssuer.Validate(now, "test", 0); !errors.Is(err, jwt.ErrMissingIssuer) {
		t.Fatalf("missing iss: want ErrMissingIssuer, got %v", err)
	}

	wrongIssuer := base
	wrongIssuer.Issuer = "other"
	if err := wrongIssuer.Validate(now, "test", 0); !errors.Is(err, jwt.ErrIssuer) {
		t.Fatalf("wrong iss: want ErrIssuer, got %v", err)
	}

	noExpiry := base
	noExpiry.ExpiresAt = time.Time{}
	if err := noExpiry.Validate(now, "test", 0); !errors.Is(err, jwt.ErrMissingExpiry) {
		t.Fatalf("missing exp: want ErrMissingExpiry, got %v", err)
	}

	wrongAudience := base
	wrongAudience.Audience = []string{"other"}
	if err := wrongAudience.Validate(now, "test", 0, "test"); !errors.Is(err, jwt.ErrAudience) {
		t.Fatalf("wrong aud: want ErrAudience, got %v", err)
	}
	// Без ожидаемого audience проверка aud не применяется.
	if err := wrongAudience.Validate(now, "test", 0); err != nil {
		t.Fatalf("aud must be optional when expectation is empty: %v", err)
	}

	multi := base
	multi.Audience = []string{"other", "test"}
	if err := multi.Validate(now, "test", 0, "test"); err != nil {
		t.Fatalf("aud list with match: %v", err)
	}

	expired := base
	expired.ExpiresAt = now.Add(-time.Hour)
	if err := expired.Validate(now, "test", 0); !errors.Is(err, jwt.ErrExpired) {
		t.Fatalf("expired: want ErrExpired, got %v", err)
	}
}

// TestTokensWithoutIssuerExpiryOrAudienceRejected — middleware отклоняет
// токены без iss/exp и с чужим aud (A-03/A-12).
func TestTokensWithoutIssuerExpiryOrAudienceRejected(t *testing.T) {
	cfg := statelessCfg()
	h := newStack(t, cfg, WithAuthenticator(authenticator))
	now := time.Now()

	valid := jwt.Claims{
		Subject:   "alice",
		Issuer:    "test",
		Audience:  []string{"test"},
		ExpiresAt: now.Add(time.Hour),
		IssuedAt:  now,
		Extra:     map[string]any{"tok": tokenUseAccess},
	}
	if rec := call(h, http.MethodGet, "/whoami", "", bearer(mint(t, cfg, valid))); rec.Code != 200 {
		t.Fatalf("control token: %d %s", rec.Code, rec.Body.String())
	}

	noIssuer := valid
	noIssuer.Issuer = ""
	noExpiry := valid
	noExpiry.ExpiresAt = time.Time{}
	noAudience := valid
	noAudience.Audience = nil
	wrongAudience := valid
	wrongAudience.Audience = []string{"someone-else"}

	cases := map[string]jwt.Claims{
		"without iss": noIssuer,
		"without exp": noExpiry,
		"without aud": noAudience,
		"wrong aud":   wrongAudience,
	}
	for name, claims := range cases {
		t.Run(name, func(t *testing.T) {
			rec := call(h, http.MethodGet, "/whoami", "", bearer(mint(t, cfg, claims)))
			if rec.Code != 401 {
				t.Fatalf("want 401, got %d %s", rec.Code, rec.Body.String())
			}
		})
	}
}

// TestIssuedTokensCarryIssuerAndAudience: свои токены содержат iss и aud,
// audience по умолчанию совпадает с issuer.
func TestIssuedTokensCarryIssuerAndAudience(t *testing.T) {
	cfg := statelessCfg()
	h := newStack(t, cfg, WithAuthenticator(authenticator))
	if cfg.Audience != cfg.Issuer {
		t.Fatalf("audience default: %q want %q", cfg.Audience, cfg.Issuer)
	}

	access, refresh := loginPair(t, h, "alice", "wonder")
	for name, token := range map[string]string{"access": access, "refresh": refresh} {
		claims := decodeClaims(t, token)
		if got := claimString(t, claims, "iss"); got != cfg.Issuer {
			t.Fatalf("%s iss=%q want %q", name, got, cfg.Issuer)
		}
		aud, ok := claims["aud"].([]any)
		if !ok || len(aud) != 1 || aud[0] != cfg.Audience {
			t.Fatalf("%s aud=%v want [%q]", name, claims["aud"], cfg.Audience)
		}
	}
}

// TestAudienceDefaultsToIssuer — normalize подставляет audience из issuer,
// явно заданный audience сохраняется.
func TestAudienceDefaultsToIssuer(t *testing.T) {
	if got := normalize(&Section{Issuer: "acme"}).Audience; got != "acme" {
		t.Fatalf("audience default: %q", got)
	}
	if got := normalize(&Section{Issuer: "acme", Audience: "api"}).Audience; got != "api" {
		t.Fatalf("explicit audience: %q", got)
	}
}

// ─────────────────────────────────────────────────────────────────────────
// A-07: минимальная длина HMAC-секрета
// ─────────────────────────────────────────────────────────────────────────

func TestHMACSecretMinimum(t *testing.T) {
	short := bytes.Repeat([]byte("s"), jwt.MinHMACSecretBytes-1)
	for _, alg := range []jwt.Algorithm{jwt.HS256, jwt.HS384, jwt.HS512} {
		if _, err := jwt.NewSigner(jwt.Key{Algorithm: alg, Secret: short}); err == nil {
			t.Fatalf("%s: short secret accepted", alg)
		}
	}
	good := bytes.Repeat([]byte("s"), jwt.MinHMACSecretBytes)
	for _, alg := range []jwt.Algorithm{jwt.HS256, jwt.HS384, jwt.HS512} {
		if _, err := jwt.NewSigner(jwt.Key{Algorithm: alg, Secret: good}); err != nil {
			t.Fatalf("%s: valid secret rejected: %v", alg, err)
		}
	}

	// auth.NewSigner: короткий секрет — ошибка старта.
	if _, err := NewSigner(&Section{Algorithm: "HS256", Secret: config.Secret("short")}); err == nil {
		t.Fatal("auth.NewSigner accepted a short HS256 secret")
	}

	// Набор ключей: ошибка указывает на проблемный элемент.
	_, err := NewSigner(&Section{Algorithm: "HS256", Keys: []KeyConfig{
		{KeyID: "k1", Secret: config.Secret("short")},
	}})
	if err == nil || !strings.Contains(err.Error(), "keys[0]") {
		t.Fatalf("key set error: %v", err)
	}
}

// ─────────────────────────────────────────────────────────────────────────
// A-08/R-03: набор ключей и ротация по kid
// ─────────────────────────────────────────────────────────────────────────

func TestSignerKeySetRotation(t *testing.T) {
	oldSecret := bytes.Repeat([]byte("a"), jwt.MinHMACSecretBytes)
	newSecret := bytes.Repeat([]byte("b"), jwt.MinHMACSecretBytes)
	oldKey := jwt.Key{Algorithm: jwt.HS256, Secret: oldSecret, KeyID: "old"}
	newKey := jwt.Key{Algorithm: jwt.HS256, Secret: newSecret, KeyID: "new"}

	keyset, err := jwt.NewSignerKeys(newKey, oldKey)
	if err != nil {
		t.Fatalf("key set: %v", err)
	}

	now := time.Now()
	claims := jwt.Claims{Subject: "u", Issuer: "test", ExpiresAt: now.Add(time.Hour), IssuedAt: now}
	token, err := keyset.Sign(claims)
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	if kid := decodeHeader(t, token)["kid"]; kid != "new" {
		t.Fatalf("signing kid=%v, want new (first key)", kid)
	}
	if _, err := keyset.Verify(token); err != nil {
		t.Fatalf("verify fresh token: %v", err)
	}

	// Токен, подписанный старым ключом, ещё принимается (перекрытие).
	oldSigner, err := jwt.NewSigner(oldKey)
	if err != nil {
		t.Fatalf("old signer: %v", err)
	}
	oldToken, err := oldSigner.Sign(claims)
	if err != nil {
		t.Fatalf("old sign: %v", err)
	}
	if _, err := keyset.Verify(oldToken); err != nil {
		t.Fatalf("old key overlap: %v", err)
	}

	// Неизвестный kid — ошибка, даже если подпись сошлась бы с другим ключом.
	ghost, err := jwt.NewSigner(jwt.Key{Algorithm: jwt.HS256, Secret: oldSecret, KeyID: "ghost"})
	if err != nil {
		t.Fatal(err)
	}
	ghostToken, err := ghost.Sign(claims)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := keyset.Verify(ghostToken); !errors.Is(err, jwt.ErrUnknownKeyID) {
		t.Fatalf("unknown kid: want ErrUnknownKeyID, got %v", err)
	}

	// Токен без kid — перебираются все ключи набора.
	anon, err := jwt.NewSigner(jwt.Key{Algorithm: jwt.HS256, Secret: newSecret})
	if err != nil {
		t.Fatal(err)
	}
	anonToken, err := anon.Sign(claims)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := keyset.Verify(anonToken); err != nil {
		t.Fatalf("token without kid: %v", err)
	}

	// Дубликат kid делает выбор ключа неоднозначным.
	if _, err := jwt.NewSignerKeys(newKey, newKey); err == nil {
		t.Fatal("duplicate kid accepted")
	}
}

// TestAuthSignerKeysConfig: Section.Keys подключается через auth.NewSigner,
// старый ключ продолжает проверяться после ротации.
func TestAuthSignerKeysConfig(t *testing.T) {
	oldSecret := bytes.Repeat([]byte("a"), jwt.MinHMACSecretBytes)
	newSecret := bytes.Repeat([]byte("b"), jwt.MinHMACSecretBytes)

	cfg := statelessCfg()
	cfg.Keys = []KeyConfig{
		{KeyID: "new", Secret: config.Secret(string(newSecret))},
		{KeyID: "old", Secret: config.Secret(string(oldSecret))},
	}
	h := newStack(t, cfg, WithAuthenticator(authenticator))

	access, _ := loginPair(t, h, "alice", "wonder")
	if kid := decodeHeader(t, access)["kid"]; kid != "new" {
		t.Fatalf("login kid=%v, want new", kid)
	}
	if rec := call(h, http.MethodGet, "/whoami", "", bearer(access)); rec.Code != 200 {
		t.Fatalf("fresh token: %d %s", rec.Code, rec.Body.String())
	}

	now := time.Now()
	oldSigner, err := jwt.NewSigner(jwt.Key{Algorithm: jwt.HS256, Secret: oldSecret, KeyID: "old"})
	if err != nil {
		t.Fatal(err)
	}
	oldToken, err := oldSigner.Sign(jwt.Claims{
		Subject:   "alice",
		Issuer:    "test",
		Audience:  []string{"test"},
		ExpiresAt: now.Add(time.Hour),
		IssuedAt:  now,
		Extra:     map[string]any{"tok": tokenUseAccess},
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec := call(h, http.MethodGet, "/whoami", "", bearer(oldToken)); rec.Code != 200 {
		t.Fatalf("old-key token after rotation: %d %s", rec.Code, rec.Body.String())
	}

	// Ключ, которого нет в наборе, отклоняется.
	ghostSigner, err := jwt.NewSigner(jwt.Key{Algorithm: jwt.HS256, Secret: oldSecret, KeyID: "ghost"})
	if err != nil {
		t.Fatal(err)
	}
	ghostToken, err := ghostSigner.Sign(jwt.Claims{
		Subject:   "alice",
		Issuer:    "test",
		Audience:  []string{"test"},
		ExpiresAt: now.Add(time.Hour),
		IssuedAt:  now,
		Extra:     map[string]any{"tok": tokenUseAccess},
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec := call(h, http.MethodGet, "/whoami", "", bearer(ghostToken)); rec.Code != 401 {
		t.Fatalf("unknown kid: want 401, got %d", rec.Code)
	}
}

// ─────────────────────────────────────────────────────────────────────────
// A-04: stateful logout завершает все сессии субъекта
// ─────────────────────────────────────────────────────────────────────────

func TestStatefulLogoutDeletesAllSubjectSessions(t *testing.T) {
	cfg := statelessCfg()
	cfg.Mode = "stateful"
	cfg.Cookie = &CookieSection{Name: "sid", RefreshName: "sid_refresh", Path: "/", Secure: true, HTTPOnly: true, SameSite: "lax", Enabled: true}
	cfg.AllowCookieWithoutCSRF = true
	store := NewMemoryStore()
	h := newStack(t, cfg, WithAuthenticator(authenticator), WithStore(store))

	login := func() (sid, refreshID string) {
		t.Helper()
		rec := call(h, http.MethodPost, "/auth/login", `{"username":"alice","password":"wonder"}`, nil)
		if rec.Code != 200 {
			t.Fatalf("login: %d %s", rec.Code, rec.Body.String())
		}
		return cookieValue(rec.Result().Cookies(), "sid"), cookieValue(rec.Result().Cookies(), "sid_refresh")
	}

	sid1, refresh1 := login()
	sid2, refresh2 := login() // без cookie: это независимые сессии одного субъекта
	if sid1 == "" || sid2 == "" || sid1 == sid2 {
		t.Fatalf("sessions: sid1=%q sid2=%q", sid1, sid2)
	}
	for _, sid := range []string{sid1, sid2} {
		if rec := call(h, http.MethodGet, "/whoami", "", map[string]string{"Cookie": "sid=" + sid}); rec.Code != 200 {
			t.Fatalf("session %q before logout: %d", sid, rec.Code)
		}
	}

	// Logout по первой сессии должен погасить и вторую.
	rec := call(h, http.MethodPost, "/auth/logout", "", map[string]string{"Cookie": "sid=" + sid1})
	if rec.Code != 204 {
		t.Fatalf("logout: %d %s", rec.Code, rec.Body.String())
	}
	for _, sid := range []string{sid1, sid2} {
		if rec := call(h, http.MethodGet, "/whoami", "", map[string]string{"Cookie": "sid=" + sid}); rec.Code != 401 {
			t.Fatalf("session %q after logout: want 401, got %d", sid, rec.Code)
		}
	}
	for _, token := range []string{refresh1, refresh2} {
		rec := call(h, http.MethodPost, "/auth/refresh", "", map[string]string{"Cookie": "sid_refresh=" + token})
		if rec.Code != 401 {
			t.Fatalf("refresh after logout: want 401, got %d %s", rec.Code, rec.Body.String())
		}
	}
}

// ─────────────────────────────────────────────────────────────────────────
// A-05: fail-closed правила, префиксные шаблоны, предупреждение старта
// ─────────────────────────────────────────────────────────────────────────

func TestRulesDefaultDeny(t *testing.T) {
	h := newStack(t, statelessCfg(),
		WithAuthenticator(authenticator),
		WithRules(Match("/admin").HasRole("admin")),
	)

	// Правила заданы, но путь не покрыт: доступ запрещён (403), а не разрешён.
	if rec := call(h, http.MethodGet, "/whoami", "", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("unmatched anonymous: want 403, got %d %s", rec.Code, rec.Body.String())
	}
	// Правило совпало и требует аутентификации — 401.
	if rec := call(h, http.MethodGet, "/admin", "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("matched anonymous: want 401, got %d", rec.Code)
	}
	// Аутентифицированный пользователь на непокрытом пути тоже получает 403:
	// «дыра» в политике видна, а не обходится молча.
	admin := loginToken(t, h, "alice", "wonder")
	if rec := call(h, http.MethodGet, "/whoami", "", bearer(admin)); rec.Code != http.StatusForbidden {
		t.Fatalf("unmatched authenticated: want 403, got %d", rec.Code)
	}
}

func TestRulesPrefixMatchesSubpaths(t *testing.T) {
	rule := Match("/admin").Authenticated()
	if !rule.matches("/admin") || !rule.matches("/admin/users") || !rule.matches("/admin/users/42") {
		t.Fatal("pattern /admin must cover the path and its subpaths")
	}
	if rule.matches("/administrator") || rule.matches("/admin2/users") {
		t.Fatal("prefix matching must respect segment boundaries")
	}
	if !Match("/admin/**").Authenticated().matches("/admin/users") {
		t.Fatal("explicit /** must keep working")
	}
	if !Match("/").Authenticated().matches("/anything/here") {
		t.Fatal("Match(\"/\") must cover all paths")
	}

	h := newStack(t, statelessCfg(),
		WithAuthenticator(authenticator),
		WithRules(
			Match("/admin").HasRole("admin"),
			Match("/whoami").PermitAll(),
		),
	)

	user := loginToken(t, h, "bob", "builder")
	if rec := call(h, http.MethodGet, "/admin/users", "", bearer(user)); rec.Code != http.StatusForbidden {
		t.Fatalf("subpath rule for user: want 403, got %d %s", rec.Code, rec.Body.String())
	}
	admin := loginToken(t, h, "alice", "wonder")
	if rec := call(h, http.MethodGet, "/admin/users", "", bearer(admin)); rec.Code != 200 {
		t.Fatalf("subpath rule for admin: %d %s", rec.Code, rec.Body.String())
	}
	// /whoami разрешён отдельным правилом, несмотря на префикс /admin.
	if rec := call(h, http.MethodGet, "/whoami", "", nil); rec.Code != 200 {
		t.Fatalf("permitAll path: %d %s", rec.Code, rec.Body.String())
	}
}

func TestRulesFirstMatchWins(t *testing.T) {
	h := newStack(t, statelessCfg(),
		WithAuthenticator(authenticator),
		WithRules(
			Match("/admin/users").PermitAll(),
			Match("/admin").HasRole("admin"),
			AnyRequest().Authenticated(),
		),
	)
	if rec := call(h, http.MethodGet, "/admin/users", "", nil); rec.Code != 200 {
		t.Fatalf("first matching rule must win: %d %s", rec.Code, rec.Body.String())
	}
	if rec := call(h, http.MethodGet, "/admin", "", nil); rec.Code != 401 {
		t.Fatalf("later rule: want 401, got %d", rec.Code)
	}
}

// TestStartupWarnings: отсутствие AnyRequest и cookie.domain логируются.
func TestStartupWarnings(t *testing.T) {
	t.Run("rules without AnyRequest", func(t *testing.T) {
		log, buf := bufferLogger()
		useOptions(t, WithRules(Match("/admin").HasRole("admin")))
		if _, _ = handlerForTest(t, statelessCfg(), log); !strings.Contains(buf.String(), "AnyRequest") {
			t.Fatalf("missing AnyRequest warning: %q", buf.String())
		}
	})
	t.Run("rules with AnyRequest", func(t *testing.T) {
		log, buf := bufferLogger()
		useOptions(t, WithRules(Match("/admin").HasRole("admin"), AnyRequest().Authenticated()))
		if _, _ = handlerForTest(t, statelessCfg(), log); strings.Contains(buf.String(), "AnyRequest") {
			t.Fatalf("unexpected warning: %q", buf.String())
		}
	})
	t.Run("cookie domain", func(t *testing.T) {
		log, buf := bufferLogger()
		useOptions(t)
		cfg := statelessCfg()
		cfg.Cookie = &CookieSection{Name: "sid", Path: "/", Secure: true, HTTPOnly: true, SameSite: "lax", Domain: "example.com", Enabled: true}
		cfg.AllowCookieWithoutCSRF = true
		if _, _ = handlerForTest(t, cfg, log); !strings.Contains(buf.String(), "cookie domain is set") {
			t.Fatalf("missing cookie domain warning: %q", buf.String())
		}
	})
}

// ─────────────────────────────────────────────────────────────────────────
// A-06: правила применяются к logout/refresh/csrf, login остаётся публичным
// ─────────────────────────────────────────────────────────────────────────

func TestLoginStaysPublicUnderRules(t *testing.T) {
	h := newStack(t, statelessCfg(),
		WithAuthenticator(authenticator),
		WithRules(AnyRequest().HasRole("admin")),
	)
	// login не требует аутентификации, несмотря на правило для всех путей.
	if rec := call(h, http.MethodPost, "/auth/login", `{"username":"bob","password":"builder"}`, nil); rec.Code != 200 {
		t.Fatalf("login under rules: %d %s", rec.Code, rec.Body.String())
	}
}

func TestRulesApplyToLogoutAndRefresh(t *testing.T) {
	h := newStack(t, statelessCfg(),
		WithAuthenticator(authenticator),
		WithRules(AnyRequest().Authenticated()),
	)

	// Logout без аутентификации больше не доступен (CSRF-logout закрыт).
	if rec := call(h, http.MethodPost, "/auth/logout", "", nil); rec.Code != 401 {
		t.Fatalf("anonymous logout under rules: want 401, got %d %s", rec.Code, rec.Body.String())
	}

	access, refresh := loginPair(t, h, "alice", "wonder")

	// Refresh с валидным refresh-токеном, но без аутентификации, блокируется
	// правилом — значит, правила действительно применяются к /auth/refresh.
	if rec := call(h, http.MethodPost, "/auth/refresh", `{"refresh_token":"`+refresh+`"}`, nil); rec.Code != 401 {
		t.Fatalf("refresh under rules: want 401, got %d %s", rec.Code, rec.Body.String())
	}

	// Logout с аутентификацией проходит.
	if rec := call(h, http.MethodPost, "/auth/logout", "", bearer(access)); rec.Code != 204 {
		t.Fatalf("authenticated logout: %d %s", rec.Code, rec.Body.String())
	}
}

// TestRefreshPermittedByExplicitRule: правило PermitAll на refresh позволяет
// обновить пару даже с истёкшим access-токеном (он не фатален для
// «анонимных» встроенных роутов).
func TestRefreshPermittedByExplicitRule(t *testing.T) {
	cfg := statelessCfg()
	h := newStack(t, cfg,
		WithAuthenticator(authenticator),
		WithRules(
			Match("/auth/refresh").PermitAll(),
			AnyRequest().Authenticated(),
		),
	)
	_, refresh := loginPair(t, h, "alice", "wonder")

	now := time.Now()
	expiredAccess := mint(t, cfg, jwt.Claims{
		Subject:   "alice",
		Issuer:    "test",
		Audience:  []string{"test"},
		ExpiresAt: now.Add(-time.Minute),
		IssuedAt:  now.Add(-time.Hour),
		Extra:     map[string]any{"tok": tokenUseAccess},
	})

	// Refresh-тело предъявляется вместе с просроченным access-токеном.
	rec := call(h, http.MethodPost, "/auth/refresh", `{"refresh_token":"`+refresh+`"}`,
		map[string]string{"Authorization": "Bearer " + expiredAccess})
	if rec.Code != 200 {
		t.Fatalf("refresh with expired access: want 200, got %d %s", rec.Code, rec.Body.String())
	}
}

// TestRulesApplyToCSRF: /auth/csrf подчиняется правилам, но login — нет.
func TestRulesApplyToCSRF(t *testing.T) {
	h := newStack(t, csrfCfg(),
		WithAuthenticator(authenticator),
		WithRules(AnyRequest().Authenticated()),
	)
	if rec := call(h, http.MethodGet, "/auth/csrf", "", nil); rec.Code != 401 {
		t.Fatalf("anonymous csrf under rules: want 401, got %d %s", rec.Code, rec.Body.String())
	}

	rec := call(h, http.MethodPost, "/auth/login", `{"username":"alice","password":"wonder"}`, nil)
	sid := cookieValue(rec.Result().Cookies(), "sid")
	rec = call(h, http.MethodGet, "/auth/csrf", "", map[string]string{"Cookie": "sid=" + sid})
	if rec.Code != 200 {
		t.Fatalf("authenticated csrf: want 200, got %d %s", rec.Code, rec.Body.String())
	}
}

// ─────────────────────────────────────────────────────────────────────────
// A-09: Authorization только Bearer
// ─────────────────────────────────────────────────────────────────────────

func TestAuthorizationSchemeMustBeBearer(t *testing.T) {
	h := newStack(t, statelessCfg(), WithAuthenticator(authenticator))
	token := loginToken(t, h, "alice", "wonder")

	for _, header := range []string{
		"Basic dXNlcjpwYXNz",
		"Token " + token,
		token,    // голое значение без схемы
		"Bearer", // схема без токена
	} {
		rec := call(h, http.MethodGet, "/whoami", "", map[string]string{"Authorization": header})
		if rec.Code != 401 {
			t.Fatalf("header %q: want 401, got %d", header, rec.Code)
		}
		if strings.Contains(rec.Body.String(), "dXNlcjpwYXNz") || strings.Contains(rec.Body.String(), token) {
			t.Fatalf("authorization value leaked into response: %s", rec.Body.String())
		}
	}

	// Схема Bearer регистронезависима, токен принимается.
	if rec := call(h, http.MethodGet, "/whoami", "", map[string]string{"Authorization": "bearer " + token}); rec.Code != 200 {
		t.Fatalf("lowercase bearer: %d %s", rec.Code, rec.Body.String())
	}

	// Не-Bearer заголовок не откатывается на cookie-аутентификацию.
	cfg := cookieCfg()
	h2 := newStack(t, cfg, WithAuthenticator(authenticator))
	rec := call(h2, http.MethodPost, "/auth/login", `{"username":"alice","password":"wonder"}`, nil)
	sid := cookieValue(rec.Result().Cookies(), "sid")
	rec = call(h2, http.MethodGet, "/whoami", "", map[string]string{
		"Cookie":        "sid=" + sid,
		"Authorization": "Basic dXNlcjpwYXNz",
	})
	if rec.Code != 401 {
		t.Fatalf("basic + cookie: want 401, got %d", rec.Code)
	}
}

// ─────────────────────────────────────────────────────────────────────────
// A-10: валидация cookie
// ─────────────────────────────────────────────────────────────────────────

func TestCookieConfigValidation(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	newCfg := func(c *CookieSection) *Section {
		cfg := statelessCfg()
		cfg.Cookie = c
		cfg.AllowCookieWithoutCSRF = true
		return cfg
	}

	if _, err := newHandler(newCfg(&CookieSection{Name: "sid", Path: "/", SameSite: "none", Secure: false}), nil, NewMemoryStore(), log); err == nil {
		t.Fatal("same_site=none without secure must be rejected")
	}
	if _, err := newHandler(newCfg(&CookieSection{Name: "sid", Path: "/", SameSite: "none", Secure: true}), nil, NewMemoryStore(), log); err != nil {
		t.Fatalf("same_site=none with secure: %v", err)
	}

	// Префикс __Host- не навязывается, но его требования проверяются.
	if _, err := newHandler(newCfg(&CookieSection{Name: "__Host-sid", Path: "/", Secure: true, SameSite: "lax", Enabled: true}), nil, NewMemoryStore(), log); err != nil {
		t.Fatalf("valid __Host- cookie: %v", err)
	}
	for name, c := range map[string]*CookieSection{
		"insecure":    {Name: "__Host-sid", Path: "/", Secure: false, SameSite: "lax", Enabled: true},
		"with path":   {Name: "__Host-sid", Path: "/app", Secure: true, SameSite: "lax", Enabled: true},
		"with domain": {Name: "__Host-sid", Path: "/", Secure: true, SameSite: "lax", Domain: "example.com", Enabled: true},
	} {
		if _, err := newHandler(newCfg(c), nil, NewMemoryStore(), log); err == nil {
			t.Fatalf("__Host- cookie %s must be rejected", name)
		}
	}
}

// TestSessionCookieSameSiteNoneForcesSecure: хелпер не выпускает
// SameSite=None без Secure, даже если конфиг ошибочен.
func TestSessionCookieSameSiteNoneForcesSecure(t *testing.T) {
	cfg := &Section{Cookie: &CookieSection{Name: "sid", Path: "/", SameSite: "none", Secure: false}}
	cookie := SessionCookie(cfg, "v", 60)
	if !strings.Contains(cookie, "Secure") {
		t.Fatalf("SameSite=None without Secure: %s", cookie)
	}
	if !strings.Contains(cookie, "SameSite=None") {
		t.Fatalf("SameSite=None missing: %s", cookie)
	}
}

// ─────────────────────────────────────────────────────────────────────────
// A-11: замена сессии при логине, Session.Created и AbsoluteTTL
// ─────────────────────────────────────────────────────────────────────────

func TestLoginReplacesSessionCookie(t *testing.T) {
	cfg := statelessCfg()
	cfg.Mode = "stateful"
	cfg.Cookie = &CookieSection{Name: "sid", RefreshName: "sid_refresh", Path: "/", Secure: true, HTTPOnly: true, SameSite: "lax", Enabled: true}
	cfg.AllowCookieWithoutCSRF = true
	h := newStack(t, cfg, WithAuthenticator(authenticator))

	first := call(h, http.MethodPost, "/auth/login", `{"username":"alice","password":"wonder"}`, nil)
	sid1 := cookieValue(first.Result().Cookies(), "sid")
	refresh1 := cookieValue(first.Result().Cookies(), "sid_refresh")
	if sid1 == "" || refresh1 == "" {
		t.Fatalf("first login cookies: %+v", first.Result().Cookies())
	}

	second := call(h, http.MethodPost, "/auth/login", `{"username":"alice","password":"wonder"}`,
		map[string]string{"Cookie": "sid=" + sid1 + "; sid_refresh=" + refresh1})
	sid2 := cookieValue(second.Result().Cookies(), "sid")
	if sid2 == "" || sid2 == sid1 {
		t.Fatalf("session not replaced: old=%q new=%q", sid1, sid2)
	}

	// Старая cookie больше не действует (session fixation закрыта).
	if rec := call(h, http.MethodGet, "/whoami", "", map[string]string{"Cookie": "sid=" + sid1}); rec.Code != 401 {
		t.Fatalf("old session after login: want 401, got %d", rec.Code)
	}
	if rec := call(h, http.MethodGet, "/whoami", "", map[string]string{"Cookie": "sid=" + sid2}); rec.Code != 200 {
		t.Fatalf("new session: %d %s", rec.Code, rec.Body.String())
	}
}

// TestAbsoluteTTLStateful: цепочка, пережившая AbsoluteTTL, отклоняется,
// а сессия удаляется.
func TestAbsoluteTTLStateful(t *testing.T) {
	cfg := statelessCfg()
	cfg.Mode = "stateful"
	cfg.AbsoluteTTL = time.Hour
	cfg.Cookie = &CookieSection{Name: "sid", RefreshName: "sid_refresh", Path: "/", Secure: true, HTTPOnly: true, SameSite: "lax", Enabled: true}
	cfg.AllowCookieWithoutCSRF = true
	store := NewMemoryStore()
	h := newStack(t, cfg, WithAuthenticator(authenticator), WithStore(store))
	ctx := context.Background()

	rec := call(h, http.MethodPost, "/auth/login", `{"username":"alice","password":"wonder"}`, nil)
	sid := cookieValue(rec.Result().Cookies(), "sid")
	refreshID := cookieValue(rec.Result().Cookies(), "sid_refresh")
	if sid == "" || refreshID == "" {
		t.Fatal("no session cookies")
	}

	sess, ok := store.Get(ctx, sid)
	if !ok || sess.Created.IsZero() {
		t.Fatalf("session Created must be set: %+v", sess)
	}

	// Имитируем старую цепочку: обычный Expires ещё в будущем, Created — нет.
	sess.Created = time.Now().Add(-2 * time.Hour)
	if err := store.Put(ctx, sid, sess); err != nil {
		t.Fatal(err)
	}
	if rec := call(h, http.MethodGet, "/whoami", "", map[string]string{"Cookie": "sid=" + sid}); rec.Code != 401 {
		t.Fatalf("absolute ttl access: want 401, got %d %s", rec.Code, rec.Body.String())
	}
	if _, ok := store.Get(ctx, sid); ok {
		t.Fatal("expired session must be deleted")
	}

	refresh, ok := store.Get(ctx, refreshID)
	if !ok {
		t.Fatal("refresh session missing")
	}
	refresh.Created = time.Now().Add(-2 * time.Hour)
	if err := store.Put(ctx, refreshID, refresh); err != nil {
		t.Fatal(err)
	}
	if rec := call(h, http.MethodPost, "/auth/refresh", "", map[string]string{"Cookie": "sid_refresh=" + refreshID}); rec.Code != 401 {
		t.Fatalf("absolute ttl refresh: want 401, got %d %s", rec.Code, rec.Body.String())
	}
	if _, ok := store.Get(ctx, refreshID); ok {
		t.Fatal("expired refresh session must be deleted")
	}
}

// TestAbsoluteTTLStateless: токены с началом цепочки за пределами
// AbsoluteTTL отклоняются, ротация сохраняет auth_time.
func TestAbsoluteTTLStateless(t *testing.T) {
	cfg := statelessCfg()
	cfg.AbsoluteTTL = time.Hour
	h := newStack(t, cfg, WithAuthenticator(authenticator))

	access, refresh := loginPair(t, h, "alice", "wonder")
	if rec := call(h, http.MethodGet, "/whoami", "", bearer(access)); rec.Code != 200 {
		t.Fatalf("fresh access: %d %s", rec.Code, rec.Body.String())
	}

	// Токен с началом цепочки два часа назад отклоняется.
	now := time.Now()
	old := mint(t, cfg, jwt.Claims{
		Subject:   "alice",
		Issuer:    "test",
		Audience:  []string{"test"},
		AuthTime:  now.Add(-2 * time.Hour),
		ExpiresAt: now.Add(time.Minute),
		IssuedAt:  now,
		Extra:     map[string]any{"tok": tokenUseAccess},
	})
	if rec := call(h, http.MethodGet, "/whoami", "", bearer(old)); rec.Code != 401 {
		t.Fatalf("absolute ttl access: want 401, got %d", rec.Code)
	}

	oldRefresh := mint(t, cfg, jwt.Claims{
		Subject:   "alice",
		Issuer:    "test",
		Audience:  []string{"test"},
		AuthTime:  now.Add(-2 * time.Hour),
		ExpiresAt: now.Add(time.Hour),
		IssuedAt:  now,
		Extra:     map[string]any{"tok": tokenUseRefresh},
	})
	if rec := call(h, http.MethodPost, "/auth/refresh", `{"refresh_token":"`+oldRefresh+`"}`, nil); rec.Code != 401 {
		t.Fatalf("absolute ttl refresh: want 401, got %d", rec.Code)
	}

	// Ротация сохраняет начало цепочки: новый refresh тоже несёт auth_time.
	next := refreshCall(t, h, "", refresh)
	claims := decodeClaims(t, next.refresh)
	if _, ok := claims["auth_time"]; !ok {
		t.Fatal("rotated token must keep auth_time")
	}
}

// TestRefreshKeepsSessionStart: ротация не сдвигает Session.Created.
func TestRefreshKeepsSessionStart(t *testing.T) {
	cfg := statelessCfg()
	cfg.Mode = "stateful"
	cfg.AbsoluteTTL = time.Hour
	cfg.Cookie = &CookieSection{Name: "sid", RefreshName: "sid_refresh", Path: "/", Secure: true, HTTPOnly: true, SameSite: "lax", Enabled: true}
	cfg.AllowCookieWithoutCSRF = true
	store := NewMemoryStore()
	h := newStack(t, cfg, WithAuthenticator(authenticator), WithStore(store))
	ctx := context.Background()

	login := call(h, http.MethodPost, "/auth/login", `{"username":"alice","password":"wonder"}`, nil)
	sid := cookieValue(login.Result().Cookies(), "sid")
	refreshID := cookieValue(login.Result().Cookies(), "sid_refresh")
	before, ok := store.Get(ctx, sid)
	if !ok {
		t.Fatal("session missing after login")
	}

	rec := call(h, http.MethodPost, "/auth/refresh", "", map[string]string{"Cookie": "sid_refresh=" + refreshID})
	if rec.Code != 200 {
		t.Fatalf("refresh: %d %s", rec.Code, rec.Body.String())
	}
	newSID := cookieValue(rec.Result().Cookies(), "sid")
	after, ok := store.Get(ctx, newSID)
	if !ok {
		t.Fatal("rotated session missing")
	}
	if !after.Created.Equal(before.Created) {
		t.Fatalf("Created moved on rotation: before=%v after=%v", before.Created, after.Created)
	}
}

// TestLegacySessionWithoutCreatedAccepted: сессии, записанные до появления
// Created, не разлогиниваются при обновлении — проверяется только Expires.
func TestLegacySessionWithoutCreatedAccepted(t *testing.T) {
	cfg := statelessCfg()
	cfg.Mode = "stateful"
	cfg.AbsoluteTTL = time.Hour
	store := NewMemoryStore()
	h := newStack(t, cfg, WithAuthenticator(authenticator), WithStore(store))

	if err := store.Put(context.Background(), "legacy", &Session{
		Subject: "alice",
		Expires: time.Now().Add(time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	if rec := call(h, http.MethodGet, "/whoami", "", map[string]string{"Cookie": "sid=legacy"}); rec.Code != 200 {
		t.Fatalf("legacy session: %d %s", rec.Code, rec.Body.String())
	}
}

// ─── helpers ─────────────────────────────────────────────────────────────

// useOptions подменяет глобальные опции auth (для юнит-тестов handler).
func useOptions(t *testing.T, opts ...Option) {
	t.Helper()
	o := &options{overrides: map[string]any{}, disabled: map[string]bool{}}
	for _, opt := range opts {
		opt(o)
	}
	authOpts = o
	t.Cleanup(func() { authOpts = nil })
}

// bufferLogger собирает вывод логгера для проверки предупреждений старта.
func bufferLogger() (*slog.Logger, *bytes.Buffer) {
	var buf bytes.Buffer
	return slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})), &buf
}

// handlerForTest создаёт handler напрямую, вне DI и роутера.
func handlerForTest(t *testing.T, cfg *Section, log *slog.Logger) (*handler, Store) {
	t.Helper()
	signer, err := NewSigner(cfg)
	if err != nil {
		t.Fatalf("signer: %v", err)
	}
	store := NewMemoryStore()
	h, err := newHandler(cfg, signer, store, log)
	if err != nil {
		t.Fatalf("handler: %v", err)
	}
	return h, store
}

// mint подписывает произвольные claims ключом секции — для негативных тестов.
func mint(t *testing.T, cfg *Section, claims jwt.Claims) string {
	t.Helper()
	signer, err := jwt.NewSigner(jwt.Key{
		Algorithm: jwt.Algorithm(cfg.Algorithm),
		Secret:    []byte(cfg.Secret.Reveal()),
		KeyID:     cfg.KeyID,
	})
	if err != nil {
		t.Fatalf("mint signer: %v", err)
	}
	token, err := signer.Sign(claims)
	if err != nil {
		t.Fatalf("mint: %v", err)
	}
	return token
}

// bearer — заголовки запроса с Bearer-токеном.
func bearer(token string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + token}
}

// decodeHeader разбирает JWT-заголовок.
func decodeHeader(t *testing.T, token string) map[string]any {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("malformed jwt: %q", token)
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		t.Fatalf("header: %v", err)
	}
	var header map[string]any
	if err := json.Unmarshal(raw, &header); err != nil {
		t.Fatalf("header: %v", err)
	}
	return header
}

// TestCookieRequiresCSRFOnStartup: cookie-режим без CSRF — ошибка старта,
// если явно не разрешён allow_cookie_without_csrf (A-02, WP1).
func TestCookieRequiresCSRFOnStartup(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	cfg := statelessCfg()
	cfg.Cookie = &CookieSection{
		Enabled: true, Name: "sid", RefreshName: "sid_refresh",
		Path: "/", Secure: true, HTTPOnly: true, SameSite: "lax",
	}
	if _, err := newHandler(cfg, nil, NewMemoryStore(), log); err == nil {
		t.Fatal("cookie.enabled=true without csrf must fail startup")
	}
	cfg.AllowCookieWithoutCSRF = true
	if _, err := newHandler(cfg, nil, NewMemoryStore(), log); err != nil {
		t.Fatalf("explicit allow_cookie_without_csrf: %v", err)
	}
}

// TestCSRFOriginChecks: Origin/Referer — второй слой CSRF (WP1).
func TestCSRFOriginChecks(t *testing.T) {
	loginAndCSRF := func(t *testing.T, cfg *Section) (http.Handler, string, string) {
		t.Helper()
		h := newStack(t, cfg, WithAuthenticator(authenticator))
		rec := call(h, http.MethodPost, "/auth/login", `{"username":"alice","password":"wonder"}`, nil)
		if rec.Code != 200 {
			t.Fatalf("login: %d %s", rec.Code, rec.Body.String())
		}
		sid := cookieValue(rec.Result().Cookies(), "sid")
		rec = call(h, http.MethodGet, "/auth/csrf", "", nil)
		var csrf struct {
			Token string `json:"csrf_token"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &csrf); err != nil || csrf.Token == "" {
			t.Fatalf("csrf token: %s", rec.Body.String())
		}
		return h, sid, csrf.Token
	}

	t.Run("same origin allowed", func(t *testing.T) {
		h, sid, token := loginAndCSRF(t, csrfCfg())
		rec := call(h, http.MethodPost, "/mutate", "", map[string]string{
			"Cookie":   "sid=" + sid + "; csrf_token=" + token,
			HeaderCSRF: token,
			"Origin":   "http://example.com",
		})
		if rec.Code != 200 {
			t.Fatalf("same-origin: %d %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("foreign origin rejected", func(t *testing.T) {
		h, sid, token := loginAndCSRF(t, csrfCfg())
		for _, origin := range []string{"https://evil.example", "null"} {
			rec := call(h, http.MethodPost, "/mutate", "", map[string]string{
				"Cookie":   "sid=" + sid + "; csrf_token=" + token,
				HeaderCSRF: token,
				"Origin":   origin,
			})
			if rec.Code != 403 {
				t.Fatalf("origin %q: want 403, got %d %s", origin, rec.Code, rec.Body.String())
			}
		}
		rec := call(h, http.MethodPost, "/mutate", "", map[string]string{
			"Cookie":   "sid=" + sid + "; csrf_token=" + token,
			HeaderCSRF: token,
			"Referer":  "https://evil.example/page",
		})
		if rec.Code != 403 {
			t.Fatalf("foreign referer: want 403, got %d %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("trusted origin allowed", func(t *testing.T) {
		cfg := csrfCfg()
		cfg.TrustedOrigins = []string{"https://app.example.com"}
		h, sid, token := loginAndCSRF(t, cfg)
		rec := call(h, http.MethodPost, "/mutate", "", map[string]string{
			"Cookie":   "sid=" + sid + "; csrf_token=" + token,
			HeaderCSRF: token,
			"Origin":   "https://app.example.com",
		})
		if rec.Code != 200 {
			t.Fatalf("trusted origin: %d %s", rec.Code, rec.Body.String())
		}
	})
}
