package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/baibeicha/flecta/config"
)

// tokenRequest — параметры, с которыми token endpoint был вызван.
type tokenRequest struct {
	user string
	pass string
	form url.Values
}

// oidcServer — тестовый issuer: discovery-документ и token endpoint.
type oidcServer struct {
	*httptest.Server

	clientID     string
	clientSecret string
	expiresIn    int
	tokenStatus  int // не 0 — token endpoint отвечает этой ошибкой

	discoveries atomic.Int64
	tokens      atomic.Int64

	mu       sync.Mutex
	requests []tokenRequest
}

// newOIDCServer поднимает issuer и закрывает его по завершении теста.
func newOIDCServer(t *testing.T) *oidcServer {
	t.Helper()

	s := &oidcServer{
		clientID:     "test-client",
		clientSecret: "test-secret",
		expiresIn:    3600,
	}

	mux := http.NewServeMux()
	mux.HandleFunc(wellKnownPath, func(w http.ResponseWriter, r *http.Request) {
		s.discoveries.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"issuer":         s.URL,
			"token_endpoint": s.URL + "/token",
		})
	})
	mux.HandleFunc("/token", s.serveToken)

	s.Server = httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s
}

// serveToken проверяет client_credentials-запрос и выдаёт токен.
func (s *oidcServer) serveToken(w http.ResponseWriter, r *http.Request) {
	n := s.tokens.Add(1)

	if err := r.ParseForm(); err != nil {
		http.Error(w, "parse form: "+err.Error(), http.StatusBadRequest)
		return
	}
	user, pass, _ := r.BasicAuth()
	s.mu.Lock()
	s.requests = append(s.requests, tokenRequest{user: user, pass: pass, form: r.PostForm})
	s.mu.Unlock()

	if s.tokenStatus != 0 {
		http.Error(w, "token endpoint failure", s.tokenStatus)
		return
	}
	if user != s.clientID || pass != s.clientSecret {
		http.Error(w, "invalid client", http.StatusUnauthorized)
		return
	}
	if got := r.PostForm.Get("grant_type"); got != "client_credentials" {
		http.Error(w, "unexpected grant_type "+got, http.StatusBadRequest)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token": fmt.Sprintf("token-%d", n),
		"token_type":   "Bearer",
		"expires_in":   s.expiresIn,
	})
}

// discoveryRequests — число обращений к discovery-документу.
func (s *oidcServer) discoveryRequests() int { return int(s.discoveries.Load()) }

// tokenRequests — число обращений к token endpoint.
func (s *oidcServer) tokenRequests() int { return int(s.tokens.Load()) }

// lastRequest отдаёт последний запрос к token endpoint.
func (s *oidcServer) lastRequest(t *testing.T) tokenRequest {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.requests) == 0 {
		t.Fatal("token endpoint was not called")
	}
	return s.requests[len(s.requests)-1]
}

