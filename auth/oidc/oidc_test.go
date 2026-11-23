package oidc_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	jsonv2 "encoding/json/v2"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/auth"
	"github.com/baibeicha/flecta/auth/jwt"
	"github.com/baibeicha/flecta/auth/oidc"
	"github.com/baibeicha/flecta/auth/oidc/dpop"
	"github.com/baibeicha/flecta/web"
)

// testSecret — секрет HS256 длиной не меньше 32 байт (требование auth).
const testSecret = "0123456789abcdef0123456789abcdef"

// ─── фейковый OIDC-провайдер ──────────────────────────────────────────────

type fakeProvider struct {
	srv          *httptest.Server
	key          *rsa.PrivateKey
	clientID     string
	clientSecret string
	nonce        string

	mu             sync.Mutex
	tokenDelay     time.Duration
	introspections int
	inactiveToken  string
}

func newFakeProvider(t *testing.T) *fakeProvider {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeProvider{key: key, clientID: "client", clientSecret: "secret"}

	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{
			"issuer":                 f.srv.URL,
			"authorization_endpoint": f.srv.URL + "/authorize",
			"token_endpoint":         f.srv.URL + "/token",
			"jwks_uri":               f.srv.URL + "/jwks",
			"introspection_endpoint": f.srv.URL + "/introspect",
			"end_session_endpoint":   f.srv.URL + "/logout",
		})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, r *http.Request) {
		e := big.NewInt(int64(key.E)).Bytes()
		writeJSON(w, map[string]any{
			"keys": []any{map[string]any{
				"kty": "RSA",
				"kid": "test",
				"use": "sig",
				"alg": "RS256",
				"n":   base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
				"e":   base64.RawURLEncoding.EncodeToString(e),
			}},
		})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = r.ParseForm()
		if r.Form.Get("grant_type") != "authorization_code" || r.Form.Get("code") == "" {
			http.Error(w, "bad grant", http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		delay := f.tokenDelay
		f.mu.Unlock()
		if delay > 0 {
			time.Sleep(delay)
		}
		idToken := f.sign(t, map[string]any{
			"iss":          f.srv.URL,
			"aud":          f.clientID,
			"sub":          "alice",
			"exp":          time.Now().Add(time.Hour).Unix(),
			"iat":          time.Now().Unix(),
			"nonce":        f.nonce,
			"scope":        "read write",
			"realm_access": map[string]any{"roles": []string{"admin"}},
		})
		writeJSON(w, map[string]any{
			"access_token": "access-" + idToken,
			"token_type":   "Bearer",
			"expires_in":   3600,
			"id_token":     idToken,
		})
	})
	mux.HandleFunc("/introspect", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if _, _, ok := r.BasicAuth(); !ok {
			http.Error(w, "auth required", http.StatusUnauthorized)
			return
		}
		_ = r.ParseForm()
		f.mu.Lock()
		f.introspections++
		inactive := f.inactiveToken
		f.mu.Unlock()
		if inactive != "" && r.Form.Get("token") == inactive {
			writeJSON(w, map[string]any{"active": false})
			return
		}
		writeJSON(w, map[string]any{
			"active":       true,
			"sub":          "bob",
			"scope":        "read",
			"realm_access": map[string]any{"roles": []string{"admin"}},
		})
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeProvider) sign(t *testing.T, claims map[string]any) string {
	t.Helper()
	der := x509.MarshalPKCS1PrivateKey(f.key)
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: der})
	signer, err := jwt.NewSigner(jwt.Key{Algorithm: jwt.RS256, PrivatePEM: pemBytes})
	if err != nil {
		t.Fatal(err)
	}

	c := jwt.Claims{Extra: claims}
	if v, ok := claims["sub"].(string); ok {
		c.Subject = v
	}
	if v, ok := claims["iss"].(string); ok {
		c.Issuer = v
	}
	if v, ok := claims["aud"].(string); ok {
		c.Audience = []string{v}
	}
	if v, ok := claims["exp"].(int64); ok {
		c.ExpiresAt = time.Unix(v, 0)
	}
	delete(claims, "sub")
	delete(claims, "iss")
	delete(claims, "aud")
	delete(claims, "exp")

	token, err := signer.Sign(c)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

// accessToken — токен для resource server (aud=api).
func (f *fakeProvider) accessToken(t *testing.T, audience string, roles []string) string {
	t.Helper()
	return f.sign(t, map[string]any{
		"iss":          f.srv.URL,
		"aud":          audience,
		"sub":          "alice",
		"exp":          time.Now().Add(time.Hour).Unix(),
		"iat":          time.Now().Unix(),
		"scope":        "read write",
		"realm_access": map[string]any{"roles": roles},
	})
}

// typedToken — подписанный токен с произвольными claims (typ, token_use, azp).
func (f *fakeProvider) typedToken(t *testing.T, extra map[string]any) string {
	t.Helper()
	claims := map[string]any{
		"iss":          f.srv.URL,
		"aud":          "api",
		"sub":          "alice",
		"exp":          time.Now().Add(time.Hour).Unix(),
		"iat":          time.Now().Unix(),
		"scope":        "read write",
		"realm_access": map[string]any{"roles": []string{"admin"}},
	}
	for k, v := range extra {
		claims[k] = v
	}
	return f.sign(t, claims)
}

