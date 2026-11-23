package client

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/baibeicha/flecta/config"
)

// recordedForm — form-запрос с basic-аутентификацией, записанный тестовым
// сервером.
type recordedForm struct {
	user string
	pass string
	form url.Values
}

// deviceServer — тестовый issuer с device_authorization_endpoint и token
// endpoint.
type deviceServer struct {
	*httptest.Server

	clientID     string
	clientSecret string

	// Параметры ответа device_authorization_endpoint.
	deviceCode              string
	userCode                string
	verificationURI         string
	verificationURIComplete string
	expiresIn               float64
	interval                float64

	// deviceStatus — не 0: device endpoint отвечает этой ошибкой.
	deviceStatus int
	// deviceBody — непустое: сырое тело ответа device endpoint.
	deviceBody string
	// noDeviceEndpoint скрывает device_authorization_endpoint из discovery.
	noDeviceEndpoint bool

	// tokenStatus — не 0: token endpoint отвечает этой ошибкой.
	tokenStatus int
	// tokenBody — непустое: сырое тело ответа token endpoint.
	tokenBody string

	discoveries atomic.Int64
	tokens      atomic.Int64

	mu           sync.Mutex
	deviceForms  []recordedForm
	tokenForms   []recordedForm
	tokenReplies []map[string]any // сценарий ответов token endpoint
}

// newDeviceServer поднимает issuer и закрывает его по завершении теста.
func newDeviceServer(t *testing.T) *deviceServer {
	t.Helper()

	s := &deviceServer{
		clientID:                "device-client",
		clientSecret:            "device-secret",
		deviceCode:              "device-code-1",
		userCode:                "ABCD-EFGH",
		verificationURI:         "https://idp.example.com/device",
		verificationURIComplete: "https://idp.example.com/device?user_code=ABCD-EFGH",
		expiresIn:               600,
		interval:                0.015, // 15ms, чтобы тесты не ждали секунды
	}

	mux := http.NewServeMux()
	mux.HandleFunc(wellKnownPath, s.serveDiscovery)
	mux.HandleFunc("/device", s.serveDeviceAuthorization)
	mux.HandleFunc("/token", s.serveToken)

	s.Server = httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s
}

// serveDiscovery отдаёт discovery-документ с device endpoint.
func (s *deviceServer) serveDiscovery(w http.ResponseWriter, r *http.Request) {
	s.discoveries.Add(1)

	doc := map[string]string{
		"issuer":         s.URL,
		"token_endpoint": s.URL + "/token",
	}
	if !s.noDeviceEndpoint {
		doc["device_authorization_endpoint"] = s.URL + "/device"
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(doc)
}

// serveDeviceAuthorization отвечает кодами device flow.
func (s *deviceServer) serveDeviceAuthorization(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "parse form: "+err.Error(), http.StatusBadRequest)
		return
	}
	user, pass, _ := r.BasicAuth()
	s.mu.Lock()
	s.deviceForms = append(s.deviceForms, recordedForm{user: user, pass: pass, form: r.PostForm})
	s.mu.Unlock()

	if s.deviceStatus != 0 {
		http.Error(w, "device endpoint failure", s.deviceStatus)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if s.deviceBody != "" {
		_, _ = io.WriteString(w, s.deviceBody)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"device_code":               s.deviceCode,
		"user_code":                 s.userCode,
		"verification_uri":          s.verificationURI,
		"verification_uri_complete": s.verificationURIComplete,
		"expires_in":                s.expiresIn,
		"interval":                  s.interval,
	})
}

