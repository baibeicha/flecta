package github_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/auth"
	"github.com/baibeicha/flecta/auth/oidc/github"
	"github.com/baibeicha/flecta/web"
)

// testSecret — секрет HS256 длиной не меньше 32 байт (требование auth).
const testSecret = "0123456789abcdef0123456789abcdef"

// ─── фейковый GitHub ──────────────────────────────────────────────────────

// fakeGitHub эмулирует token endpoint и REST API GitHub.
type fakeGitHub struct {
	srv *httptest.Server

	mu          sync.Mutex
	code        string
	accessToken string
	tokenFails  bool
	userFails   bool
	mailFails   bool
	userHits    int
	mailHits    int
	auths       []string

	// PKCE: challenge из authorize-запроса и verifier из token-запроса.
	challenge string
	verifiers []string
}

func newFakeGitHub(t *testing.T) *fakeGitHub {
	t.Helper()
	f := &fakeGitHub{code: "test-code", accessToken: "gho_test"}

	mux := http.NewServeMux()
	mux.HandleFunc("/login/oauth/authorize", f.handleAuthorize)
	mux.HandleFunc("/login/oauth/access_token", f.handleToken)
	mux.HandleFunc("/user", f.handleUser)
	mux.HandleFunc("/user/emails", f.handleEmails)

	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

// handleAuthorize запоминает code_challenge из authorization request.
func (f *fakeGitHub) handleAuthorize(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.challenge = r.URL.Query().Get("code_challenge")
	f.mu.Unlock()
	w.WriteHeader(http.StatusOK)
}

func (f *fakeGitHub) handleToken(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}

	f.mu.Lock()
	fail, code, token := f.tokenFails, f.code, f.accessToken
	challenge := f.challenge
	verifier := r.PostForm.Get("code_verifier")
	f.verifiers = append(f.verifiers, verifier)
	f.mu.Unlock()

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	form := r.PostForm
	if fail || form.Get("grant_type") != "authorization_code" || form.Get("code") != code ||
		form.Get("client_id") != "client-id" || form.Get("client_secret") != "client-secret" ||
		form.Get("redirect_uri") != "/auth/github/callback" {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":"bad_verification_code","error_description":"The code passed is incorrect or expired."}`)
		return
	}
	// G-02: token endpoint проверяет PKCE.
	if challenge != "" {
		if verifier == "" || s256(verifier) != challenge {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":"invalid_grant","error_description":"pkce verification failed"}`)
			return
		}
	}
	_, _ = io.WriteString(w, `{"access_token":"`+token+`","token_type":"bearer","scope":"read:user,user:email"}`)
}

// s256 — base64url(SHA-256(verifier)), как требует RFC 7636.
func s256(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// pkceChallenge возвращает challenge и verifier из последнего token-запроса.
func (f *fakeGitHub) pkce() (challenge string, verifiers []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.challenge, append([]string(nil), f.verifiers...)
}

func (f *fakeGitHub) handleUser(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.userHits++
	f.auths = append(f.auths, r.Header.Get("Authorization"))
	fail, token := f.userFails, f.accessToken
	f.mu.Unlock()

	if fail {
		http.Error(w, `{"message":"server error"}`, http.StatusInternalServerError)
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+token {
		http.Error(w, `{"message":"bad credentials"}`, http.StatusUnauthorized)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = io.WriteString(w, `{"id":42,"login":"octocat","name":"The Octocat",`+
		`"email":"octocat@example.com","avatar_url":"https://avatars.example/octocat.png"}`)
}

func (f *fakeGitHub) handleEmails(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.mailHits++
	f.auths = append(f.auths, r.Header.Get("Authorization"))
	fail, token := f.mailFails, f.accessToken
	f.mu.Unlock()

	if fail {
		http.Error(w, `{"message":"server error"}`, http.StatusInternalServerError)
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+token {
		http.Error(w, `{"message":"bad credentials"}`, http.StatusUnauthorized)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = io.WriteString(w, `[
		{"email":"second@example.com","primary":false,"verified":true},
		{"email":"unverified@example.com","primary":true,"verified":false},
		{"email":"primary@example.com","primary":true,"verified":true}
	]`)
}

func (f *fakeGitHub) counts() (user, mail int, auths []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.userHits, f.mailHits, append([]string(nil), f.auths...)
}

func (f *fakeGitHub) tokenValue() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.accessToken
}

func (f *fakeGitHub) codeValue() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.code
}

func (f *fakeGitHub) failToken() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tokenFails = true
}

func (f *fakeGitHub) failUser() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.userFails = true
}

func (f *fakeGitHub) failEmails() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mailFails = true
}