// setTokenDelay задаёт задержку ответа token endpoint (O-03).
func (f *fakeProvider) setTokenDelay(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tokenDelay = d
}

// setInactiveToken помечает токен как неактивный для introspection (O-08).
func (f *fakeProvider) setInactiveToken(token string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.inactiveToken = token
}

// introspectionHits — сколько раз вызван introspection endpoint.
func (f *fakeProvider) introspectionHits() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.introspections
}

// ─── приложение ───────────────────────────────────────────────────────────

var enableOnce sync.Once

// enableAll включает модули с fail-closed правилами (AnyRequest().Authenticated):
// так проверяется, что OIDC-эндпоинты входа/выхода действительно публичны
// (O-04), а не проходят случайно из-за отсутствия правил.
func enableAll() {
	enableOnce.Do(func() {
		web.Enable()
		auth.Enable(auth.WithRules(auth.AnyRequest().Authenticated()))
		oidc.Enable()
	})
}

type testController struct{}

func (testController) Routes(r *web.Router) {
	r.GET("/admin", func(context.Context) (map[string]string, error) {
		return map[string]string{"ok": "1"}, nil
	}, web.HasRole("admin"))

	r.GET("/whoami", func(ctx context.Context) (map[string]string, error) {
		return map[string]string{"subject": auth.From(ctx).Subject()}, nil
	})
}

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func buildApp(t *testing.T, cfg string) (*flecta.App, string) {
	t.Helper()
	enableAll()
	app := flecta.New(
		flecta.WithConfig(writeConfig(t, cfg)),
		flecta.Of(func() *testController { return &testController{} }),
	)
	ctx := context.Background()
	if err := app.Build(ctx); err != nil {
		t.Fatalf("build: %v", err)
	}
	t.Cleanup(func() { _ = app.Close(context.WithoutCancel(ctx)) })

	srv, err := app.Container().Resolve[*web.Server]()
	if err != nil {
		t.Fatalf("server: %v", err)
	}
	return app, "http://" + srv.Addr()
}

func rsConfig(issuer, extraOIDC string) string {
	return `{"flecta":{
		"http":{"addr":"127.0.0.1:0"},
		"log":{"level":"error"},
		"auth":{"mode":"stateless","alg":"HS256","secret":"` + testSecret + `"},
		"oidc":{"issuer":"` + issuer + `","audience":"api","resource_server":true,
			"public_url":"https://api.example.test","roles_claim":"realm_access.roles"` + extraOIDC + `}
	}}`
}

func loginConfig(issuer string) string {
	return loginConfigExtra(issuer, "")
}

// loginConfigExtra — login-конфиг с дополнительными полями секции oidc
// (extraOIDC начинается с запятой).
func loginConfigExtra(issuer, extraOIDC string) string {
	return `{"flecta":{
		"http":{"addr":"127.0.0.1:0"},
		"log":{"level":"error"},
		"auth":{"mode":"stateful","alg":"HS256","secret":"` + testSecret + `","cookie":{"name":"sid","secure":false,"same_site":"lax","enabled":true},"csrf":true},
		"oidc":{"issuer":"` + issuer + `","client_id":"client","client_secret":"secret","login":true,
			"resource_server":false,"cookie_secure":false,"session_ttl":"1h",
			"roles_claim":"realm_access.roles"` + extraOIDC + `}
	}}`
}

func writeJSON(w http.ResponseWriter, v any) {
	data, err := jsonv2.Marshal(v)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	_, _ = w.Write(data)
}

func noRedirectClient() *http.Client {
	return &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// ─── resource server ──────────────────────────────────────────────────────

func TestResourceServerJWT(t *testing.T) {
	f := newFakeProvider(t)
	_, base := buildApp(t, rsConfig(f.srv.URL, ""))

	token := f.accessToken(t, "api", []string{"admin"})
	req, _ := http.NewRequest(http.MethodGet, base+"/admin", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("admin with token: %d", resp.StatusCode)
	}

	// неверная аудитория
	bad := f.accessToken(t, "other", []string{"admin"})
	req, _ = http.NewRequest(http.MethodGet, base+"/admin", nil)
	req.Header.Set("Authorization", "Bearer "+bad)
	resp, _ = http.DefaultClient.Do(req)
	_ = resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("wrong audience: %d", resp.StatusCode)
	}

	// токен без aud отвергается при непустом ожидаемом audience
	noAud := f.sign(t, map[string]any{
		"iss":   f.srv.URL,
		"sub":   "alice",
		"exp":   time.Now().Add(time.Hour).Unix(),
		"scope": "read write",
	})
	req, _ = http.NewRequest(http.MethodGet, base+"/admin", nil)
	req.Header.Set("Authorization", "Bearer "+noAud)
	resp, _ = http.DefaultClient.Do(req)
	_ = resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("empty audience: %d", resp.StatusCode)
	}

	// без токена — гейт 401
	resp, _ = http.Get(base + "/admin")
	_ = resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("anonymous: %d", resp.StatusCode)
	}
}

func TestResourceServerIntrospection(t *testing.T) {
	f := newFakeProvider(t)
	cfg := rsConfig(f.srv.URL, `,"introspection":true,"client_id":"client","client_secret":"secret"`)
	_, base := buildApp(t, cfg)

	req, _ := http.NewRequest(http.MethodGet, base+"/whoami", nil)
	req.Header.Set("Authorization", "Bearer opaque-token")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("introspection: %d", resp.StatusCode)
	}
}