// newTestClients создаёт клиентов с одним issuer тестового сервера.
func newTestClients(t *testing.T, srv *oidcServer, names ...string) *Clients {
	t.Helper()

	cfg := &Section{Clients: make(map[string]Config, len(names))}
	for _, name := range names {
		cfg.Clients[name] = Config{
			Issuer:       srv.URL,
			ClientID:     srv.clientID,
			ClientSecret: config.Secret(srv.clientSecret),
		}
	}

	clients, err := New(context.Background(), cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return clients
}

func TestNewNilSection(t *testing.T) {
	if _, err := New(context.Background(), nil); !errors.Is(err, ErrNilSection) {
		t.Fatalf("New(nil) = %v, want ErrNilSection", err)
	}
}

func TestNewRequiresIssuer(t *testing.T) {
	_, err := New(context.Background(), &Section{Clients: map[string]Config{
		"api": {ClientID: "id"},
	}})
	if !errors.Is(err, ErrNoIssuer) {
		t.Fatalf("New() = %v, want ErrNoIssuer", err)
	}
	if !strings.Contains(err.Error(), `"api"`) {
		t.Errorf("error %q does not mention client name", err)
	}
}

func TestNewDiscoveryErrors(t *testing.T) {
	tests := []struct {
		name    string
		handler http.HandlerFunc
		want    error
	}{
		{
			name: "status",
			handler: func(w http.ResponseWriter, r *http.Request) {
				http.Error(w, "boom", http.StatusInternalServerError)
			},
			want: ErrDiscovery,
		},
		{
			name: "malformed json",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, `{"token_endpoint":`)
			},
			want: ErrDiscovery,
		},
		{
			name: "no token endpoint",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = fmt.Fprintf(w, `{"issuer":"http://%s"}`, r.Host)
			},
			want: ErrNoTokenEndpoint,
		},
		{
			name: "issuer mismatch",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, `{"issuer":"https://other.example.com","token_endpoint":"https://other.example.com/token"}`)
			},
			want: ErrDiscovery,
		},
		{
			name: "non-https token endpoint",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = fmt.Fprintf(w, `{"issuer":"http://%s","token_endpoint":"http://idp.example.com/token"}`, r.Host)
			},
			want: ErrDiscovery,
		},
		{
			name: "non-https device endpoint",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = fmt.Fprintf(w, `{"issuer":"http://%s","token_endpoint":"https://idp.example.com/token","device_authorization_endpoint":"http://idp.example.com/device"}`, r.Host)
			},
			want: ErrDiscovery,
		},
		{
			name: "redirect rejected",
			handler: func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, "https://other.example.com"+wellKnownPath, http.StatusFound)
			},
			want: ErrDiscovery,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			t.Cleanup(srv.Close)

			_, err := New(context.Background(), &Section{Clients: map[string]Config{
				"api": {Issuer: srv.URL, ClientID: "id"},
			}})
			if !errors.Is(err, tc.want) {
				t.Fatalf("New() = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestDiscoveryCachedPerIssuer(t *testing.T) {
	srv := newOIDCServer(t)
	clients := newTestClients(t, srv, "a", "b")

	if got := srv.discoveryRequests(); got != 1 {
		t.Fatalf("discovery requests after New = %d, want 1", got)
	}
	for _, name := range []string{"a", "b"} {
		if _, err := clients.Token(context.Background(), name); err != nil {
			t.Fatalf("Token(%q): %v", name, err)
		}
	}
	if got := srv.discoveryRequests(); got != 1 {
		t.Errorf("discovery requests = %d, want 1 (issuer must be cached)", got)
	}
	if got := srv.tokenRequests(); got != 2 {
		t.Errorf("token requests = %d, want 2 (one per client)", got)
	}
}

func TestTokenCached(t *testing.T) {
	srv := newOIDCServer(t)
	clients := newTestClients(t, srv, "api")

	first, err := clients.Token(context.Background(), "api")
	if err != nil {
		t.Fatalf("Token: %v", err)
	}
	second, err := clients.Token(context.Background(), "api")
	if err != nil {
		t.Fatalf("Token: %v", err)
	}

	if first != second {
		t.Errorf("tokens differ: %q != %q", first, second)
	}
	if want := "token-1"; first != want {
		t.Errorf("token = %q, want %q", first, want)
	}
	if got := srv.tokenRequests(); got != 1 {
		t.Errorf("token requests = %d, want 1 (cache must be used)", got)
	}

	req := srv.lastRequest(t)
	if req.user != srv.clientID || req.pass != srv.clientSecret {
		t.Errorf("basic auth = %q:%q, want %q:%q", req.user, req.pass, srv.clientID, srv.clientSecret)
	}
	if got := req.form.Get("grant_type"); got != "client_credentials" {
		t.Errorf("grant_type = %q, want client_credentials", got)
	}
	if got := req.form.Get("audience"); got != "" {
		t.Errorf("audience = %q, want empty without Audience", got)
	}
}

func TestTokenConcurrentSingleFetch(t *testing.T) {
	srv := newOIDCServer(t)
	clients := newTestClients(t, srv, "api")

	const n = 16
	tokens := make([]string, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tokens[i], errs[i] = clients.Token(context.Background(), "api")
		}()
	}
	wg.Wait()

	for i := range n {
		if errs[i] != nil {
			t.Fatalf("Token #%d: %v", i, errs[i])
		}
		if tokens[i] != tokens[0] {
			t.Errorf("Token #%d = %q, want %q", i, tokens[i], tokens[0])
		}
	}
	if got := srv.tokenRequests(); got != 1 {
		t.Errorf("token requests = %d, want 1", got)
	}
}

