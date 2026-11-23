package client

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/baibeicha/flecta/auth/oidc/dpop"
	"github.com/baibeicha/flecta/config"
)

// dpopTokenRequest — запрос к token endpoint, записанный тестовым сервером.
type dpopTokenRequest struct {
	user  string
	pass  string
	proof string
	err   error // ошибка проверки proof на сервере
}

// dpopIDPServer — тестовый issuer с discovery и token endpoint, проверяющий
// DPoP-proof на запросе client_credentials.
type dpopIDPServer struct {
	*httptest.Server

	clientID     string
	clientSecret string
	requireDPoP  bool // false — сервер работает по Bearer

	discoveries atomic.Int64
	tokens      atomic.Int64

	verifier *dpop.Verifier

	mu       sync.Mutex
	requests []dpopTokenRequest
}

// newDPoPIDPServer поднимает issuer и закрывает его по завершении теста.
func newDPoPIDPServer(t *testing.T) *dpopIDPServer {
	t.Helper()

	s := &dpopIDPServer{
		clientID:     "dpop-client",
		clientSecret: "dpop-secret",
		requireDPoP:  true,
		verifier:     dpop.NewVerifier(),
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

// serveToken проверяет client_credentials-запрос (включая DPoP-proof) и
// выдаёт токен.
func (s *dpopIDPServer) serveToken(w http.ResponseWriter, r *http.Request) {
	n := s.tokens.Add(1)

	if err := r.ParseForm(); err != nil {
		http.Error(w, "parse form: "+err.Error(), http.StatusBadRequest)
		return
	}
	user, pass, _ := r.BasicAuth()

	rec := dpopTokenRequest{user: user, pass: pass, proof: r.Header.Get("DPoP")}
	if s.requireDPoP {
		rec.err = s.checkProof(rec.proof)
	}

	s.mu.Lock()
	s.requests = append(s.requests, rec)
	s.mu.Unlock()

	if rec.err != nil {
		http.Error(w, "invalid dpop: "+rec.err.Error(), http.StatusBadRequest)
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

	tokenType := "Bearer"
	if s.requireDPoP {
		tokenType = "DPoP"
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token": fmt.Sprintf("dpop-token-%d", n),
		"token_type":   tokenType,
		"expires_in":   3600,
	})
}

// checkProof проверяет proof запроса к token endpoint: подпись, htm/htu
// (htu — token endpoint) и отсутствие ath. Токена ещё нет, поэтому
// используется VerifyBinding (D-03), а не VerifyWithToken с пустой строкой.
func (s *dpopIDPServer) checkProof(proof string) error {
	if proof == "" {
		return errors.New("missing DPoP proof")
	}
	if _, err := s.verifier.VerifyBinding(http.MethodPost, s.URL+"/token", proof); err != nil {
		return err
	}
	claims, err := decodeProofClaims(proof)
	if err != nil {
		return err
	}
	if ath, ok := claims["ath"]; ok {
		return fmt.Errorf("token proof has ath=%v, want none", ath)
	}
	return nil
}

// tokenRequests — число обращений к token endpoint.
func (s *dpopIDPServer) tokenRequests() int { return int(s.tokens.Load()) }

// discoveryRequests — число обращений к discovery-документу.
func (s *dpopIDPServer) discoveryRequests() int { return int(s.discoveries.Load()) }

// lastRequest отдаёт последний запрос к token endpoint.
func (s *dpopIDPServer) lastRequest(t *testing.T) dpopTokenRequest {
	t.Helper()

	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.requests) == 0 {
		t.Fatal("token endpoint was not called")
	}
	return s.requests[len(s.requests)-1]
}

// requestSnapshot отдаёт копию запросов к token endpoint.
func (s *dpopIDPServer) requestSnapshot() []dpopTokenRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]dpopTokenRequest(nil), s.requests...)
}

// dpopResourceRequest — запрос к ресурсному серверу.
type dpopResourceRequest struct {
	method string
	url    string // URL без query: так его видит proof htu
	auth   string
	token  string
	proof  string
	err    error // ошибка проверки DPoP на сервере
}

