package auth

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/baibeicha/flecta/config"
	"github.com/baibeicha/flecta/di"
	"github.com/baibeicha/flecta/web"
)

func statelessCfg() *Section {
	return &Section{
		Mode:       "stateless",
		Algorithm:  "HS256",
		Issuer:     "test",
		Secret:     config.Secret(testSecret),
		TTL:        time.Minute,
		RefreshTTL: time.Hour,
	}
}

func authenticator(_ context.Context, c Credentials) (*Principal, error) {
	switch {
	case c.Username == "alice" && c.Password == "wonder":
		return NewPrincipal("alice").WithRoles("admin").WithScopes("users:read"), nil
	case c.Username == "bob" && c.Password == "builder":
		return NewPrincipal("bob").WithRoles("user"), nil
	}
	return nil, errors.New("bad credentials")
}

// testSecret — HS256-секрет длиной не меньше jwt.MinHMACSecretBytes.
const testSecret = "0123456789abcdef0123456789abcdef"

func newStack(t *testing.T, cfg *Section, opts ...Option) http.Handler {
	t.Helper()

	o := &options{overrides: map[string]any{}, disabled: map[string]bool{}}
	for _, opt := range opts {
		opt(o)
	}
	authOpts = o
	t.Cleanup(func() { authOpts = nil })

	c := di.New()
	provide := func(p di.Provider) {
		t.Helper()
		if err := c.Provide(p); err != nil {
			t.Fatal(err)
		}
	}
	provide(di.Provider{Value: cfg})
	provide(di.Provider{Value: slog.New(slog.DiscardHandler)})
	provide(di.Provider{Ctor: NewSigner})
	provide(di.Provider{Ctor: NewStore})
	provide(di.Provider{Ctor: NewEncoder})
	provide(di.Provider{Ctor: newHandler})
	provide(di.Provider{Ctor: newAuthorization, Scoped: true})
	provide(di.Provider{Ctor: newController})

	if err := c.Build(context.Background()); err != nil {
		t.Fatalf("build: %v", err)
	}
	ctrl, err := c.Resolve[*Controller]()
	if err != nil {
		t.Fatalf("controller: %v", err)
	}

	r := web.NewRouter()
	r.RegisterMiddleware(web.MWRecover, web.Recover())
	r.RegisterMiddleware(web.MWScope, web.Scopes(c))
	r.RegisterMiddlewareAfter(web.MWScope, web.MWAuth, Middleware())

	ctrl.Routes(r)
	r.GET("/admin", func(context.Context) (map[string]string, error) {
		return map[string]string{"ok": "1"}, nil
	})
	r.GET("/admin/users", func(context.Context) (map[string]string, error) {
		return map[string]string{"ok": "users"}, nil
	})
	r.POST("/mutate", func(context.Context) (map[string]string, error) {
		return map[string]string{"ok": "1"}, nil
	})
	r.GET("/whoami", func(ctx context.Context) (map[string]string, error) {
		return map[string]string{"subject": From(ctx).Subject()}, nil
	})

	if err := r.FreezeDefault(); err != nil {
		t.Fatalf("freeze: %v", err)
	}
	return r
}