// serveToken отдаёт сценарий ответов token endpoint.
func (s *deviceServer) serveToken(w http.ResponseWriter, r *http.Request) {
	n := s.tokens.Add(1)

	if err := r.ParseForm(); err != nil {
		http.Error(w, "parse form: "+err.Error(), http.StatusBadRequest)
		return
	}
	user, pass, _ := r.BasicAuth()
	s.mu.Lock()
	s.tokenForms = append(s.tokenForms, recordedForm{user: user, pass: pass, form: r.PostForm})
	replies := append([]map[string]any(nil), s.tokenReplies...)
	s.mu.Unlock()

	if s.tokenStatus != 0 {
		http.Error(w, "token endpoint failure", s.tokenStatus)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if s.tokenBody != "" {
		_, _ = io.WriteString(w, s.tokenBody)
		return
	}
	if len(replies) == 0 {
		http.Error(w, "no scripted token reply", http.StatusInternalServerError)
		return
	}

	idx := int(n) - 1
	if idx >= len(replies) {
		idx = len(replies) - 1
	}
	reply := replies[idx]
	if code, ok := reply["error"].(string); ok && code != "" {
		w.WriteHeader(http.StatusBadRequest)
	}
	_ = json.NewEncoder(w).Encode(reply)
}

// setTokenReplies задаёт сценарий ответов token endpoint.
func (s *deviceServer) setTokenReplies(replies ...map[string]any) {
	s.mu.Lock()
	s.tokenReplies = replies
	s.mu.Unlock()
}

// discoveryRequests — число обращений к discovery-документу.
func (s *deviceServer) discoveryRequests() int { return int(s.discoveries.Load()) }

// tokenRequests — число обращений к token endpoint.
func (s *deviceServer) tokenRequests() int { return int(s.tokens.Load()) }

// lastDeviceForm отдаёт последний запрос к device endpoint.
func (s *deviceServer) lastDeviceForm(t *testing.T) recordedForm {
	t.Helper()

	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.deviceForms) == 0 {
		t.Fatal("device endpoint was not called")
	}
	return s.deviceForms[len(s.deviceForms)-1]
}

// tokenFormsSnapshot отдаёт копию запросов к token endpoint.
func (s *deviceServer) tokenFormsSnapshot() []recordedForm {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]recordedForm(nil), s.tokenForms...)
}