// TestAudienceRequired проверяет, что resource server без audience не
// стартует: иначе проверка aud отключена и принимаются токены других клиентов.
func TestAudienceRequired(t *testing.T) {
	f := newFakeProvider(t)

	// NewProvider проверяет audience до discovery, поэтому адрес IdP здесь
	// заведомо недоступен.
	_, err := oidc.NewProvider(context.Background(), &oidc.Section{
		Issuer:         "http://127.0.0.1:1",
		ResourceServer: true,
	})
	if !errors.Is(err, oidc.ErrAudienceRequired) {
		t.Fatalf("NewProvider without audience: %v", err)
	}

	p, err := oidc.NewProvider(context.Background(), &oidc.Section{
		Issuer:         f.srv.URL,
		Audience:       "api",
		ResourceServer: true,
	})
	if err != nil {
		t.Fatalf("NewProvider with audience: %v", err)
	}

	// NewService проверяет ту же секцию независимо от провайдера.
	if _, err := oidc.NewService(p, &oidc.Section{
		Issuer:         f.srv.URL,
		ResourceServer: true,
	}, nil, nil); !errors.Is(err, oidc.ErrAudienceRequired) {
		t.Fatalf("NewService without audience: %v", err)
	}
	if _, err := oidc.NewService(p, &oidc.Section{
		Issuer:         f.srv.URL,
		Audience:       "api",
		ResourceServer: true,
	}, nil, nil); err != nil {
		t.Fatalf("NewService with audience: %v", err)
	}
}

// TestBuildFailsWithoutAudience проверяет, что приложение не собирается из
// конфига с resource_server=true и пустым audience.
func TestBuildFailsWithoutAudience(t *testing.T) {
	f := newFakeProvider(t)
	enableAll()

	cfg := `{"flecta":{
		"http":{"addr":"127.0.0.1:0"},
		"log":{"level":"error"},
		"auth":{"mode":"stateless","alg":"HS256","secret":"` + testSecret + `"},
		"oidc":{"issuer":"` + f.srv.URL + `","resource_server":true}
	}}`
	app := flecta.New(flecta.WithConfig(writeConfig(t, cfg)))
	if err := app.Build(context.Background()); !errors.Is(err, oidc.ErrAudienceRequired) {
		t.Fatalf("build without audience: %v", err)
	}
}

// ─── code flow ────────────────────────────────────────────────────────────

func TestCodeFlow(t *testing.T) {
	f := newFakeProvider(t)
	_, base := buildApp(t, loginConfig(f.srv.URL))

	client := noRedirectClient()

	// 1. login → redirect в провайдера
	resp, err := client.Get(base + "/auth/oidc/login")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("login status: %d", resp.StatusCode)
	}
	loc, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	state := loc.Query().Get("state")
	nonce := loc.Query().Get("nonce")
	if state == "" || nonce == "" {
		t.Fatalf("state/nonce missing: %s", loc)
	}
	if loc.Query().Get("code_challenge") == "" || loc.Query().Get("code_challenge_method") != "S256" {
		t.Fatalf("pkce missing: %s", loc)
	}
	cookies := resp.Cookies()
	if len(cookies) == 0 {
		t.Fatal("state cookie missing")
	}
	stateCookie := cookies[0]

	// 2. callback
	f.nonce = nonce
	cbURL := base + "/auth/oidc/callback?code=abc&state=" + url.QueryEscape(state)
	req, _ := http.NewRequest(http.MethodGet, cbURL, nil)
	req.AddCookie(stateCookie)
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("callback status: %d", resp.StatusCode)
	}
	var session *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == "sid" && c.Value != "" {
			session = c
		}
	}
	if session == nil {
		t.Fatalf("session cookie missing: %v", resp.Cookies())
	}

	// 3. me с сессией
	req, _ = http.NewRequest(http.MethodGet, base+"/auth/me", nil)
	req.AddCookie(session)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body := make([]byte, 0, 256)
	buf := make([]byte, 256)
	for {
		n, err := resp.Body.Read(buf)
		body = append(body, buf[:n]...)
		if err != nil {
			break
		}
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(body), "alice") {
		t.Fatalf("me: %d %s", resp.StatusCode, body)
	}

	// 4. logout
	req, _ = http.NewRequest(http.MethodGet, base+"/auth/oidc/logout", nil)
	req.AddCookie(session)
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()

	req, _ = http.NewRequest(http.MethodGet, base+"/auth/me", nil)
	req.AddCookie(session)
	resp, _ = http.DefaultClient.Do(req)
	_ = resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("after logout: %d", resp.StatusCode)
	}
}

func TestCallbackStateMismatch(t *testing.T) {
	f := newFakeProvider(t)
	_, base := buildApp(t, loginConfig(f.srv.URL))

	client := noRedirectClient()
	resp, err := client.Get(base + "/auth/oidc/login")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	cookies := resp.Cookies()
	if len(cookies) == 0 {
		t.Fatal("no state cookie")
	}

	req, _ := http.NewRequest(http.MethodGet, base+"/auth/oidc/callback?code=abc&state=wrong", nil)
	req.AddCookie(cookies[0])
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Fatalf("state mismatch: %d", resp.StatusCode)
	}
}