func call(h http.Handler, method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

type tokenPair struct {
	access  string
	refresh string
}

func cookieValue(cookies []*http.Cookie, name string) string {
	for _, c := range cookies {
		if c.Name == name {
			return c.Value
		}
	}
	return ""
}

// withCSRF получает double-submit токен через /auth/csrf и добавляет его в
// cookie и заголовок X-CSRF-Token: unsafe-запросы в cookie-режиме обязаны
// предъявлять оба значения (A-02).
func withCSRF(t *testing.T, h http.Handler, cookies string) map[string]string {
	t.Helper()
	rec := call(h, http.MethodGet, "/auth/csrf", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("csrf: %d %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Token string `json:"csrf_token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.Token == "" {
		t.Fatalf("csrf token: %s (%v)", rec.Body.String(), err)
	}
	if cookies != "" {
		cookies += "; "
	}
	return map[string]string{
		"Cookie":   cookies + "csrf_token=" + resp.Token,
		HeaderCSRF: resp.Token,
	}
}

func loginPair(t *testing.T, h http.Handler, user, pass string) (access, refresh string) {
	t.Helper()
	body := `{"username":"` + user + `","password":"` + pass + `"}`
	rec := call(h, http.MethodPost, "/auth/login", body, nil)
	if rec.Code != 200 {
		t.Fatalf("login: %d %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Token        string `json:"token"`
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	return resp.Token, resp.RefreshToken
}

func loginToken(t *testing.T, h http.Handler, user, pass string) string {
	t.Helper()
	access, _ := loginPair(t, h, user, pass)
	return access
}

func refreshCall(t *testing.T, h http.Handler, access, refresh string) tokenPair {
	t.Helper()
	body := ""
	if refresh != "" {
		body = `{"refresh_token":"` + refresh + `"}`
	}
	headers := map[string]string{}
	if access != "" {
		headers["Authorization"] = "Bearer " + access
	}
	rec := call(h, http.MethodPost, "/auth/refresh", body, headers)
	if rec.Code != 200 {
		t.Fatalf("refresh: %d %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Token        string `json:"token"`
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	return tokenPair{access: resp.Token, refresh: resp.RefreshToken}
}

func TestStatelessLoginAndMe(t *testing.T) {
	h := newStack(t, statelessCfg(), WithAuthenticator(authenticator))

	token := loginToken(t, h, "alice", "wonder")
	if token == "" {
		t.Fatal("empty token")
	}

	rec := call(h, http.MethodGet, "/whoami", "", map[string]string{"Authorization": "Bearer " + token})
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"subject":"alice"`) {
		t.Fatalf("whoami: %d %s", rec.Code, rec.Body.String())
	}

	rec = call(h, http.MethodGet, "/auth/me", "", map[string]string{"Authorization": "Bearer " + token})
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"roles":["admin"]`) {
		t.Fatalf("me: %d %s", rec.Code, rec.Body.String())
	}

	rec = call(h, http.MethodGet, "/whoami", "", map[string]string{"Authorization": "Bearer broken"})
	if rec.Code != 401 {
		t.Fatalf("broken token: %d", rec.Code)
	}
}

func TestLoginBadCredentials(t *testing.T) {
	h := newStack(t, statelessCfg(), WithAuthenticator(authenticator))
	rec := call(h, http.MethodPost, "/auth/login", `{"username":"alice","password":"nope"}`, nil)
	if rec.Code != 401 {
		t.Fatalf("want 401, got %d", rec.Code)
	}
}

func TestStatelessRefresh(t *testing.T) {
	h := newStack(t, statelessCfg(), WithAuthenticator(authenticator))
	access, refresh := loginPair(t, h, "alice", "wonder")
	if refresh == "" {
		t.Fatal("empty refresh token")
	}

	pair := refreshCall(t, h, "", refresh)
	if pair.access == "" || pair.access == access {
		t.Fatalf("access token: %q", pair.access)
	}
	if pair.refresh == "" || pair.refresh == refresh {
		t.Fatalf("refresh token: %q", pair.refresh)
	}

	// Новый access работает, старый refresh — уже нет (ротация).
	rec := call(h, http.MethodGet, "/whoami", "", map[string]string{"Authorization": "Bearer " + pair.access})
	if rec.Code != 200 {
		t.Fatalf("new access: %d %s", rec.Code, rec.Body.String())
	}
	rec = call(h, http.MethodPost, "/auth/refresh", `{"refresh_token":"`+refresh+`"}`, nil)
	if rec.Code != 401 {
		t.Fatalf("old refresh: want 401, got %d %s", rec.Code, rec.Body.String())
	}
}

func TestStatefulLoginCookie(t *testing.T) {
	cfg := statelessCfg()
	cfg.Mode = "stateful"
	cfg.CSRF = true
	cfg.Cookie = &CookieSection{Enabled: true, Name: "sid", Path: "/", HTTPOnly: true, SameSite: "lax"}

	h := newStack(t, cfg, WithAuthenticator(authenticator))

	rec := call(h, http.MethodPost, "/auth/login", `{"username":"alice","password":"wonder"}`, nil)
	if rec.Code != 200 {
		t.Fatalf("login: %d %s", rec.Code, rec.Body.String())
	}
	cookies := rec.Result().Cookies()
	sid := cookieValue(cookies, "sid")
	refreshID := cookieValue(cookies, "sid_refresh")
	if sid == "" || refreshID == "" {
		t.Fatalf("cookies: %+v", cookies)
	}

	rec = call(h, http.MethodGet, "/whoami", "", map[string]string{"Cookie": "sid=" + sid})
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "alice") {
		t.Fatalf("whoami: %d %s", rec.Code, rec.Body.String())
	}

	rec = call(h, http.MethodPost, "/auth/logout", "",
		withCSRF(t, h, "sid="+sid+"; sid_refresh="+refreshID))
	if rec.Code != 204 {
		t.Fatalf("logout: %d %s", rec.Code, rec.Body.String())
	}
	rec = call(h, http.MethodGet, "/whoami", "", map[string]string{"Cookie": "sid=" + sid})
	if rec.Code != 401 {
		t.Fatalf("after logout: %d", rec.Code)
	}
}

func TestRules(t *testing.T) {
	h := newStack(t, statelessCfg(),
		WithAuthenticator(authenticator),
		WithRules(
			Match("/admin").HasRole("admin"),
			AnyRequest().Authenticated(),
		),
	)

	rec := call(h, http.MethodGet, "/admin", "", nil)
	if rec.Code != 401 {
		t.Fatalf("anonymous: %d", rec.Code)
	}

	admin := loginToken(t, h, "alice", "wonder")
	rec = call(h, http.MethodGet, "/admin", "", map[string]string{"Authorization": "Bearer " + admin})
	if rec.Code != 200 {
		t.Fatalf("admin: %d %s", rec.Code, rec.Body.String())
	}

	user := loginToken(t, h, "bob", "builder")
	rec = call(h, http.MethodGet, "/admin", "", map[string]string{"Authorization": "Bearer " + user})
	if rec.Code != 403 {
		t.Fatalf("user: %d %s", rec.Code, rec.Body.String())
	}

	rec = call(h, http.MethodGet, "/whoami", "", map[string]string{"Authorization": "Bearer " + user})
	if rec.Code != 200 {
		t.Fatalf("user whoami: %d", rec.Code)
	}
}

func TestStatefulRefreshRotates(t *testing.T) {
	cfg := statelessCfg()
	cfg.Mode = "stateful"
	cfg.CSRF = true
	cfg.Cookie = &CookieSection{Enabled: true, Name: "sid", RefreshName: "sid_refresh", Path: "/", Secure: true, HTTPOnly: true, SameSite: "lax"}
	h := newStack(t, cfg, WithAuthenticator(authenticator))

	rec := call(h, http.MethodPost, "/auth/login", `{"username":"bob","password":"builder"}`, nil)
	sid := cookieValue(rec.Result().Cookies(), "sid")
	refreshID := cookieValue(rec.Result().Cookies(), "sid_refresh")
	if sid == "" || refreshID == "" {
		t.Fatal("no session cookies")
	}

	// Access-сессию нельзя предъявить как refresh.
	rec = call(h, http.MethodPost, "/auth/refresh", "", withCSRF(t, h, "sid="+sid))
	if rec.Code != 401 {
		t.Fatalf("access as refresh: want 401, got %d", rec.Code)
	}

	rec = call(h, http.MethodPost, "/auth/refresh", "",
		withCSRF(t, h, "sid="+sid+"; sid_refresh="+refreshID))
	if rec.Code != 200 {
		t.Fatalf("refresh: %d %s", rec.Code, rec.Body.String())
	}
	newSID := cookieValue(rec.Result().Cookies(), "sid")
	newRefresh := cookieValue(rec.Result().Cookies(), "sid_refresh")
	if newSID == "" || newSID == sid {
		t.Fatalf("session not rotated: old=%q new=%q", sid, newSID)
	}
	if newRefresh == "" || newRefresh == refreshID {
		t.Fatalf("refresh not rotated: old=%q new=%q", refreshID, newRefresh)
	}

	rec = call(h, http.MethodGet, "/whoami", "", map[string]string{"Cookie": "sid=" + sid})
	if rec.Code != 401 {
		t.Fatalf("old session still valid: %d", rec.Code)
	}
	rec = call(h, http.MethodPost, "/auth/refresh", "", withCSRF(t, h, "sid_refresh="+refreshID))
	if rec.Code != 401 {
		t.Fatalf("old refresh still valid: %d", rec.Code)
	}
	rec = call(h, http.MethodGet, "/whoami", "", map[string]string{"Cookie": "sid=" + newSID})
	if rec.Code != 200 {
		t.Fatalf("new session: %d", rec.Code)
	}
	rec = call(h, http.MethodPost, "/auth/refresh", "", withCSRF(t, h, "sid_refresh="+newRefresh))
	if rec.Code != 200 {
		t.Fatalf("new refresh: %d %s", rec.Code, rec.Body.String())
	}
}