// newDeviceClients создаёт клиента "device" на тестовом issuer.
func newDeviceClients(t *testing.T, srv *deviceServer, mutate func(*Config)) *Clients {
	t.Helper()

	cc := Config{
		Issuer:       srv.URL,
		ClientID:     srv.clientID,
		ClientSecret: config.Secret(srv.clientSecret),
	}
	if mutate != nil {
		mutate(&cc)
	}

	clients, err := New(context.Background(), &Section{Clients: map[string]Config{"device": cc}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return clients
}

func TestDeviceAuthorization(t *testing.T) {
	srv := newDeviceServer(t)
	clients := newDeviceClients(t, srv, func(cc *Config) {
		cc.Scopes = []string{"openid"}
		cc.DeviceScopes = []string{"device.read", "openid"}
	})

	ctx := context.Background()
	dc, err := clients.DeviceAuthorization(ctx, "device")
	if err != nil {
		t.Fatalf("DeviceAuthorization: %v", err)
	}

	want := DeviceCode{
		DeviceCode:              "device-code-1",
		UserCode:                "ABCD-EFGH",
		VerificationURI:         "https://idp.example.com/device",
		VerificationURIComplete: "https://idp.example.com/device?user_code=ABCD-EFGH",
		ExpiresIn:               600 * time.Second,
		Interval:                15 * time.Millisecond,
	}
	if *dc != want {
		t.Errorf("DeviceAuthorization() = %+v, want %+v", *dc, want)
	}

	req := srv.lastDeviceForm(t)
	if got := req.form.Get("client_id"); got != srv.clientID {
		t.Errorf("client_id = %q, want %q", got, srv.clientID)
	}
	if got := req.form.Get("scope"); got != "device.read openid" {
		t.Errorf("scope = %q, want %q", got, "device.read openid")
	}
	if req.user != srv.clientID || req.pass != srv.clientSecret {
		t.Errorf("basic auth = %q:%q, want %q:%q", req.user, req.pass, srv.clientID, srv.clientSecret)
	}
	if got := srv.discoveryRequests(); got != 1 {
		t.Errorf("discovery requests = %d, want 1", got)
	}

	// Повторный вызов переиспользует закэшированный device endpoint.
	if _, err := clients.DeviceAuthorization(ctx, "device"); err != nil {
		t.Fatalf("DeviceAuthorization #2: %v", err)
	}
	if got := srv.discoveryRequests(); got != 1 {
		t.Errorf("discovery requests after second call = %d, want 1", got)
	}
}

func TestDeviceAuthorizationScopeFallback(t *testing.T) {
	tests := []struct {
		name      string
		mutate    func(*Config)
		wantScope string
	}{
		{
			name: "device scopes override scopes",
			mutate: func(cc *Config) {
				cc.Scopes = []string{"openid"}
				cc.DeviceScopes = []string{"device.read"}
			},
			wantScope: "device.read",
		},
		{
			name: "fallback to scopes",
			mutate: func(cc *Config) {
				cc.Scopes = []string{"openid", "profile"}
			},
			wantScope: "openid profile",
		},
		{
			name:      "no scopes",
			mutate:    nil,
			wantScope: "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := newDeviceServer(t)
			clients := newDeviceClients(t, srv, tc.mutate)

			if _, err := clients.DeviceAuthorization(context.Background(), "device"); err != nil {
				t.Fatalf("DeviceAuthorization: %v", err)
			}
			form := srv.lastDeviceForm(t)
			if got := form.form.Get("scope"); got != tc.wantScope {
				t.Errorf("scope = %q, want %q", got, tc.wantScope)
			}
			if got := form.form.Has("scope"); got != (tc.wantScope != "") {
				t.Errorf("scope present = %t, want %t", got, tc.wantScope != "")
			}
		})
	}
}

func TestDeviceAuthorizationDefaults(t *testing.T) {
	srv := newDeviceServer(t)
	srv.interval = 0
	srv.expiresIn = 0
	clients := newDeviceClients(t, srv, nil)

	dc, err := clients.DeviceAuthorization(context.Background(), "device")
	if err != nil {
		t.Fatalf("DeviceAuthorization: %v", err)
	}
	if dc.Interval != 5*time.Second {
		t.Errorf("Interval = %v, want 5s default", dc.Interval)
	}
	if dc.ExpiresIn != 10*time.Minute {
		t.Errorf("ExpiresIn = %v, want 10m default", dc.ExpiresIn)
	}
}

func TestDeviceAuthorizationNoSecret(t *testing.T) {
	srv := newDeviceServer(t)
	clients := newDeviceClients(t, srv, func(cc *Config) {
		cc.ClientSecret = ""
	})

	if _, err := clients.DeviceAuthorization(context.Background(), "device"); err != nil {
		t.Fatalf("DeviceAuthorization: %v", err)
	}
	req := srv.lastDeviceForm(t)
	if req.user != "" || req.pass != "" {
		t.Errorf("basic auth = %q:%q, want none without client secret", req.user, req.pass)
	}
	if got := req.form.Get("client_id"); got != srv.clientID {
		t.Errorf("client_id = %q, want %q", got, srv.clientID)
	}
}

func TestDeviceAuthorizationErrors(t *testing.T) {
	tests := []struct {
		name     string
		prepare  func(*deviceServer)
		wantErr  error
		wantText string
	}{
		{
			name:     "no device endpoint in discovery",
			prepare:  func(s *deviceServer) { s.noDeviceEndpoint = true },
			wantErr:  ErrNoDeviceEndpoint,
			wantText: `"device"`,
		},
		{
			name:     "endpoint status",
			prepare:  func(s *deviceServer) { s.deviceStatus = http.StatusInternalServerError },
			wantText: `"device"`,
		},
		{
			name:     "malformed json",
			prepare:  func(s *deviceServer) { s.deviceBody = `{"device_code":` },
			wantText: "decode response",
		},
		{
			name:     "no device code",
			prepare:  func(s *deviceServer) { s.deviceBody = `{"user_code":"ABCD"}` },
			wantErr:  ErrNoDeviceCode,
			wantText: `"device"`,
		},
		{
			name:     "oauth error",
			prepare:  func(s *deviceServer) { s.deviceBody = `{"error":"invalid_client","error_description":"bad client"}` },
			wantText: "invalid_client",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := newDeviceServer(t)
			tc.prepare(srv)
			clients := newDeviceClients(t, srv, nil)

			_, err := clients.DeviceAuthorization(context.Background(), "device")
			if err == nil {
				t.Fatal("DeviceAuthorization() = nil error, want error")
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Errorf("DeviceAuthorization() = %v, want %v", err, tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantText) {
				t.Errorf("error %q does not contain %q", err, tc.wantText)
			}
			if !strings.Contains(err.Error(), `"device"`) {
				t.Errorf("error %q does not mention client name", err)
			}
		})
	}
}

func TestDeviceAuthorizationUnknownClient(t *testing.T) {
	clients, err := New(context.Background(), &Section{})
	if err != nil {
		t.Fatalf("New(empty section): %v", err)
	}

	_, err = clients.DeviceAuthorization(context.Background(), "missing")
	if !errors.Is(err, ErrUnknownClient) {
		t.Fatalf("DeviceAuthorization(missing) = %v, want ErrUnknownClient", err)
	}
	if !strings.Contains(err.Error(), `"missing"`) {
		t.Errorf("error %q does not mention client name", err)
	}
}

func TestWaitForTokenPollsUntilApproved(t *testing.T) {
	srv := newDeviceServer(t)
	srv.setTokenReplies(
		map[string]any{"error": "authorization_pending"},
		map[string]any{"error": "authorization_pending"},
		map[string]any{"access_token": "device-token", "token_type": "Bearer", "expires_in": 3600},
	)
	clients := newDeviceClients(t, srv, nil)

	ctx := context.Background()
	dc, err := clients.DeviceAuthorization(ctx, "device")
	if err != nil {
		t.Fatalf("DeviceAuthorization: %v", err)
	}
	if dc.Interval != 15*time.Millisecond {
		t.Fatalf("Interval = %v, want 15ms", dc.Interval)
	}

	start := time.Now()
	tok, err := clients.WaitForToken(ctx, "device", dc)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("WaitForToken: %v", err)
	}

	if got, want := tok.AccessToken, "device-token"; got != want {
		t.Errorf("AccessToken = %q, want %q", got, want)
	}
	if got, want := tok.TokenType, "Bearer"; got != want {
		t.Errorf("TokenType = %q, want %q", got, want)
	}
	if tok.Expiry.IsZero() {
		t.Error("Expiry is zero, want expires_in applied")
	} else if remaining := time.Until(tok.Expiry); remaining < 59*time.Minute || remaining > 61*time.Minute {
		t.Errorf("token lifetime = %v, want about 1h", remaining)
	}

	// Два ответа authorization_pending: опрос повторяется, а не сдаётся.
	if got := srv.tokenRequests(); got != 3 {
		t.Errorf("token requests = %d, want 3", got)
	}
	if elapsed < 3*dc.Interval {
		t.Errorf("polling took %v, want >= %v (interval must be respected)", elapsed, 3*dc.Interval)
	}
	if got := srv.discoveryRequests(); got != 1 {
		t.Errorf("discovery requests = %d, want 1", got)
	}

	for i, req := range srv.tokenFormsSnapshot() {
		if got, want := req.form.Get("grant_type"), "urn:ietf:params:oauth:grant-type:device_code"; got != want {
			t.Errorf("request #%d grant_type = %q, want %q", i+1, got, want)
		}
		if got := req.form.Get("device_code"); got != dc.DeviceCode {
			t.Errorf("request #%d device_code = %q, want %q", i+1, got, dc.DeviceCode)
		}
		if got := req.form.Get("client_id"); got != srv.clientID {
			t.Errorf("request #%d client_id = %q, want %q", i+1, got, srv.clientID)
		}
		if req.user != srv.clientID || req.pass != srv.clientSecret {
			t.Errorf("request #%d basic auth = %q:%q, want %q:%q",
				i+1, req.user, req.pass, srv.clientID, srv.clientSecret)
		}
	}
}

