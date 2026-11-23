package client_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/baibeicha/flecta/auth/oidc/client"
	"github.com/baibeicha/flecta/auth/oidc/dpop"
	"github.com/baibeicha/flecta/config"
)

// fakeDPoPServer проверяет DPoP-proof на device и token endpoint'ах.
type fakeDPoPServer struct {
	srv      *httptest.Server
	verifier *dpop.Verifier

	mu      sync.Mutex
	sawDPoP []bool
}

func (f *fakeDPoPServer) record(r *http.Request) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	present := r.Header.Get("DPoP") != ""
	f.sawDPoP = append(f.sawDPoP, present)
	return present
}

func (f *fakeDPoPServer) verify(t *testing.T, r *http.Request) {
	t.Helper()
	proof := r.Header.Get("DPoP")
	if proof == "" {
		return
	}
	absolute := f.srv.URL + r.URL.Path
	if _, err := f.verifier.Verify(r.Method, absolute, proof); err != nil {
		t.Errorf("invalid dpop proof for %s: %v", absolute, err)
	}
}

func (f *fakeDPoPServer) writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	data, _ := json.Marshal(v)
	_, _ = w.Write(data)
}

func newFakeDPoPServer(t *testing.T) *fakeDPoPServer {
	t.Helper()
	f := &fakeDPoPServer{verifier: dpop.NewVerifier()}

	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		f.writeJSON(w, map[string]any{
			"issuer":                        f.srv.URL,
			"token_endpoint":                f.srv.URL + "/token",
			"device_authorization_endpoint": f.srv.URL + "/device",
		})
	})
	mux.HandleFunc("/device", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		f.record(r)
		f.verify(t, r)
		f.writeJSON(w, map[string]any{
			"device_code":               "device-code-1",
			"user_code":                 "USER-1",
			"verification_uri":          f.srv.URL + "/verify",
			"verification_uri_complete": f.srv.URL + "/verify?code=USER-1",
			"expires_in":                300,
			"interval":                  0.02,
		})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		f.record(r)
		f.verify(t, r)
		switch r.Form.Get("grant_type") {
		case "urn:ietf:params:oauth:grant-type:device_code", "urn:ietf:params:oauth:grant-type:token-exchange":
			f.writeJSON(w, map[string]any{
				"access_token": "token-" + r.Form.Get("grant_type"),
				"token_type":   "DPoP",
				"expires_in":   3600,
			})
		default:
			http.Error(w, "bad grant", http.StatusBadRequest)
		}
	})

	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func newDPoPClients(t *testing.T, issuer string, key *dpop.Key) *client.Clients {
	t.Helper()
	cfg := &client.Section{Clients: map[string]client.Config{
		"cli": {
			Issuer:       issuer,
			ClientID:     "client",
			ClientSecret: config.Secret("secret"),
			Scopes:       []string{"openid"},
		},
	}}
	var (
		cl  *client.Clients
		err error
	)
	if key != nil {
		cl, err = client.New(context.Background(), cfg, client.WithDPoP(key))
	} else {
		cl, err = client.New(context.Background(), cfg)
	}
	if err != nil {
		t.Fatal(err)
	}
	return cl
}

func TestDPoPDeviceFlow(t *testing.T) {
	f := newFakeDPoPServer(t)
	key, err := dpop.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	cl := newDPoPClients(t, f.srv.URL, key)

	dc, err := cl.DeviceAuthorization(context.Background(), "cli")
	if err != nil {
		t.Fatalf("device authorization: %v", err)
	}
	if dc.DeviceCode != "device-code-1" || dc.UserCode != "USER-1" {
		t.Fatalf("device code: %+v", dc)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tok, err := cl.WaitForToken(ctx, "cli", dc)
	if err != nil {
		t.Fatalf("wait for token: %v", err)
	}
	if tok.AccessToken == "" {
		t.Fatal("empty access token")
	}
}

func TestDPoPTokenExchange(t *testing.T) {
	f := newFakeDPoPServer(t)
	key, err := dpop.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	cl := newDPoPClients(t, f.srv.URL, key)

	tok, err := cl.Exchange(context.Background(), "cli", client.TokenExchange{
		SubjectToken: "subject-token",
		Audience:     "api",
	})
	if err != nil {
		t.Fatalf("exchange: %v", err)
	}
	if tok.AccessToken == "" {
		t.Fatal("empty access token")
	}
}

func TestDPoPDisabledForDeviceFlow(t *testing.T) {
	f := newFakeDPoPServer(t)
	cl := newDPoPClients(t, f.srv.URL, nil)

	if _, err := cl.DeviceAuthorization(context.Background(), "cli"); err != nil {
		t.Fatalf("device authorization: %v", err)
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sawDPoP) == 0 || f.sawDPoP[0] {
		t.Fatalf("dpop must be absent without WithDPoP: %v", f.sawDPoP)
	}
}