// dpopResourceServer — защищённый ресурс, проверяющий Authorization: DPoP
// и proof с ath.
type dpopResourceServer struct {
	*httptest.Server

	requireDPoP bool // false — ресурс не требует DPoP (сценарий Bearer)
	failures    int  // сколько первых запросов ответить 401
	verifier    *dpop.Verifier

	mu       sync.Mutex
	requests []dpopResourceRequest
}

// newDPoPResourceServer поднимает ресурсный сервер и закрывает его по
// завершении теста.
func newDPoPResourceServer(t *testing.T) *dpopResourceServer {
	t.Helper()

	s := &dpopResourceServer{requireDPoP: true, verifier: dpop.NewVerifier()}
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.Close)
	return s
}

// serve проверяет DPoP-заголовки запроса и отвечает 401 для первых
// s.failures запросов.
func (s *dpopResourceServer) serve(w http.ResponseWriter, r *http.Request) {
	rec := dpopResourceRequest{
		method: r.Method,
		url:    s.URL + r.URL.Path,
		auth:   r.Header.Get("Authorization"),
		proof:  r.Header.Get("DPoP"),
	}
	if token, ok := strings.CutPrefix(rec.auth, "DPoP "); ok {
		rec.token = token
	}
	if s.requireDPoP {
		rec.err = s.checkRequest(rec)
	}

	s.mu.Lock()
	fail := len(s.requests) < s.failures
	s.requests = append(s.requests, rec)
	s.mu.Unlock()

	if rec.err != nil {
		http.Error(w, "invalid dpop: "+rec.err.Error(), http.StatusBadRequest)
		return
	}
	if fail {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"ok":true}`)
}

// checkRequest проверяет Authorization: DPoP <token> и proof с ath,
// привязанный к методу и URL запроса.
func (s *dpopResourceServer) checkRequest(rec dpopResourceRequest) error {
	if !strings.HasPrefix(rec.auth, "DPoP ") {
		return fmt.Errorf("Authorization = %q, want %q scheme", rec.auth, "DPoP")
	}
	if rec.token == "" {
		return errors.New("empty access token")
	}
	if rec.proof == "" {
		return errors.New("missing DPoP proof")
	}
	_, err := s.verifier.VerifyWithToken(rec.method, rec.url, rec.proof, rec.token)
	return err
}

// lastRequest отдаёт последний запрос к ресурсу.
func (s *dpopResourceServer) lastRequest(t *testing.T) dpopResourceRequest {
	t.Helper()

	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.requests) == 0 {
		t.Fatal("resource server was not called")
	}
	return s.requests[len(s.requests)-1]
}

// requestSnapshot отдаёт копию запросов к ресурсу.
func (s *dpopResourceServer) requestSnapshot() []dpopResourceRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]dpopResourceRequest(nil), s.requests...)
}

// decodeProofClaims разбирает payload proof-JWT без проверки подписи.
func decodeProofClaims(proof string) (map[string]any, error) {
	parts := strings.Split(proof, ".")
	if len(parts) != 3 {
		return nil, fmt.Errorf("proof %q has %d segments, want 3", proof, len(parts))
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, fmt.Errorf("decode proof payload: %w", err)
	}
	var claims map[string]any
	if err := json.Unmarshal(raw, &claims); err != nil {
		return nil, fmt.Errorf("unmarshal proof payload: %w", err)
	}
	return claims, nil
}

// proofClaims разбирает payload proof-JWT или валит тест.
func proofClaims(t *testing.T, proof string) map[string]any {
	t.Helper()

	claims, err := decodeProofClaims(proof)
	if err != nil {
		t.Fatalf("decode proof: %v", err)
	}
	return claims
}

// requireProofClaim проверяет строковый claim proof.
func requireProofClaim(t *testing.T, proof, name, want string) {
	t.Helper()

	got, _ := proofClaims(t, proof)[name].(string)
	if got != want {
		t.Errorf("proof %s = %q, want %q", name, got, want)
	}
}

// requireNoProofClaim проверяет, что claim в proof отсутствует.
func requireNoProofClaim(t *testing.T, proof, name string) {
	t.Helper()

	if value, ok := proofClaims(t, proof)[name]; ok {
		t.Errorf("proof has %s = %v, want it absent", name, value)
	}
}

// newDPoPClients создаёт клиента "api" на тестовом issuer с опциями.
func newDPoPClients(t *testing.T, srv *dpopIDPServer, opts ...Option) *Clients {
	t.Helper()

	cfg := &Section{Clients: map[string]Config{
		"api": {
			Issuer:       srv.URL,
			ClientID:     srv.clientID,
			ClientSecret: config.Secret(srv.clientSecret),
		},
	}}
	clients, err := New(context.Background(), cfg, opts...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return clients
}

func TestDPoPTokenRequest(t *testing.T) {
	srv := newDPoPIDPServer(t)
	key, err := dpop.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	clients := newDPoPClients(t, srv, WithDPoP(key))

	token, err := clients.Token(context.Background(), "api")
	if err != nil {
		t.Fatalf("Token: %v", err)
	}
	if want := "dpop-token-1"; token != want {
		t.Errorf("Token() = %q, want %q", token, want)
	}
	if got := srv.tokenRequests(); got != 1 {
		t.Errorf("token requests = %d, want 1", got)
	}
	if got := srv.discoveryRequests(); got != 1 {
		t.Errorf("discovery requests = %d, want 1", got)
	}

	req := srv.lastRequest(t)
	if req.err != nil {
		t.Fatalf("token endpoint rejected DPoP proof: %v", req.err)
	}
	if req.user != srv.clientID || req.pass != srv.clientSecret {
		t.Errorf("basic auth = %q:%q, want %q:%q", req.user, req.pass, srv.clientID, srv.clientSecret)
	}
	if req.proof == "" {
		t.Fatal("token request has no DPoP header")
	}
	// htu — token endpoint, ath на запросе токена не передаётся.
	requireProofClaim(t, req.proof, "htm", http.MethodPost)
	requireProofClaim(t, req.proof, "htu", srv.URL+"/token")
	requireNoProofClaim(t, req.proof, "ath")
}

func TestDPoPResourceRequest(t *testing.T) {
	idp := newDPoPIDPServer(t)
	res := newDPoPResourceServer(t)
	key, err := dpop.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	clients := newDPoPClients(t, idp, WithDPoP(key))

	resp, err := clients.HTTPClient("api").Get(res.URL + "/items?limit=2")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %q)", resp.StatusCode, body)
	}
	if got, want := string(body), `{"ok":true}`; got != want {
		t.Errorf("body = %q, want %q", got, want)
	}

	rec := res.lastRequest(t)
	if rec.err != nil {
		t.Fatalf("resource rejected DPoP request: %v", rec.err)
	}
	if want := "DPoP dpop-token-1"; rec.auth != want {
		t.Errorf("Authorization = %q, want %q", rec.auth, want)
	}
	requireProofClaim(t, rec.proof, "htm", http.MethodGet)
	requireProofClaim(t, rec.proof, "htu", res.URL+"/items")
	if _, ok := proofClaims(t, rec.proof)["ath"]; !ok {
		t.Error("resource proof has no ath")
	}

	if got := idp.tokenRequests(); got != 1 {
		t.Errorf("token requests = %d, want 1", got)
	}
}

func TestDPoPDisabledUsesBearer(t *testing.T) {
	tests := []struct {
		name string
		opts []Option
	}{
		{name: "no options"},
		{name: "nil key", opts: []Option{WithDPoP(nil)}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			idp := newDPoPIDPServer(t)
			idp.requireDPoP = false
			res := newDPoPResourceServer(t)
			res.requireDPoP = false
			clients := newDPoPClients(t, idp, tc.opts...)

			token, err := clients.Token(context.Background(), "api")
			if err != nil {
				t.Fatalf("Token: %v", err)
			}
			if want := "dpop-token-1"; token != want {
				t.Errorf("Token() = %q, want %q", token, want)
			}

			req := idp.lastRequest(t)
			if req.proof != "" {
				t.Errorf("token request has DPoP header %q, want none", req.proof)
			}
			if req.user != idp.clientID || req.pass != idp.clientSecret {
				t.Errorf("basic auth = %q:%q, want %q:%q", req.user, req.pass, idp.clientID, idp.clientSecret)
			}

			resp, err := clients.HTTPClient("api").Get(res.URL + "/items")
			if err != nil {
				t.Fatalf("Get: %v", err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status = %d, want 200", resp.StatusCode)
			}

			rec := res.lastRequest(t)
			if want := "Bearer dpop-token-1"; rec.auth != want {
				t.Errorf("Authorization = %q, want %q", rec.auth, want)
			}
			if rec.proof != "" {
				t.Errorf("resource request has DPoP header %q, want none", rec.proof)
			}
		})
	}
}

func TestDPoPRetryOn401(t *testing.T) {
	idp := newDPoPIDPServer(t)
	res := newDPoPResourceServer(t)
	res.failures = 1
	key, err := dpop.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	clients := newDPoPClients(t, idp, WithDPoP(key))

	resp, err := clients.HTTPClient("api").Get(res.URL + "/items")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}

	recs := res.requestSnapshot()
	if len(recs) != 2 {
		t.Fatalf("resource requests = %d, want 2 (one retry after 401)", len(recs))
	}
	for i, rec := range recs {
		if rec.err != nil {
			t.Fatalf("resource request #%d rejected: %v", i+1, rec.err)
		}
	}

	// Повтор уходит с новым токеном и новым proof.
	if want := "dpop-token-1"; recs[0].token != want {
		t.Errorf("first token = %q, want %q", recs[0].token, want)
	}
	if want := "dpop-token-2"; recs[1].token != want {
		t.Errorf("second token = %q, want %q", recs[1].token, want)
	}
	if recs[0].proof == recs[1].proof {
		t.Error("proof was not regenerated for the retried request")
	}
	if got := idp.tokenRequests(); got != 2 {
		t.Errorf("token requests = %d, want 2 (cache invalidated after 401)", got)
	}

	// Каждый запрос к token endpoint тоже нёс валидный proof.
	reqs := idp.requestSnapshot()
	if len(reqs) != 2 {
		t.Fatalf("token requests recorded = %d, want 2", len(reqs))
	}
	for i, req := range reqs {
		if req.err != nil {
			t.Errorf("token request #%d proof invalid: %v", i+1, req.err)
		}
		if req.proof == "" {
			t.Errorf("token request #%d has no DPoP header", i+1)
		}
	}
}

func TestDPoPResourceProofMatchesRequest(t *testing.T) {
	idp := newDPoPIDPServer(t)
	res := newDPoPResourceServer(t)
	key, err := dpop.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	clients := newDPoPClients(t, idp, WithDPoP(key))
	httpClient := clients.HTTPClient("api")

	getResp, err := httpClient.Get(res.URL + "/read/a?x=1")
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	_ = getResp.Body.Close()

	postResp, err := httpClient.Post(res.URL+"/write/b?y=2", "text/plain", strings.NewReader("payload"))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	_ = postResp.Body.Close()

	recs := res.requestSnapshot()
	if len(recs) != 2 {
		t.Fatalf("resource requests = %d, want 2", len(recs))
	}

	tests := []struct {
		name   string
		rec    dpopResourceRequest
		method string
		url    string
	}{
		{name: "GET", rec: recs[0], method: http.MethodGet, url: res.URL + "/read/a"},
		{name: "POST", rec: recs[1], method: http.MethodPost, url: res.URL + "/write/b"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.rec.err != nil {
				t.Fatalf("resource rejected proof: %v", tc.rec.err)
			}
			if tc.rec.method != tc.method {
				t.Errorf("request method = %q, want %q", tc.rec.method, tc.method)
			}
			// htu не содержит query, htm — метод именно этого запроса.
			requireProofClaim(t, tc.rec.proof, "htm", tc.method)
			requireProofClaim(t, tc.rec.proof, "htu", tc.url)
			if tc.rec.url != tc.url {
				t.Errorf("request url = %q, want %q", tc.rec.url, tc.url)
			}

			// Proof не подходит к другому методу или URL.
			if _, err := dpop.NewVerifier().Verify(http.MethodPut, tc.url, tc.rec.proof); !errors.Is(err, dpop.ErrMethod) {
				t.Errorf("Verify with another method = %v, want ErrMethod", err)
			}
			if _, err := dpop.NewVerifier().Verify(tc.method, tc.url+"/other", tc.rec.proof); !errors.Is(err, dpop.ErrURL) {
				t.Errorf("Verify with another url = %v, want ErrURL", err)
			}
		})
	}
}