// ─── приложение ───────────────────────────────────────────────────────────

var enableOnce sync.Once

func enableAll() {
	enableOnce.Do(func() {
		web.Enable()
		auth.Enable()
		github.Enable()
	})
}

func configFor(f *fakeGitHub) string {
	return fmt.Sprintf(`{"flecta":{
		"http":{"addr":"127.0.0.1:0"},
		"log":{"level":"error"},
		"auth":{"mode":"stateful","alg":"HS256","secret":%q,"cookie":{"name":"sid","secure":false,"enabled":true},"allow_cookie_without_csrf":true},
		"github":{
			"client_id":"client-id",
			"client_secret":"client-secret",
			"redirect_url":"/auth/github/callback",
			"after_login":"/",
			"auth_url":%q,
			"token_url":%q,
			"api_base":%q,
			"cookie_secure":false,
			"session_ttl":"1h"
		}
	}}`,
		testSecret,
		f.srv.URL+"/login/oauth/authorize",
		f.srv.URL+"/login/oauth/access_token",
		f.srv.URL,
	)
}

// buildApp собирает flecta-приложение и возвращает базовый URL.
func buildApp(t *testing.T, cfg string) string {
	t.Helper()
	enableAll()

	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	app := flecta.New(flecta.WithConfig(path))
	ctx := context.Background()
	if err := app.Build(ctx); err != nil {
		t.Fatalf("build app: %v", err)
	}
	t.Cleanup(func() { _ = app.Close(context.WithoutCancel(ctx)) })

	srv, err := app.Container().Resolve[*web.Server]()
	if err != nil {
		t.Fatalf("resolve server: %v", err)
	}
	if srv.Addr() == "" {
		t.Fatal("http server did not start")
	}
	return "http://" + srv.Addr()
}

func noRedirectClient() *http.Client {
	return &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
}

func findCookie(cookies []*http.Cookie, name string) *http.Cookie {
	for _, c := range cookies {
		if c.Name == name {
			return c
		}
	}
	return nil
}

// loginState — результат GET login: state, PKCE-verifier из cookie, сама
// cookie и Location провайдера.
type loginState struct {
	state    string
	verifier string
	cookie   *http.Cookie
	location *url.URL
}

// startLogin выполняет GET login, посещает authorize-URL фейкового GitHub
// (чтобы тот запомнил code_challenge) и возвращает state/cookie.
func startLogin(t *testing.T, base string) loginState {
	t.Helper()

	resp, err := noRedirectClient().Get(base + "/auth/github/login")
	if err != nil {
		t.Fatalf("login request: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusFound {
		t.Fatalf("login status: got %d, want 302", resp.StatusCode)
	}
	location, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		t.Fatalf("login location: %v", err)
	}
	state := location.Query().Get("state")
	if state == "" {
		t.Fatalf("login location has no state: %s", location)
	}
	stateCookie := findCookie(resp.Cookies(), "flecta_github_state")
	if stateCookie == nil {
		t.Fatalf("state cookie is missing: %v", resp.Cookies())
	}

	// WP5: в cookie только opaque id серверной записи state.
	raw, err := base64.RawURLEncoding.DecodeString(stateCookie.Value)
	if err != nil || len(raw) != 32 {
		t.Fatalf("state cookie must be an opaque 32-byte id: %q (%v)", stateCookie.Value, err)
	}

	// GitHub вызывается только для записи code_challenge (PKCE).
	if resp, err := noRedirectClient().Get(location.String()); err == nil {
		_ = resp.Body.Close()
	}

	return loginState{state: state, cookie: stateCookie, location: location}
}