func TestTokenRefreshedBeforeExpiry(t *testing.T) {
	srv := newOIDCServer(t)
	clients := newTestClients(t, srv, "api")

	clock := time.Now()
	clients.now = func() time.Time { return clock }

	first, err := clients.Token(context.Background(), "api")
	if err != nil {
		t.Fatalf("Token: %v", err)
	}

	// Остаётся ~31s: запаса expiryDelta (30s) хватает — токен ещё годен.
	clock = clock.Add(time.Hour - 31*time.Second)
	again, err := clients.Token(context.Background(), "api")
	if err != nil {
		t.Fatalf("Token: %v", err)
	}
	if again != first {
		t.Errorf("token refreshed too early: %q != %q", again, first)
	}
	if got := srv.tokenRequests(); got != 1 {
		t.Errorf("token requests = %d, want 1", got)
	}

	// Остаётся ~29s: меньше expiryDelta — токен обновляется заранее.
	clock = clock.Add(2 * time.Second)
	fresh, err := clients.Token(context.Background(), "api")
	if err != nil {
		t.Fatalf("Token: %v", err)
	}
	if fresh == first {
		t.Errorf("token was not refreshed: %q", fresh)
	}
	if got := srv.tokenRequests(); got != 2 {
		t.Errorf("token requests = %d, want 2", got)
	}
}

func TestTransportSetsBearerToken(t *testing.T) {
	srv := newOIDCServer(t)
	clients := newTestClients(t, srv, "api")

	var mu sync.Mutex
	var headers []string
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		headers = append(headers, r.Header.Get("Authorization"))
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(target.Close)

	httpClient := clients.HTTPClient("api")
	for i := 0; i < 2; i++ {
		resp, err := httpClient.Get(target.URL)
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}

	mu.Lock()
	got := append([]string(nil), headers...)
	mu.Unlock()

	if want := []string{"Bearer token-1", "Bearer token-1"}; !slices.Equal(got, want) {
		t.Errorf("Authorization headers = %q, want %q", got, want)
	}
	if n := srv.tokenRequests(); n != 1 {
		t.Errorf("token requests = %d, want 1", n)
	}
}

func TestTransportRetriesOnceOn401(t *testing.T) {
	srv := newOIDCServer(t)
	clients := newTestClients(t, srv, "api")

	var mu sync.Mutex
	var seen []string
	calls := 0
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		n := calls
		seen = append(seen, r.Header.Get("Authorization"))
		mu.Unlock()
		if n == 1 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(target.Close)

	httpClient := clients.HTTPClient("api")
	resp, err := httpClient.Get(target.URL)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}

	mu.Lock()
	got := append([]string(nil), seen...)
	mu.Unlock()

	want := []string{"Bearer token-1", "Bearer token-2"}
	if !slices.Equal(got, want) {
		t.Errorf("Authorization headers = %q, want %q", got, want)
	}
	if n := srv.tokenRequests(); n != 2 {
		t.Errorf("token requests = %d, want 2 (cache invalidated after 401)", n)
	}

	// После успешного повтора кэш содержит свежий токен.
	resp, err = httpClient.Get(target.URL)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	_ = resp.Body.Close()

	mu.Lock()
	got = append([]string(nil), seen...)
	mu.Unlock()

	if last := got[len(got)-1]; last != "Bearer token-2" {
		t.Errorf("Authorization after retry = %q, want Bearer token-2", last)
	}
	if n := srv.tokenRequests(); n != 2 {
		t.Errorf("token requests after cached retry = %d, want 2", n)
	}
}

func TestTransportRetriesOnlyOnce(t *testing.T) {
	srv := newOIDCServer(t)
	clients := newTestClients(t, srv, "api")

	var calls atomic.Int64
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(target.Close)

	resp, err := clients.HTTPClient("api").Get(target.URL)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	_ = resp.Body.Close()

	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401", resp.StatusCode)
	}
	if got := calls.Load(); got != 2 {
		t.Errorf("target calls = %d, want 2 (one retry only)", got)
	}
	if got := srv.tokenRequests(); got != 2 {
		t.Errorf("token requests = %d, want 2", got)
	}
}