// ─── logout endpoints ─────────────────────────────────────────────────────

func putSession(t *testing.T, app *flecta.App, subject string) string {
	t.Helper()
	store, err := app.Container().Resolve[auth.Store]()
	if err != nil {
		t.Fatal(err)
	}
	sid, err := auth.NewSessionID()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Put(context.Background(), sid, &auth.Session{
		Subject: subject,
		Expires: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	return sid
}

func meStatus(base, sid string) int {
	req, _ := http.NewRequest(http.MethodGet, base+"/auth/me", nil)
	req.AddCookie(&http.Cookie{Name: "sid", Value: sid})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

func TestBackChannelLogout(t *testing.T) {
	f := newFakeProvider(t)
	app, base := buildApp(t, loginConfig(f.srv.URL))

	sid := putSession(t, app, "alice")
	if status := meStatus(base, sid); status != 200 {
		t.Fatalf("session must be valid: %d", status)
	}

	form := url.Values{"logout_token": {f.logoutToken(t, "alice")}}
	resp, err := http.PostForm(base+"/auth/oidc/backchannel-logout", form)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("backchannel status: %d", resp.StatusCode)
	}
	if status := meStatus(base, sid); status != 401 {
		t.Fatalf("session must be revoked: %d", status)
	}
}

func TestBackChannelRejectsBadToken(t *testing.T) {
	f := newFakeProvider(t)
	_, base := buildApp(t, loginConfig(f.srv.URL))

	resp, err := http.PostForm(base+"/auth/oidc/backchannel-logout", url.Values{"logout_token": {"garbage"}})
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Fatalf("bad token: %d", resp.StatusCode)
	}
}

func TestFrontChannelLogout(t *testing.T) {
	f := newFakeProvider(t)
	app, base := buildApp(t, loginConfig(f.srv.URL))

	sid := putSession(t, app, "alice")

	// O-04: front-channel принимает только POST. GET — 405, и сессия остаётся
	// живой: выход не должен срабатывать по ссылке/префетчу.
	req, _ := http.NewRequest(http.MethodGet, base+"/auth/oidc/frontchannel-logout", nil)
	req.AddCookie(&http.Cookie{Name: "sid", Value: sid})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("frontchannel GET: %d, want 405", resp.StatusCode)
	}
	if allow := resp.Header.Get("Allow"); !strings.Contains(allow, http.MethodPost) {
		t.Fatalf("frontchannel GET Allow: %q", allow)
	}
	if status := meStatus(base, sid); status != 200 {
		t.Fatalf("GET must not log out: %d", status)
	}

	req, _ = http.NewRequest(http.MethodPost, base+"/auth/oidc/frontchannel-logout", nil)
	req.AddCookie(&http.Cookie{Name: "sid", Value: sid})
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
		t.Fatalf("frontchannel: %d %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}

	if status := meStatus(base, sid); status != 401 {
		t.Fatalf("session must be revoked: %d", status)
	}
}

// TestLogoutEndpointsArePublic проверяет O-04: при fail-closed правиле
// /** → Authenticated провайдер не получает 401 на logout-эндпоинтах, а вход
// остаётся доступным.
func TestLogoutEndpointsArePublic(t *testing.T) {
	f := newFakeProvider(t)
	_, base := buildApp(t, loginConfig(f.srv.URL))

	// login доступен без сессии.
	resp, err := noRedirectClient().Get(base + "/auth/oidc/login")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("login without session: %d, want 302", resp.StatusCode)
	}

	// back-channel: подпись logout_token вместо сессии.
	if status := postLogoutToken(base, f.logoutToken(t, "alice")); status != http.StatusOK {
		t.Fatalf("backchannel without session: %d, want 200", status)
	}

	// front-channel GET без сессии — 405, а не 401 от правила /**.
	req, _ := http.NewRequest(http.MethodGet, base+"/auth/oidc/frontchannel-logout", nil)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("frontchannel GET without session: %d, want 405", resp.StatusCode)
	}

	// front-channel POST без сессии — 200 (сессии нет, гасить нечего).
	req, _ = http.NewRequest(http.MethodPost, base+"/auth/oidc/frontchannel-logout", nil)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("frontchannel POST without session: %d, want 200", resp.StatusCode)
	}
}

// ─── O-05: iat/jti и replay logout_token ──────────────────────────────────

func (f *fakeProvider) logoutToken(t *testing.T, sub string) string {
	t.Helper()
	return f.logoutTokenClaims(t, f.logoutClaims(sub))
}

// logoutClaims — валидные claims logout_token.
func (f *fakeProvider) logoutClaims(sub string) map[string]any {
	return map[string]any{
		"iss": f.srv.URL,
		"aud": f.clientID,
		"sub": sub,
		"iat": time.Now().Unix(),
		"exp": time.Now().Add(2 * time.Minute).Unix(),
		"jti": "logout-token-1",
		"events": map[string]any{
			"http://schemas.openid.net/event/backchannel-logout": map[string]any{},
		},
	}
}

// logoutTokenClaims подписывает произвольные claims logout_token.
func (f *fakeProvider) logoutTokenClaims(t *testing.T, claims map[string]any) string {
	t.Helper()
	return f.sign(t, claims)
}