func TestWaitForTokenSlowDown(t *testing.T) {
	srv := newDeviceServer(t)
	srv.setTokenReplies(map[string]any{"error": "slow_down"})
	clients := newDeviceClients(t, srv, nil)

	dc := &DeviceCode{
		DeviceCode: "device-code-1",
		Interval:   10 * time.Millisecond,
		ExpiresIn:  300 * time.Millisecond,
	}
	start := time.Now()
	_, err := clients.WaitForToken(context.Background(), "device", dc)
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("WaitForToken() = nil error, want deadline error")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("WaitForToken() = %v, want context.DeadlineExceeded", err)
	}
	// slow_down добавляет 5s: второй запрос не должен успеть до дедлайна.
	if got := srv.tokenRequests(); got != 1 {
		t.Errorf("token requests = %d, want 1: polling after slow_down must back off by 5s", got)
	}
	if elapsed < 250*time.Millisecond {
		t.Errorf("WaitForToken returned after %v, want about the 300ms deadline", elapsed)
	}
}

func TestWaitForTokenTerminalErrors(t *testing.T) {
	tests := []struct {
		name string
		code string
	}{
		{name: "access denied", code: "access_denied"},
		{name: "expired token", code: "expired_token"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := newDeviceServer(t)
			srv.setTokenReplies(map[string]any{
				"error":             tc.code,
				"error_description": "device flow failed",
			})
			clients := newDeviceClients(t, srv, nil)

			dc := &DeviceCode{DeviceCode: "device-code-1", Interval: 10 * time.Millisecond, ExpiresIn: time.Minute}
			_, err := clients.WaitForToken(context.Background(), "device", dc)
			if err == nil {
				t.Fatal("WaitForToken() = nil error, want terminal error")
			}
			if !strings.Contains(err.Error(), tc.code) {
				t.Errorf("error %q does not contain %q", err, tc.code)
			}
			if !strings.Contains(err.Error(), `"device"`) {
				t.Errorf("error %q does not mention client name", err)
			}
			if got := srv.tokenRequests(); got != 1 {
				t.Errorf("token requests = %d, want 1 (terminal error stops polling)", got)
			}
		})
	}
}