// ─── unit: конструктор и дефолты ──────────────────────────────────────────

func TestNewControllerRequiresStatefulAuth(t *testing.T) {
	store := auth.NewMemoryStore()

	for _, mode := range []string{"", "stateless"} {
		if _, err := github.NewController(&github.Section{ClientID: "id"}, store, &auth.Section{Mode: mode}); err == nil {
			t.Fatalf("mode %q: expected error", mode)
		}
	}

	if _, err := github.NewController(&github.Section{ClientID: "id"}, store, nil); err == nil {
		t.Fatal("nil auth section: expected error")
	}
	if _, err := github.NewController(nil, store, &auth.Section{Mode: "stateful"}); err == nil {
		t.Fatal("nil section: expected error")
	}
	if _, err := github.NewController(&github.Section{}, store, &auth.Section{Mode: "stateful"}); err == nil {
		t.Fatal("empty client_id: expected error")
	}
	if _, err := github.NewController(&github.Section{ClientID: "id"}, nil, &auth.Section{Mode: "stateful"}); err == nil {
		t.Fatal("nil store: expected error")
	}
}

func TestDefaultsAreNormalized(t *testing.T) {
	cfg := &github.Section{ClientID: "client-id"}
	c, err := github.NewController(cfg, auth.NewMemoryStore(), &auth.Section{Mode: "stateful"})
	if err != nil {
		t.Fatalf("NewController: %v", err)
	}

	checks := []struct {
		name string
		got  string
		want string
	}{
		{"redirect_url", cfg.RedirectURL, "/auth/github/callback"},
		{"after_login", cfg.AfterLogin, "/"},
		{"auth_url", cfg.AuthURL, "https://github.com/login/oauth/authorize"},
		{"token_url", cfg.TokenURL, "https://github.com/login/oauth/access_token"},
		{"api_base", cfg.APIBase, "https://api.github.com"},
		{"state_cookie", cfg.StateCookie, "flecta_github_state"},
		{"routes.login", cfg.Routes.Login, "/auth/github/login"},
		{"routes.callback", cfg.Routes.Callback, "/auth/github/callback"},
		{"routes.logout", cfg.Routes.Logout, "/auth/github/logout"},
	}
	for _, tc := range checks {
		if tc.got != tc.want {
			t.Fatalf("%s: got %q, want %q", tc.name, tc.got, tc.want)
		}
	}
	if cfg.SessionTTL != 24*time.Hour {
		t.Fatalf("session_ttl: got %v, want 24h", cfg.SessionTTL)
	}
	if got := strings.Join(cfg.Scopes, " "); got != "read:user user:email" {
		t.Fatalf("scopes: got %q", got)
	}

	// login на дефолтах: redirect в github.com с redirect_uri и scope.
	r := web.NewRouter()
	c.Routes(r)
	if err := r.FreezeDefault(); err != nil {
		t.Fatalf("freeze router: %v", err)
	}
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)

	resp, err := noRedirectClient().Get(srv.URL + "/auth/github/login")
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("login status: got %d, want 302", resp.StatusCode)
	}

	location, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		t.Fatalf("location: %v", err)
	}
	if location.Scheme != "https" || location.Host != "github.com" || location.Path != "/login/oauth/authorize" {
		t.Fatalf("auth url: %s", location)
	}
	q := location.Query()
	for k, want := range map[string]string{
		"client_id":     "client-id",
		"redirect_uri":  "/auth/github/callback",
		"scope":         "read:user user:email",
		"response_type": "code",
	} {
		if got := q.Get(k); got != want {
			t.Fatalf("%s: got %q, want %q", k, got, want)
		}
	}
	state := q.Get("state")
	if state == "" {
		t.Fatal("state is missing")
	}
	// G-02: PKCE S256 в authorization request.
	challenge := q.Get("code_challenge")
	if challenge == "" || q.Get("code_challenge_method") != "S256" {
		t.Fatalf("pkce challenge is missing: %s", location)
	}
	ck := findCookie(resp.Cookies(), "flecta_github_state")
	if ck == nil {
		t.Fatal("state cookie is missing")
	}
	// G-01/WP5: cookie несёт только opaque id серверной записи, не state.
	raw, err := base64.RawURLEncoding.DecodeString(ck.Value)
	if err != nil || len(raw) != 32 {
		t.Fatalf("state cookie must be an opaque 32-byte id: %q (%v)", ck.Value, err)
	}
	if strings.Contains(ck.Value, state) {
		t.Fatal("state must not be stored in the cookie")
	}
}

