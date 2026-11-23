package oidc_test

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	jsonv2 "encoding/json/v2"

	"github.com/baibeicha/flecta/auth/oidc"
	"github.com/baibeicha/flecta/auth/oidc/dpop"
)

// TestDebugDPoP — временная диагностика (будет удалён).
func TestDebugDPoP(t *testing.T) {
	f := newFakeProvider(t)
	app, base := buildApp(t, rsConfig(f.srv.URL, `,"dpop":true`))
	_ = base

	key, err := dpop.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	token := f.dpopToken(t, "api", key.Thumbprint())

	const htu = "https://api.example.test/admin"
	proof, err := key.Proof(context.Background(), http.MethodGet, htu, token)
	if err != nil {
		t.Fatal(err)
	}

	v := dpop.NewVerifier()
	if _, err := v.VerifyWithToken("GET", htu, proof, token); err != nil {
		t.Fatalf("standalone verify: %v", err)
	}

	req, _ := http.NewRequest(http.MethodGet, base+"/admin", nil)
	req.Header.Set("Authorization", "DPoP "+token)
	req.Header.Set("DPoP", proof)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	t.Logf("server: %d %s", resp.StatusCode, body)

	cfg, err := app.Container().Resolve[*oidc.Section]()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("section: public_url=%q dpop=%v client_id=%q", cfg.PublicURL, cfg.DPoP, cfg.ClientID)

	parts := strings.Split(token, ".")
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	var claims map[string]any
	if err := jsonv2.Unmarshal(payload, &claims); err != nil {
		t.Fatalf("unmarshal: %v (%s)", err, string(payload))
	}
	t.Logf("claims: %v", claims)
	if err := dpop.NewVerifier().VerifyAccessTokenBinding(key.Thumbprint(), claims); err != nil {
		t.Fatalf("binding: %v", err)
	}
	_ = time.Now
}