func postLogoutToken(base, token string) int {
	resp, err := http.PostForm(base+"/auth/oidc/backchannel-logout", url.Values{"logout_token": {token}})
	if err != nil {
		return 0
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

func TestLogoutTokenRequiresIAT(t *testing.T) {
	f := newFakeProvider(t)
	_, base := buildApp(t, loginConfig(f.srv.URL))

	missing := f.logoutClaims("alice")
	delete(missing, "iat")
	if status := postLogoutToken(base, f.logoutTokenClaims(t, missing)); status != http.StatusBadRequest {
		t.Fatalf("logout token without iat: %d, want 400", status)
	}

	future := f.logoutClaims("alice")
	future["iat"] = time.Now().Add(time.Hour).Unix()
	if status := postLogoutToken(base, f.logoutTokenClaims(t, future)); status != http.StatusBadRequest {
		t.Fatalf("logout token with future iat: %d, want 400", status)
	}
}

func TestLogoutTokenRequiresJTI(t *testing.T) {
	f := newFakeProvider(t)
	_, base := buildApp(t, loginConfig(f.srv.URL))

	missing := f.logoutClaims("alice")
	delete(missing, "jti")
	if status := postLogoutToken(base, f.logoutTokenClaims(t, missing)); status != http.StatusBadRequest {
		t.Fatalf("logout token without jti: %d, want 400", status)
	}

	empty := f.logoutClaims("alice")
	empty["jti"] = ""
	if status := postLogoutToken(base, f.logoutTokenClaims(t, empty)); status != http.StatusBadRequest {
		t.Fatalf("logout token with empty jti: %d, want 400", status)
	}
}

func TestLogoutTokenReplayRejected(t *testing.T) {
	f := newFakeProvider(t)
	_, base := buildApp(t, loginConfig(f.srv.URL))

	token := f.logoutToken(t, "alice")
	if status := postLogoutToken(base, token); status != http.StatusOK {
		t.Fatalf("first logout token: %d, want 200", status)
	}
	// Тот же токен повторно — replay-кэш (10 минут) не пускает.
	if status := postLogoutToken(base, token); status != http.StatusBadRequest {
		t.Fatalf("replayed logout token: %d, want 400", status)
	}

	// Тот же subject, новый jti — новый logout принимается.
	fresh := f.logoutClaims("alice")
	fresh["jti"] = "logout-token-2"
	if status := postLogoutToken(base, f.logoutTokenClaims(t, fresh)); status != http.StatusOK {
		t.Fatalf("fresh logout token: %d, want 200", status)
	}
}

// ─── O-06: серверный state ────────────────────────────────────────────────

func findCookie(cookies []*http.Cookie, name string) *http.Cookie {
	for _, c := range cookies {
		if c.Name == name {
			return c
		}
	}
	return nil
}

// loginStart выполняет GET login и возвращает state, nonce и state-cookie.
func loginStart(t *testing.T, base string) (state, nonce string, cookie *http.Cookie) {
	t.Helper()
	resp, err := noRedirectClient().Get(base + "/auth/oidc/login")
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("login status: %d", resp.StatusCode)
	}
	loc, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		t.Fatalf("login location: %v", err)
	}
	state = loc.Query().Get("state")
	nonce = loc.Query().Get("nonce")
	cookie = findCookie(resp.Cookies(), "flecta_oidc_state")
	if state == "" || nonce == "" || cookie == nil {
		t.Fatalf("login response: state=%q nonce=%q cookie=%v", state, nonce, cookie)
	}
	return state, nonce, cookie
}

func TestStateCookieCarriesOnlyID(t *testing.T) {
	f := newFakeProvider(t)
	_, base := buildApp(t, loginConfig(f.srv.URL))

	state, _, cookie := loginStart(t, base)
	if cookie.Value != state {
		t.Fatalf("cookie value %q != state id %q", cookie.Value, state)
	}
	raw, err := base64.RawURLEncoding.DecodeString(cookie.Value)
	if err != nil {
		t.Fatalf("state id is not base64url: %v", err)
	}
	if len(raw) != 32 {
		t.Fatalf("state id length: %d, want 32 random bytes", len(raw))
	}
	// Cookie не должна нести nonce/verifier: это серверная запись.
	var payload map[string]any
	if err := jsonv2.Unmarshal(raw, &payload); err == nil {
		t.Fatalf("state cookie contains a payload: %v", payload)
	}
}

func TestCallbackStateIsOneTime(t *testing.T) {
	f := newFakeProvider(t)
	_, base := buildApp(t, loginConfig(f.srv.URL))

	state, nonce, cookie := loginStart(t, base)
	f.nonce = nonce

	req, _ := http.NewRequest(http.MethodGet, base+"/auth/oidc/callback?code=abc&state="+url.QueryEscape(state), nil)
	req.AddCookie(cookie)
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("callback: %d, want 302", resp.StatusCode)
	}
	if ck := findCookie(resp.Cookies(), "flecta_oidc_state"); ck == nil || ck.Value != "" || ck.MaxAge >= 0 {
		t.Fatalf("state cookie must be cleared: %+v", ck)
	}

	// Тот же state/cookie-ид повторно: серверная запись уже удалена.
	req, _ = http.NewRequest(http.MethodGet, base+"/auth/oidc/callback?code=abc&state="+url.QueryEscape(state), nil)
	req.AddCookie(cookie)
	resp, err = noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("replayed state: %d, want 400", resp.StatusCode)
	}
}