func TestTransportTokenError(t *testing.T) {
	srv := newOIDCServer(t)
	srv.tokenStatus = http.StatusInternalServerError
	clients := newTestClients(t, srv, "api")

	if _, err := clients.Token(context.Background(), "api"); err == nil {
		t.Fatal("Token() = nil error, want token endpoint error")
	} else if !strings.Contains(err.Error(), `"api"`) {
		t.Errorf("Token error %q does not mention client name", err)
	}

	resp, err := clients.HTTPClient("api").Get("https://api.example.com/")
	if err == nil {
		_ = resp.Body.Close()
		t.Fatal("Get() = nil error, want token endpoint error")
	}
	if !strings.Contains(err.Error(), `"api"`) {
		t.Errorf("transport error %q does not mention client name", err)
	}
}

func TestUnknownClient(t *testing.T) {
	// Пустая секция валидна: клиентов нет, discovery не нужен.
	clients, err := New(context.Background(), &Section{})
	if err != nil {
		t.Fatalf("New(empty section): %v", err)
	}

	_, err = clients.Token(context.Background(), "missing")
	if !errors.Is(err, ErrUnknownClient) {
		t.Fatalf("Token(missing) = %v, want ErrUnknownClient", err)
	}
	if !strings.Contains(err.Error(), `"missing"`) {
		t.Errorf("error %q does not mention client name", err)
	}

	req := httptest.NewRequest(http.MethodGet, "https://api.example.com/", nil)
	if _, err := clients.Transport("missing").RoundTrip(req); !errors.Is(err, ErrUnknownClient) {
		t.Errorf("Transport(missing).RoundTrip() = %v, want ErrUnknownClient", err)
	}
	if resp, err := clients.HTTPClient("missing").Get("https://api.example.com/"); err == nil {
		_ = resp.Body.Close()
		t.Errorf("HTTPClient(missing).Get() = nil error, want ErrUnknownClient")
	}
}

func TestSectionJSONConfig(t *testing.T) {
	srv := newOIDCServer(t)

	raw := fmt.Sprintf(`{
		"clients": {
			"billing": {
				"issuer": %q,
				"client_id": %q,
				"client_secret": %q,
				"scopes": ["read", "write"],
				"audience": "https://api.example.com"
			}
		}
	}`, srv.URL, srv.clientID, srv.clientSecret)

	var section Section
	if err := json.Unmarshal([]byte(raw), &section); err != nil {
		t.Fatalf("unmarshal section: %v", err)
	}
	if got := section.Clients["billing"].ClientSecret.Reveal(); got != srv.clientSecret {
		t.Fatalf("client secret = %q, want %q", got, srv.clientSecret)
	}

	clients, err := New(context.Background(), &section)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	token, err := clients.Token(context.Background(), "billing")
	if err != nil {
		t.Fatalf("Token: %v", err)
	}
	if want := "token-1"; token != want {
		t.Errorf("token = %q, want %q", token, want)
	}

	req := srv.lastRequest(t)
	if req.user != srv.clientID || req.pass != srv.clientSecret {
		t.Errorf("basic auth = %q:%q, want %q:%q", req.user, req.pass, srv.clientID, srv.clientSecret)
	}
	if got := req.form.Get("scope"); got != "read write" {
		t.Errorf("scope = %q, want %q", got, "read write")
	}
	if got := req.form.Get("audience"); got != "https://api.example.com" {
		t.Errorf("audience = %q, want %q", got, "https://api.example.com")
	}
}

func TestPostFormDoesNotFollowRedirects(t *testing.T) {
	redirected := false
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirected = true
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(target.Close)

	srv := newOIDCServer(t)
	clients := newTestClients(t, srv, "api")

	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	t.Cleanup(redir.Close)

	cl, err := clients.lookup("api")
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	status, _, err := clients.postForm(context.Background(), redir.URL, url.Values{"grant_type": {"client_credentials"}}, cl)
	if err != nil {
		t.Fatalf("postForm: %v", err)
	}
	if status != http.StatusFound {
		t.Fatalf("status = %d, want %d", status, http.StatusFound)
	}
	if redirected {
		t.Fatal("postForm followed redirect, want no-redirect")
	}
}