func TestWaitForTokenDeviceCodeExpires(t *testing.T) {
	srv := newDeviceServer(t)
	srv.setTokenReplies(map[string]any{"error": "authorization_pending"})
	clients := newDeviceClients(t, srv, nil)

	dc := &DeviceCode{
		DeviceCode: "device-code-1",
		Interval:   10 * time.Millisecond,
		ExpiresIn:  100 * time.Millisecond,
	}
	start := time.Now()
	_, err := clients.WaitForToken(context.Background(), "device", dc)
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("WaitForToken() = nil error, want deadline error")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("WaitForToken() = %v, want context.DeadlineExceeded", err)
	}
	if got := srv.tokenRequests(); got < 2 {
		t.Errorf("token requests = %d, want several polls before the deadline", got)
	}
	if elapsed < 90*time.Millisecond {
		t.Errorf("WaitForToken returned after %v, want about the 100ms device code lifetime", elapsed)
	}
}

func TestWaitForTokenContextCanceled(t *testing.T) {
	srv := newDeviceServer(t)
	srv.setTokenReplies(map[string]any{"error": "authorization_pending"})
	clients := newDeviceClients(t, srv, nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	timer := time.AfterFunc(50*time.Millisecond, cancel)
	defer timer.Stop()

	dc := &DeviceCode{DeviceCode: "device-code-1", Interval: 10 * time.Millisecond, ExpiresIn: time.Minute}
	start := time.Now()
	_, err := clients.WaitForToken(ctx, "device", dc)
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("WaitForToken() = nil error, want context cancellation")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("WaitForToken() = %v, want context.Canceled", err)
	}
	if elapsed > 2*time.Second {
		t.Errorf("WaitForToken returned after %v, want prompt cancellation", elapsed)
	}
}