func TestCallbackConsumesStateEvenOnCodeError(t *testing.T) {
	f := newFakeProvider(t)
	_, base := buildApp(t, loginConfig(f.srv.URL))

	state, _, cookie := loginStart(t, base)

	// code отсутствует: запись state всё равно удаляется (Take до обмена).
	req, _ := http.NewRequest(http.MethodGet, base+"/auth/oidc/callback?state="+url.QueryEscape(state), nil)
	req.AddCookie(cookie)
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("missing code: %d, want 400", resp.StatusCode)
	}

	req, _ = http.NewRequest(http.MethodGet, base+"/auth/oidc/callback?code=abc&state="+url.QueryEscape(state), nil)
	req.AddCookie(cookie)
	resp, err = noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("state after failed callback: %d, want 400", resp.StatusCode)
	}
}

func TestCallbackClearsStateCookieOnError(t *testing.T) {
	f := newFakeProvider(t)
	_, base := buildApp(t, loginConfig(f.srv.URL))

	_, _, cookie := loginStart(t, base)

	req, _ := http.NewRequest(http.MethodGet, base+"/auth/oidc/callback?code=abc&state=wrong", nil)
	req.AddCookie(cookie)
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("state mismatch: %d, want 400", resp.StatusCode)
	}
	if ck := findCookie(resp.Cookies(), "flecta_oidc_state"); ck == nil || ck.Value != "" || ck.MaxAge >= 0 {
		t.Fatalf("state cookie must be cleared on error: %+v", ck)
	}
}

func TestCallbackRejectsUnknownState(t *testing.T) {
	f := newFakeProvider(t)
	_, base := buildApp(t, loginConfig(f.srv.URL))

	id := base64.RawURLEncoding.EncodeToString([]byte(strings.Repeat("k", 32)))
	req, _ := http.NewRequest(http.MethodGet, base+"/auth/oidc/callback?code=abc&state="+url.QueryEscape(id), nil)
	req.AddCookie(&http.Cookie{Name: "flecta_oidc_state", Value: id})
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("unknown state id: %d, want 400", resp.StatusCode)
	}
}

// ─── O-03: таймаут обмена code → token ────────────────────────────────────

func TestCodeExchangeUsesProviderHTTPClient(t *testing.T) {
	f := newFakeProvider(t)
	f.setTokenDelay(500 * time.Millisecond)
	_, base := buildApp(t, loginConfigExtra(f.srv.URL, `,"http_timeout":"100ms"`))

	state, _, cookie := loginStart(t, base)

	started := time.Now()
	req, _ := http.NewRequest(http.MethodGet, base+"/auth/oidc/callback?code=abc&state="+url.QueryEscape(state), nil)
	req.AddCookie(cookie)
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	elapsed := time.Since(started)

	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("slow token endpoint: %d, want 401", resp.StatusCode)
	}
	// Без клиента с таймаутом обмен ждал бы все 500 мс.
	if elapsed > 400*time.Millisecond {
		t.Fatalf("code exchange was not bounded by http_timeout: %v", elapsed)
	}
}

// ─── O-07: небезопасная конфигурация ──────────────────────────────────────

func TestRedirectURLMustBeHTTPS(t *testing.T) {
	f := newFakeProvider(t)
	ctx := context.Background()
	base := oidc.Section{Issuer: f.srv.URL, ResourceServer: true, Audience: "api"}

	for _, tc := range []struct {
		name     string
		redirect string
		wantErr  bool
	}{
		{"relative", "/auth/oidc/callback", false},
		{"https", "https://app.example.com/callback", false},
		{"localhost http", "http://localhost:8080/callback", false},
		{"loopback http", "http://127.0.0.1:3000/callback", false},
		{"plain http", "http://app.example.com/callback", true},
		{"protocol relative", "//app.example.com/callback", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := base
			cfg.RedirectURL = tc.redirect
			_, err := oidc.NewProvider(ctx, &cfg)
			if tc.wantErr && err == nil {
				t.Fatalf("redirect_url %q: expected error", tc.redirect)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("redirect_url %q: %v", tc.redirect, err)
			}
		})
	}
}

func TestPublicURLRequiredForDPoP(t *testing.T) {
	f := newFakeProvider(t)
	ctx := context.Background()

	_, err := oidc.NewProvider(ctx, &oidc.Section{
		Issuer:         f.srv.URL,
		Audience:       "api",
		ResourceServer: true,
		DPoP:           true,
	})
	if !errors.Is(err, oidc.ErrPublicURLRequired) {
		t.Fatalf("dpop without public_url: %v", err)
	}

	for _, tc := range []struct {
		name    string
		url     string
		wantErr bool
	}{
		{"https", "https://api.example.com", false},
		{"localhost http", "http://localhost:8080", false},
		{"plain http", "http://api.example.com", true},
		{"with path", "https://api.example.com/api", true},
		{"with query", "https://api.example.com?x=1", true},
		{"relative", "/api", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := oidc.NewProvider(ctx, &oidc.Section{
				Issuer:         f.srv.URL,
				Audience:       "api",
				ResourceServer: true,
				DPoP:           true,
				PublicURL:      tc.url,
			})
			if tc.wantErr && err == nil {
				t.Fatalf("public_url %q: expected error", tc.url)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("public_url %q: %v", tc.url, err)
			}
		})
	}
}

