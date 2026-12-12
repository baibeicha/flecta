package client

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/baibeicha/flecta/config"
)

// exchangeServer — тестовый issuer с token endpoint для token exchange.
type exchangeServer struct {
	*httptest.Server

	clientID     string
	clientSecret string

	// status — не 0: token endpoint отвечает этой ошибкой.
	status int
	// body — непустое: сырое тело ответа token endpoint.
	body string
	// reply — JSON-ответ token endpoint.
	reply map[string]any

	discoveries atomic.Int64
	tokens      atomic.Int64

	mu    sync.Mutex
	forms []recordedForm
}

// newExchangeServer поднимает issuer и закрывает его по завершении теста.
func newExchangeServer(t *testing.T) *exchangeServer {
	t.Helper()

	s := &exchangeServer{
		clientID:     "exchange-client",
		clientSecret: "exchange-secret",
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

// serveToken записывает запрос и отдаёт заготовленный ответ.
func (s *exchangeServer) serveToken(w http.ResponseWriter, r *http.Request) {
	s.tokens.Add(1)

	if err := r.ParseForm(); err != nil {
		http.Error(w, "parse form: "+err.Error(), http.StatusBadRequest)
		return
	}
	user, pass, _ := r.BasicAuth()
	s.mu.Lock()
	s.forms = append(s.forms, recordedForm{user: user, pass: pass, form: r.PostForm})
	status := s.status
	raw := s.body
	reply := s.reply
	s.mu.Unlock()

	if status != 0 {
		http.Error(w, "token endpoint failure", status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if raw != "" {
		_, _ = io.WriteString(w, raw)
		return
	}
	if reply == nil {
		http.Error(w, "no scripted token reply", http.StatusInternalServerError)
		return
	}
	if code, ok := reply["error"].(string); ok && code != "" {
		w.WriteHeader(http.StatusBadRequest)
	}
	_ = json.NewEncoder(w).Encode(reply)
}

// setReply задаёт успешный ответ token endpoint.
func (s *exchangeServer) setReply(reply map[string]any) {
	s.mu.Lock()
	s.reply = reply
	s.mu.Unlock()
}

// setFailure задаёт ошибочный ответ token endpoint.
func (s *exchangeServer) setFailure(status int, body string) {
	s.mu.Lock()
	s.status = status
	s.body = body
	s.mu.Unlock()
}

// tokenRequests — число обращений к token endpoint.
func (s *exchangeServer) tokenRequests() int { return int(s.tokens.Load()) }

// discoveryRequests — число обращений к discovery-документу.
func (s *exchangeServer) discoveryRequests() int { return int(s.discoveries.Load()) }

// lastForm отдаёт последний запрос к token endpoint.
func (s *exchangeServer) lastForm(t *testing.T) recordedForm {
	t.Helper()

	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.forms) == 0 {
		t.Fatal("token endpoint was not called")
	}
	return s.forms[len(s.forms)-1]
}

// newExchangeClients создаёт клиента "exchange" на тестовом issuer.
func newExchangeClients(t *testing.T, srv *exchangeServer, mutate func(*Config)) *Clients {
	t.Helper()

	cc := Config{
		Issuer:       srv.URL,
		ClientID:     srv.clientID,
		ClientSecret: config.Secret(srv.clientSecret),
	}
	if mutate != nil {
		mutate(&cc)
	}

	clients, err := New(context.Background(), &Section{Clients: map[string]Config{"exchange": cc}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return clients
}

func TestExchange(t *testing.T) {
	srv := newExchangeServer(t)
	srv.setReply(map[string]any{
		"access_token":  "exchanged-token",
		"token_type":    "Bearer",
		"refresh_token": "refresh-token",
		"expires_in":    1800,
	})
	clients := newExchangeClients(t, srv, nil)

	tok, err := clients.Exchange(context.Background(), "exchange", TokenExchange{
		SubjectToken: "subject-token",
		Audience:     "https://api.example.com",
		Scopes:       []string{"read", "write"},
	})
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}

	if got, want := tok.AccessToken, "exchanged-token"; got != want {
		t.Errorf("AccessToken = %q, want %q", got, want)
	}
	if got, want := tok.TokenType, "Bearer"; got != want {
		t.Errorf("TokenType = %q, want %q", got, want)
	}
	if got, want := tok.RefreshToken, "refresh-token"; got != want {
		t.Errorf("RefreshToken = %q, want %q", got, want)
	}
	if tok.Expiry.IsZero() {
		t.Error("Expiry is zero, want expires_in applied")
	} else if remaining := time.Until(tok.Expiry); remaining < 29*time.Minute || remaining > 31*time.Minute {
		t.Errorf("token lifetime = %v, want about 30m", remaining)
	}

	req := srv.lastForm(t)
	if got, want := req.form.Get("grant_type"), "urn:ietf:params:oauth:grant-type:token-exchange"; got != want {
		t.Errorf("grant_type = %q, want %q", got, want)
	}
	if got, want := req.form.Get("subject_token"), "subject-token"; got != want {
		t.Errorf("subject_token = %q, want %q", got, want)
	}
	if got, want := req.form.Get("subject_token_type"), "urn:ietf:params:oauth:token-type:access_token"; got != want {
		t.Errorf("subject_token_type = %q, want default %q", got, want)
	}
	if got, want := req.form.Get("audience"), "https://api.example.com"; got != want {
		t.Errorf("audience = %q, want %q", got, want)
	}
	if got, want := req.form.Get("scope"), "read write"; got != want {
		t.Errorf("scope = %q, want %q", got, want)
	}
	if req.user != srv.clientID || req.pass != srv.clientSecret {
		t.Errorf("basic auth = %q:%q, want %q:%q", req.user, req.pass, srv.clientID, srv.clientSecret)
	}
	if got := srv.discoveryRequests(); got != 1 {
		t.Errorf("discovery requests = %d, want 1", got)
	}
}

func TestExchangeExplicitSubjectTokenType(t *testing.T) {
	srv := newExchangeServer(t)
	srv.setReply(map[string]any{"access_token": "exchanged-token", "token_type": "Bearer"})
	clients := newExchangeClients(t, srv, nil)

	_, err := clients.Exchange(context.Background(), "exchange", TokenExchange{
		SubjectToken:     "jwt-token",
		SubjectTokenType: "urn:ietf:params:oauth:token-type:jwt",
	})
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}

	req := srv.lastForm(t)
	if got, want := req.form.Get("subject_token_type"), "urn:ietf:params:oauth:token-type:jwt"; got != want {
		t.Errorf("subject_token_type = %q, want %q", got, want)
	}
	if req.form.Has("audience") {
		t.Errorf("audience = %q, want it omitted", req.form.Get("audience"))
	}
	if req.form.Has("scope") {
		t.Errorf("scope = %q, want it omitted", req.form.Get("scope"))
	}
	for _, field := range []string{"resource", "requested_token_type", "actor_token", "actor_token_type"} {
		if req.form.Has(field) {
			t.Errorf("%s = %q, want it omitted", field, req.form.Get(field))
		}
	}
}

func TestExchangeRFC8693OptionalFields(t *testing.T) {
	srv := newExchangeServer(t)
	srv.setReply(map[string]any{"access_token": "delegated-token", "token_type": "Bearer"})
	clients := newExchangeClients(t, srv, nil)

	_, err := clients.Exchange(context.Background(), "exchange", TokenExchange{
		SubjectToken:       "subject-tok",
		Resource:           "https://resource.example.com/api",
		RequestedTokenType: "urn:ietf:params:oauth:token-type:access_token",
		ActorToken:         "actor-tok",
		ActorTokenType:     "urn:ietf:params:oauth:token-type:jwt",
	})
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}

	req := srv.lastForm(t)
	checks := map[string]string{
		"resource":             "https://resource.example.com/api",
		"requested_token_type": "urn:ietf:params:oauth:token-type:access_token",
		"actor_token":          "actor-tok",
		"actor_token_type":     "urn:ietf:params:oauth:token-type:jwt",
	}
	for k, want := range checks {
		if got := req.form.Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
}

func TestExchangeNoSecret(t *testing.T) {
	srv := newExchangeServer(t)
	srv.setReply(map[string]any{"access_token": "exchanged-token", "token_type": "Bearer"})
	clients := newExchangeClients(t, srv, func(cc *Config) {
		cc.ClientSecret = ""
	})

	if _, err := clients.Exchange(context.Background(), "exchange", TokenExchange{SubjectToken: "subject-token"}); err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	req := srv.lastForm(t)
	if req.user != "" || req.pass != "" {
		t.Errorf("basic auth = %q:%q, want none without client secret", req.user, req.pass)
	}
}

func TestExchangeErrors(t *testing.T) {
	t.Run("unknown client", func(t *testing.T) {
		clients, err := New(context.Background(), &Section{})
		if err != nil {
			t.Fatalf("New(empty section): %v", err)
		}
		_, err = clients.Exchange(context.Background(), "missing", TokenExchange{SubjectToken: "subject-token"})
		if !errors.Is(err, ErrUnknownClient) {
			t.Fatalf("Exchange(missing) = %v, want ErrUnknownClient", err)
		}
	})

	t.Run("no subject token", func(t *testing.T) {
		srv := newExchangeServer(t)
		clients := newExchangeClients(t, srv, nil)

		_, err := clients.Exchange(context.Background(), "exchange", TokenExchange{})
		if !errors.Is(err, ErrNoSubjectToken) {
			t.Fatalf("Exchange(empty) = %v, want ErrNoSubjectToken", err)
		}
		if got := srv.tokenRequests(); got != 0 {
			t.Errorf("token requests = %d, want 0", got)
		}
	})

	t.Run("oauth error", func(t *testing.T) {
		srv := newExchangeServer(t)
		srv.setReply(map[string]any{
			"error":             "invalid_request",
			"error_description": "subject_token is malformed",
		})
		clients := newExchangeClients(t, srv, nil)

		_, err := clients.Exchange(context.Background(), "exchange", TokenExchange{SubjectToken: "bad"})
		if err == nil {
			t.Fatal("Exchange() = nil error, want oauth error")
		}
		for _, want := range []string{"invalid_request", "subject_token is malformed", `"exchange"`} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error %q does not contain %q", err, want)
			}
		}
	})

	t.Run("server error", func(t *testing.T) {
		srv := newExchangeServer(t)
		srv.setFailure(http.StatusInternalServerError, "")
		clients := newExchangeClients(t, srv, nil)

		_, err := clients.Exchange(context.Background(), "exchange", TokenExchange{SubjectToken: "subject-token"})
		if err == nil {
			t.Fatal("Exchange() = nil error, want server error")
		}
		if !strings.Contains(err.Error(), `"exchange"`) {
			t.Errorf("error %q does not mention client name", err)
		}
	})

	t.Run("malformed response", func(t *testing.T) {
		srv := newExchangeServer(t)
		srv.setFailure(0, `{"access_token":`)
		clients := newExchangeClients(t, srv, nil)

		_, err := clients.Exchange(context.Background(), "exchange", TokenExchange{SubjectToken: "subject-token"})
		if err == nil {
			t.Fatal("Exchange() = nil error, want decode error")
		}
		if !strings.Contains(err.Error(), "decode token response") {
			t.Errorf("error %q does not mention decoding", err)
		}
	})

	t.Run("no access token", func(t *testing.T) {
		srv := newExchangeServer(t)
		srv.setFailure(0, `{"token_type":"Bearer","expires_in":60}`)
		clients := newExchangeClients(t, srv, nil)

		_, err := clients.Exchange(context.Background(), "exchange", TokenExchange{SubjectToken: "subject-token"})
		if err == nil {
			t.Fatal("Exchange() = nil error, want missing access_token error")
		}
		if !strings.Contains(err.Error(), "access_token") {
			t.Errorf("error %q does not mention access_token", err)
		}
	})
}

// TestExchangeCancellation проверяет, что отменённый контекст прерывает запрос.
func TestExchangeCancellation(t *testing.T) {
	srv := newExchangeServer(t)
	srv.setReply(map[string]any{"access_token": "exchanged-token"})
	clients := newExchangeClients(t, srv, nil)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := clients.Exchange(ctx, "exchange", TokenExchange{SubjectToken: "subject-token"})
	if err == nil {
		t.Fatal("Exchange() = nil error, want context error")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Exchange() = %v, want context.Canceled", err)
	}
}