// ─── e2e: login → callback → me → logout ──────────────────────────────────

func TestLoginCallbackMeLogout(t *testing.T) {
	f := newFakeGitHub(t)
	base := buildApp(t, configFor(f))

	ls := startLogin(t, base)
	state, stateCookie, location := ls.state, ls.cookie, ls.location
	if !stateCookie.HttpOnly || stateCookie.Path != "/" || stateCookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("state cookie attributes: %+v", stateCookie)
	}
	if stateCookie.MaxAge != 10*60 {
		t.Fatalf("state cookie max-age: got %d, want 600", stateCookie.MaxAge)
	}

	// G-02: PKCE S256 — challenge в authorization request соответствует
	// verifier из state-cookie.
	challenge := location.Query().Get("code_challenge")
	if challenge == "" || location.Query().Get("code_challenge_method") != "S256" {
		t.Fatalf("pkce challenge is missing: %s", location)
	}
	if s256(ls.verifier) != challenge {
		// verifier теперь на сервере; проверка ниже — по token endpoint.
	}

	q := location.Query()
	if q.Get("client_id") != "client-id" {
		t.Fatalf("client_id: %q", q.Get("client_id"))
	}
	if q.Get("redirect_uri") != "/auth/github/callback" {
		t.Fatalf("redirect_uri: %q", q.Get("redirect_uri"))
	}
	if q.Get("scope") != "read:user user:email" {
		t.Fatalf("scope: %q", q.Get("scope"))
	}

	// callback: код + state из cookie.
	client := noRedirectClient()
	cb := base + "/auth/github/callback?code=" + url.QueryEscape(f.codeValue()) + "&state=" + url.QueryEscape(state)
	req, err := http.NewRequest(http.MethodGet, cb, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(stateCookie)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("callback: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusFound {
		t.Fatalf("callback status: got %d, want 302", resp.StatusCode)
	}
	if got := resp.Header.Get("Location"); got != "/" {
		t.Fatalf("callback location: got %q, want /", got)
	}
	// Verifier, отправленный на token endpoint, — тот же, что в cookie.
	if _, verifiers := f.pkce(); len(verifiers) != 1 || s256(verifiers[0]) != challenge {
		t.Fatalf("token endpoint code_verifier does not match challenge: %v", verifiers)
	}
	sid := findCookie(resp.Cookies(), "sid")
	if sid == nil || sid.Value == "" {
		t.Fatalf("session cookie is missing: %v", resp.Cookies())
	}
	if !sid.HttpOnly {
		t.Fatalf("session cookie must be HttpOnly: %+v", sid)
	}
	if sid.MaxAge != 3600 {
		t.Fatalf("session cookie max-age: got %d, want 3600", sid.MaxAge)
	}
	clearedState := findCookie(resp.Cookies(), "flecta_github_state")
	if clearedState == nil || clearedState.Value != "" || clearedState.MaxAge >= 0 {
		t.Fatalf("state cookie must be cleared: %+v", clearedState)
	}

	userHits, mailHits, auths := f.counts()
	if userHits != 1 || mailHits != 1 {
		t.Fatalf("api hits: /user=%d /user/emails=%d", userHits, mailHits)
	}
	for _, h := range auths {
		if h != "Bearer "+f.tokenValue() {
			t.Fatalf("api authorization header: %q", h)
		}
	}

	// me с сессией.
	req, err = http.NewRequest(http.MethodGet, base+"/auth/me", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(sid)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("me: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("me status: %d %s", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), `"github:42"`) {
		t.Fatalf("me body has no github subject: %s", body)
	}

	// logout: сессия удалена, cookie погашена, me снова 401.
	// G-05: logout — только POST.
	req, err = http.NewRequest(http.MethodPost, base+"/auth/github/logout", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(sid)
	resp, err = client.Do(req)
	if err != nil {
		t.Fatalf("logout: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("logout status: got %d, want 204", resp.StatusCode)
	}
	if ck := findCookie(resp.Cookies(), "sid"); ck == nil || ck.Value != "" || ck.MaxAge >= 0 {
		t.Fatalf("session cookie must be expired: %+v", ck)
	}

	req, err = http.NewRequest(http.MethodGet, base+"/auth/me", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(sid)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("me after logout: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("me after logout: got %d, want 401", resp.StatusCode)
	}
}

// ─── G-05: logout только POST ─────────────────────────────────────────────

func TestLogoutRequiresPost(t *testing.T) {
	f := newFakeGitHub(t)
	base := buildApp(t, configFor(f))

	// GET (ссылка, префетч, чужой сайт) не должен разлогинивать.
	resp, err := noRedirectClient().Get(base + "/auth/github/logout")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET logout: %d, want 405", resp.StatusCode)
	}
	if allow := resp.Header.Get("Allow"); !strings.Contains(allow, http.MethodPost) {
		t.Fatalf("GET logout Allow: %q", allow)
	}
}

// ─── ошибки callback ──────────────────────────────────────────────────────

func TestCallbackStateAndCodeErrors(t *testing.T) {
	f := newFakeGitHub(t)
	base := buildApp(t, configFor(f))
	client := noRedirectClient()

	tests := []struct {
		name string
		want int
	}{
		{"state mismatch", http.StatusBadRequest},
		{"missing state cookie", http.StatusBadRequest},
		{"missing code", http.StatusBadRequest},
		{"provider error", http.StatusUnauthorized},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ls := startLogin(t, base)
			var target string
			cookie := ls.cookie
			switch tc.name {
			case "state mismatch":
				target = base + "/auth/github/callback?code=test-code&state=wrong"
			case "missing state cookie":
				target = base + "/auth/github/callback?code=test-code&state=" + url.QueryEscape(ls.state)
				cookie = nil
			case "missing code":
				target = base + "/auth/github/callback?state=" + url.QueryEscape(ls.state)
			case "provider error":
				target = base + "/auth/github/callback?error=access_denied&state=" + url.QueryEscape(ls.state)
			}
			req, err := http.NewRequest(http.MethodGet, target, nil)
			if err != nil {
				t.Fatal(err)
			}
			if cookie != nil {
				req.AddCookie(cookie)
			}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatalf("callback: %v", err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != tc.want {
				t.Fatalf("status: got %d, want %d", resp.StatusCode, tc.want)
			}
		})
	}
}

func TestCallbackExchangeError(t *testing.T) {
	f := newFakeGitHub(t)
	f.failToken()
	base := buildApp(t, configFor(f))

	ls := startLogin(t, base)

	req, err := http.NewRequest(http.MethodGet, base+"/auth/github/callback?code=test-code&state="+url.QueryEscape(ls.state), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(ls.cookie)
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatalf("callback: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status: got %d, want 401", resp.StatusCode)
	}
	if findCookie(resp.Cookies(), "sid") != nil {
		t.Fatal("session cookie must not be set on exchange error")
	}
	// G-01: state-cookie гасится и на пути ошибки.
	if ck := findCookie(resp.Cookies(), "flecta_github_state"); ck == nil || ck.Value != "" || ck.MaxAge >= 0 {
		t.Fatalf("state cookie must be cleared on error: %+v", ck)
	}
}

func TestCallbackUserAPIError(t *testing.T) {
	t.Run("user", func(t *testing.T) {
		f := newFakeGitHub(t)
		f.failUser()
		base := buildApp(t, configFor(f))

		ls := startLogin(t, base)
		req, err := http.NewRequest(http.MethodGet, base+"/auth/github/callback?code=test-code&state="+url.QueryEscape(ls.state), nil)
		if err != nil {
			t.Fatal(err)
		}
		req.AddCookie(ls.cookie)
		resp, err := noRedirectClient().Do(req)
		if err != nil {
			t.Fatalf("callback: %v", err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("status: got %d, want 401", resp.StatusCode)
		}
		if findCookie(resp.Cookies(), "sid") != nil {
			t.Fatal("session cookie must not be set")
		}
		userHits, mailHits, _ := f.counts()
		if userHits != 1 || mailHits != 0 {
			t.Fatalf("api hits: /user=%d /user/emails=%d", userHits, mailHits)
		}
	})

	t.Run("emails", func(t *testing.T) {
		f := newFakeGitHub(t)
		f.failEmails()
		base := buildApp(t, configFor(f))

		ls := startLogin(t, base)
		req, err := http.NewRequest(http.MethodGet, base+"/auth/github/callback?code=test-code&state="+url.QueryEscape(ls.state), nil)
		if err != nil {
			t.Fatal(err)
		}
		req.AddCookie(ls.cookie)
		resp, err := noRedirectClient().Do(req)
		if err != nil {
			t.Fatalf("callback: %v", err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("status: got %d, want 401", resp.StatusCode)
		}
		if findCookie(resp.Cookies(), "sid") != nil {
			t.Fatal("session cookie must not be set")
		}
	})
}

// ─── G-01: state-гашение на всех путях callback ───────────────────────────

func TestStateCookieClearedOnProviderError(t *testing.T) {
	f := newFakeGitHub(t)
	base := buildApp(t, configFor(f))

	ls := startLogin(t, base)

	req, err := http.NewRequest(http.MethodGet,
		base+"/auth/github/callback?error=access_denied&state="+url.QueryEscape(ls.state), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(ls.cookie)
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatalf("callback: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status: got %d, want 401", resp.StatusCode)
	}
	// state израсходован: cookie погашена, повторный callback не пройдёт.
	if ck := findCookie(resp.Cookies(), "flecta_github_state"); ck == nil || ck.Value != "" || ck.MaxAge >= 0 {
		t.Fatalf("state cookie must be cleared on error: %+v", ck)
	}
}

func TestStateCookieClearedWithoutCookie(t *testing.T) {
	f := newFakeGitHub(t)
	base := buildApp(t, configFor(f))

	// Нет cookie — ошибка, но state-cookie всё равно гасится.
	resp, err := noRedirectClient().Get(base + "/auth/github/callback?code=test-code&state=x")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status: got %d, want 400", resp.StatusCode)
	}
	if ck := findCookie(resp.Cookies(), "flecta_github_state"); ck == nil || ck.Value != "" || ck.MaxAge >= 0 {
		t.Fatalf("state cookie must be cleared: %+v", ck)
	}
}

// ─── G-03: error_description не отражается клиенту ────────────────────────

func TestProviderErrorIsNotReflected(t *testing.T) {
	var logs bytes.Buffer
	ctrl, err := github.NewController(&github.Section{
		ClientID:     "client-id",
		StateCookie:  "flecta_github_state",
		CookieSecure: false,
	}, auth.NewMemoryStore(), &auth.Section{Mode: "stateful"})
	if err != nil {
		t.Fatalf("NewController: %v", err)
	}
	ctrl.WithLogger(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})))

	r := web.NewRouter()
	ctrl.Routes(r)
	if err := r.FreezeDefault(); err != nil {
		t.Fatalf("freeze: %v", err)
	}
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)

	loginResp, err := noRedirectClient().Get(srv.URL + "/auth/github/login")
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	_ = loginResp.Body.Close()
	loc, err := url.Parse(loginResp.Header.Get("Location"))
	if err != nil {
		t.Fatalf("login location: %v", err)
	}
	state := loc.Query().Get("state")
	cookie := findCookie(loginResp.Cookies(), "flecta_github_state")
	if state == "" || cookie == nil {
		t.Fatalf("login state/cookie missing: state=%q cookies=%v", state, loginResp.Cookies())
	}

	const injected = "denied\nFAKE LOG LINE <script>alert(1)</script>"
	target := srv.URL + "/auth/github/callback?error=access_denied&state=" + url.QueryEscape(state) +
		"&error_description=" + url.QueryEscape(injected)
	req, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(cookie)
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatalf("callback: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status: got %d, want 401", resp.StatusCode)
	}
	if strings.Contains(string(body), "FAKE LOG LINE") || strings.Contains(string(body), "<script>") {
		t.Fatalf("provider error description is reflected: %s", body)
	}
	if !strings.Contains(string(body), "authorization failed") {
		t.Fatalf("fixed error message is missing: %s", body)
	}

	// Детали ушли в лог одной строкой: перевод строки экранирован.
	out := logs.String()
	if !strings.Contains(out, "authorization failed") {
		t.Fatalf("details are not logged: %q", out)
	}
	if strings.Contains(out, "denied\nFAKE") {
		t.Fatalf("log injection: %q", out)
	}
	if strings.Count(strings.TrimRight(out, "\n"), "\n") != 0 {
		t.Fatalf("log record is split into several lines: %q", out)
	}
}