func TestInsecureCookieWarning(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	f := newFakeProvider(t)
	_, err := oidc.NewProvider(context.Background(), &oidc.Section{
		Issuer:         f.srv.URL,
		Audience:       "api",
		ResourceServer: true,
		CookieSecure:   false,
	})
	if err != nil {
		t.Fatalf("NewProvider: %v", err)
	}
	if !strings.Contains(buf.String(), "cookie_secure=false") {
		t.Fatalf("no warning about cookie_secure=false: %q", buf.String())
	}

	// С cookie_secure=true предупреждения нет.
	buf.Reset()
	if _, err := oidc.NewProvider(context.Background(), &oidc.Section{
		Issuer:         f.srv.URL,
		Audience:       "api",
		ResourceServer: true,
		CookieSecure:   true,
	}); err != nil {
		t.Fatalf("NewProvider: %v", err)
	}
	if strings.Contains(buf.String(), "cookie_secure=false") {
		t.Fatalf("unexpected warning: %q", buf.String())
	}
}

// ─── O-08: кэш introspection ──────────────────────────────────────────────

func introspectionConfig(issuer string) string {
	return rsConfig(issuer, `,"introspection":true,"client_id":"client","client_secret":"secret"`)
}

func TestIntrospectionIsCached(t *testing.T) {
	f := newFakeProvider(t)
	_, base := buildApp(t, introspectionConfig(f.srv.URL))

	for i := 0; i < 3; i++ {
		req, _ := http.NewRequest(http.MethodGet, base+"/whoami", nil)
		req.Header.Set("Authorization", "Bearer opaque-token")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("request %d: %d", i, resp.StatusCode)
		}
	}
	if hits := f.introspectionHits(); hits != 1 {
		t.Fatalf("introspection hits: %d, want 1 (positive cache)", hits)
	}
}

func TestIntrospectionNegativeCache(t *testing.T) {
	f := newFakeProvider(t)
	f.setInactiveToken("inactive-token")
	_, base := buildApp(t, introspectionConfig(f.srv.URL))

	for i := 0; i < 3; i++ {
		req, _ := http.NewRequest(http.MethodGet, base+"/whoami", nil)
		req.Header.Set("Authorization", "Bearer inactive-token")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != 401 {
			t.Fatalf("inactive token %d: %d, want 401", i, resp.StatusCode)
		}
	}
	if hits := f.introspectionHits(); hits != 1 {
		t.Fatalf("introspection hits: %d, want 1 (negative cache)", hits)
	}
}

// ─── O-02: тип токена ─────────────────────────────────────────────────────

func TestTokenTypeConfusionRejected(t *testing.T) {
	f := newFakeProvider(t)
	_, base := buildApp(t, rsConfig(f.srv.URL, ""))

	for _, tc := range []struct {
		name   string
		claims map[string]any
		want   int
	}{
		{"keycloak id token", map[string]any{"typ": "ID"}, http.StatusUnauthorized},
		{"cognito id token", map[string]any{"token_use": "id"}, http.StatusUnauthorized},
		{"refresh token", map[string]any{"typ": "Refresh"}, http.StatusUnauthorized},
		{"unknown typ", map[string]any{"typ": "JWT"}, http.StatusUnauthorized},
		{"non-string typ", map[string]any{"typ": 42}, http.StatusUnauthorized},
		{"keycloak bearer", map[string]any{"typ": "Bearer"}, http.StatusOK},
		{"rfc9068", map[string]any{"typ": "at+jwt"}, http.StatusOK},
		{"cognito access", map[string]any{"token_use": "access"}, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			token := f.typedToken(t, tc.claims)
			req, _ := http.NewRequest(http.MethodGet, base+"/admin", nil)
			req.Header.Set("Authorization", "Bearer "+token)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != tc.want {
				t.Fatalf("status: %d, want %d", resp.StatusCode, tc.want)
			}
		})
	}
}

func TestAccessTokenTypesConfigurable(t *testing.T) {
	f := newFakeProvider(t)
	// IdP, помечающий access-токены typ=JWT: список расширяется конфигом.
	_, base := buildApp(t, rsConfig(f.srv.URL, `,"access_token_types":["bearer","jwt"]`))

	token := f.typedToken(t, map[string]any{"typ": "JWT"})
	req, _ := http.NewRequest(http.MethodGet, base+"/admin", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("typ=JWT with access_token_types: %d, want 200", resp.StatusCode)
	}
}

func TestAZPMustMatchClientID(t *testing.T) {
	f := newFakeProvider(t)
	_, base := buildApp(t, rsConfig(f.srv.URL, `,"client_id":"client"`))

	foreign := f.typedToken(t, map[string]any{"typ": "Bearer", "azp": "another-client"})
	req, _ := http.NewRequest(http.MethodGet, base+"/admin", nil)
	req.Header.Set("Authorization", "Bearer "+foreign)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("foreign azp: %d, want 401", resp.StatusCode)
	}

	own := f.typedToken(t, map[string]any{"typ": "Bearer", "azp": "client"})
	req, _ = http.NewRequest(http.MethodGet, base+"/admin", nil)
	req.Header.Set("Authorization", "Bearer "+own)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("own azp: %d, want 200", resp.StatusCode)
	}
}