func TestWaitForTokenErrors(t *testing.T) {
	t.Run("unknown client", func(t *testing.T) {
		clients, err := New(context.Background(), &Section{})
		if err != nil {
			t.Fatalf("New(empty section): %v", err)
		}
		_, err = clients.WaitForToken(context.Background(), "missing", &DeviceCode{DeviceCode: "device-code-1"})
		if !errors.Is(err, ErrUnknownClient) {
			t.Fatalf("WaitForToken(missing) = %v, want ErrUnknownClient", err)
		}
	})

	t.Run("nil device code", func(t *testing.T) {
		srv := newDeviceServer(t)
		clients := newDeviceClients(t, srv, nil)

		_, err := clients.WaitForToken(context.Background(), "device", nil)
		if !errors.Is(err, ErrNoDeviceCode) {
			t.Fatalf("WaitForToken(nil) = %v, want ErrNoDeviceCode", err)
		}
		if got := srv.tokenRequests(); got != 0 {
			t.Errorf("token requests = %d, want 0", got)
		}
	})

	t.Run("empty device code", func(t *testing.T) {
		srv := newDeviceServer(t)
		clients := newDeviceClients(t, srv, nil)

		_, err := clients.WaitForToken(context.Background(), "device", &DeviceCode{})
		if !errors.Is(err, ErrNoDeviceCode) {
			t.Fatalf("WaitForToken(empty) = %v, want ErrNoDeviceCode", err)
		}
	})

	t.Run("token endpoint failure", func(t *testing.T) {
		srv := newDeviceServer(t)
		srv.tokenStatus = http.StatusInternalServerError
		clients := newDeviceClients(t, srv, nil)

		dc := &DeviceCode{DeviceCode: "device-code-1", Interval: 10 * time.Millisecond, ExpiresIn: time.Minute}
		_, err := clients.WaitForToken(context.Background(), "device", dc)
		if err == nil {
			t.Fatal("WaitForToken() = nil error, want token endpoint error")
		}
		if !strings.Contains(err.Error(), `"device"`) {
			t.Errorf("error %q does not mention client name", err)
		}
	})

	t.Run("malformed response", func(t *testing.T) {
		srv := newDeviceServer(t)
		srv.tokenBody = `{"access_token":`
		clients := newDeviceClients(t, srv, nil)

		dc := &DeviceCode{DeviceCode: "device-code-1", Interval: 10 * time.Millisecond, ExpiresIn: time.Minute}
		_, err := clients.WaitForToken(context.Background(), "device", dc)
		if err == nil {
			t.Fatal("WaitForToken() = nil error, want decode error")
		}
		if !strings.Contains(err.Error(), "decode token response") {
			t.Errorf("error %q does not mention decoding", err)
		}
	})

	t.Run("no access token", func(t *testing.T) {
		srv := newDeviceServer(t)
		srv.tokenBody = `{"token_type":"Bearer","expires_in":3600}`
		clients := newDeviceClients(t, srv, nil)

		dc := &DeviceCode{DeviceCode: "device-code-1", Interval: 10 * time.Millisecond, ExpiresIn: time.Minute}
		_, err := clients.WaitForToken(context.Background(), "device", dc)
		if err == nil {
			t.Fatal("WaitForToken() = nil error, want missing access_token error")
		}
		if !strings.Contains(err.Error(), "access_token") {
			t.Errorf("error %q does not mention access_token", err)
		}
	})

	t.Run("unexpected oauth error", func(t *testing.T) {
		srv := newDeviceServer(t)
		srv.setTokenReplies(map[string]any{"error": "invalid_grant"})
		clients := newDeviceClients(t, srv, nil)

		dc := &DeviceCode{DeviceCode: "device-code-1", Interval: 10 * time.Millisecond, ExpiresIn: time.Minute}
		_, err := clients.WaitForToken(context.Background(), "device", dc)
		if err == nil {
			t.Fatal("WaitForToken() = nil error, want oauth error")
		}
		if !strings.Contains(err.Error(), "invalid_grant") {
			t.Errorf("error %q does not contain error code", err)
		}
		if got := srv.tokenRequests(); got != 1 {
			t.Errorf("token requests = %d, want 1", got)
		}
	})
}

// TestWaitForTokenZeroValues проверяет, что нулевые Interval/ExpiresIn не
// приводят к панике и отмена контекста по-прежнему работает.
func TestWaitForTokenZeroValues(t *testing.T) {
	srv := newDeviceServer(t)
	srv.setTokenReplies(map[string]any{"error": "authorization_pending"})
	clients := newDeviceClients(t, srv, nil)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := clients.WaitForToken(ctx, "device", &DeviceCode{DeviceCode: "device-code-1"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("WaitForToken() = %v, want context.Canceled", err)
	}
}