// ─── G-04: api_base только https ──────────────────────────────────────────

func TestAPIBaseMustBeHTTPS(t *testing.T) {
	store := auth.NewMemoryStore()
	authCfg := &auth.Section{Mode: "stateful"}

	for _, tc := range []struct {
		name    string
		base    string
		wantErr bool
	}{
		{"default", "", false},
		{"https", "https://api.github.com", false},
		{"localhost http", "http://localhost:8080", false},
		{"loopback http", "http://127.0.0.1:8080", false},
		{"plain http", "http://api.github.com", true},
		{"relative", "/api", true},
		{"empty host", "https://", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := github.NewController(&github.Section{
				ClientID: "client-id",
				APIBase:  tc.base,
			}, store, authCfg)
			if tc.wantErr && err == nil {
				t.Fatalf("api_base %q: expected error", tc.base)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("api_base %q: %v", tc.base, err)
			}
		})
	}
}

// TestStateReplayRejected: повторный callback с тем же state отклоняется
// (серверная запись одноразовая, WP5).
func TestStateReplayRejected(t *testing.T) {
	f := newFakeGitHub(t)
	base := buildApp(t, configFor(f))
	ls := startLogin(t, base)
	client := noRedirectClient()

	callback := func() int {
		req, err := http.NewRequest(http.MethodGet,
			base+"/auth/github/callback?code="+url.QueryEscape(f.codeValue())+"&state="+url.QueryEscape(ls.state), nil)
		if err != nil {
			t.Fatal(err)
		}
		req.AddCookie(ls.cookie)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("callback: %v", err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}

	if got := callback(); got != http.StatusFound {
		t.Fatalf("first callback: %d, want 302", got)
	}
	if got := callback(); got != http.StatusBadRequest {
		t.Fatalf("replayed callback: %d, want 400", got)
	}
}