// ─── DPoP ─────────────────────────────────────────────────────────────────

// dpopPublicURL — внешний origin из flecta.oidc.public_url: htu строится
// только из него (D-02).
const dpopPublicURL = "https://api.example.test"

func (f *fakeProvider) dpopToken(t *testing.T, audience, jkt string) string {
	t.Helper()
	return f.sign(t, map[string]any{
		"iss":          f.srv.URL,
		"aud":          audience,
		"sub":          "alice",
		"exp":          time.Now().Add(time.Hour).Unix(),
		"iat":          time.Now().Unix(),
		"scope":        "read write",
		"realm_access": map[string]any{"roles": []string{"admin"}},
		"cnf":          map[string]any{"jkt": jkt},
	})
}

// dpopProof выпускает proof с htu из rawURL.
func dpopProof(t *testing.T, key *dpop.Key, method, rawURL, token string) string {
	t.Helper()
	proof, err := key.Proof(context.Background(), method, rawURL, token)
	if err != nil {
		t.Fatal(err)
	}
	return proof
}

func dpopRequestFor(t *testing.T, key *dpop.Key, base, htu, token string) *http.Request {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, base+"/admin", nil)
	req.Header.Set("Authorization", "DPoP "+token)
	req.Header.Set("DPoP", dpopProof(t, key, http.MethodGet, htu+"/admin", token))
	return req
}

func TestResourceServerDPoP(t *testing.T) {
	f := newFakeProvider(t)
	_, base := buildApp(t, rsConfig(f.srv.URL, `,"dpop":true`))

	key, err := dpop.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	token := f.dpopToken(t, "api", key.Thumbprint())

	resp, err := http.DefaultClient.Do(dpopRequestFor(t, key, base, dpopPublicURL, token))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("dpop request: %d %s", resp.StatusCode, body)
	}

	// без proof
	req, _ := http.NewRequest(http.MethodGet, base+"/admin", nil)
	req.Header.Set("Authorization", "DPoP "+token)
	resp, _ = http.DefaultClient.Do(req)
	_ = resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("missing proof: %d", resp.StatusCode)
	}

	// токен привязан к другому ключу
	other, err := dpop.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	foreign := f.dpopToken(t, "api", other.Thumbprint())
	resp, err = http.DefaultClient.Do(dpopRequestFor(t, key, base, dpopPublicURL, foreign))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("foreign key: %d", resp.StatusCode)
	}
}

// TestDPoPHTUFromPublicURL проверяет D-02: htu берётся из public_url, а не из
// Host/X-Forwarded-Proto, которые контролирует клиент.
func TestDPoPHTUFromPublicURL(t *testing.T) {
	f := newFakeProvider(t)
	_, base := buildApp(t, rsConfig(f.srv.URL, `,"dpop":true`))

	key, err := dpop.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	token := f.dpopToken(t, "api", key.Thumbprint())

	// Proof с htu из public_url проходит, хотя Host и XFP подделаны.
	req := dpopRequestFor(t, key, base, dpopPublicURL, token)
	req.Host = "evil.example"
	req.Header.Set("X-Forwarded-Proto", "https")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("proof for public_url: %d, want 200", resp.StatusCode)
	}

	// Proof, собранный из Host/XFP, отклоняется: эти значения не участвуют в
	// проверке htu.
	tampered := dpopRequestFor(t, key, base, "https://evil.example", token)
	tampered.Host = "evil.example"
	tampered.Header.Set("X-Forwarded-Proto", "https")
	resp, err = http.DefaultClient.Do(tampered)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("proof for Host header: %d, want 401", resp.StatusCode)
	}
}

type allowReplay struct{}

func (allowReplay) Seen(context.Context, string, time.Duration) (bool, error) { return false, nil }

// TestDPoPReplayStoreRequiredWithRedis: при Redis-store DPoP требует общий
// ReplayStore либо явный allow_in_memory_replay (WP2).
func TestDPoPReplayStoreRequiredWithRedis(t *testing.T) {
	f := newFakeProvider(t)
	sec := &oidc.Section{
		Issuer: f.srv.URL, Audience: "api", ResourceServer: true,
		DPoP: true, PublicURL: "https://api.example.test",
	}
	p, err := oidc.NewProvider(context.Background(), sec)
	if err != nil {
		t.Fatalf("NewProvider: %v", err)
	}
	authCfg := &auth.Section{Store: &auth.StoreSection{Type: "redis", Redis: &auth.RedisSection{Addr: "127.0.0.1:6379"}}}

	dpop.UseReplayStore(nil)
	t.Cleanup(func() { dpop.UseReplayStore(nil) })

	if _, err := oidc.NewService(p, sec, authCfg, nil); !errors.Is(err, oidc.ErrReplayStoreRequired) {
		t.Fatalf("without replay store: %v, want ErrReplayStoreRequired", err)
	}

	sec.AllowInMemoryReplay = true
	if _, err := oidc.NewService(p, sec, authCfg, nil); err != nil {
		t.Fatalf("explicit allow_in_memory_replay: %v", err)
	}
	sec.AllowInMemoryReplay = false

	dpop.UseReplayStore(allowReplay{})
	if _, err := oidc.NewService(p, sec, authCfg, nil); err != nil {
		t.Fatalf("configured replay store: %v", err)
	}
}
