package auth_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/auth"
	"github.com/baibeicha/flecta/web"
)

type adminController struct{}

func (adminController) Routes(r *web.Router) {
	r.GET("/admin", func(context.Context) (map[string]string, error) {
		return map[string]string{"ok": "1"}, nil
	}, web.HasRole("admin"))
}

func TestEndToEnd(t *testing.T) {
	web.Enable()
	auth.Enable(auth.WithAuthenticator(func(_ context.Context, c auth.Credentials) (*auth.Principal, error) {
		if c.Username == "alice" && c.Password == "wonder" {
			return auth.NewPrincipal("alice").WithRoles("admin"), nil
		}
		return nil, errors.New("bad credentials")
	}))

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	cfg := `{"flecta":{"http":{"addr":"127.0.0.1:0"},"log":{"level":"error"},"auth":{"mode":"stateless","alg":"HS256","secret":"0123456789abcdef0123456789abcdef","issuer":"e2e"}}}`
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	app := flecta.New(
		flecta.WithConfig(cfgPath),
		flecta.Of(func() *adminController { return &adminController{} }),
	)
	ctx := context.Background()
	if err := app.Build(ctx); err != nil {
		t.Fatalf("build: %v", err)
	}
	defer func() { _ = app.Close(ctx) }()

	srv, err := app.Container().Resolve[*web.Server]()
	if err != nil {
		t.Fatalf("server: %v", err)
	}
	addr := srv.Addr()
	if addr == "" {
		t.Fatal("server did not start")
	}

	base := "http://" + addr
	resp, err := http.Get(base + "/admin")
	if err != nil {
		t.Fatalf("get admin: %v", err)
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous admin: %d", resp.StatusCode)
	}

	loginBody := `{"username":"alice","password":"wonder"}`
	loginResp, err := http.Post(base+"/auth/login", "application/json", strings.NewReader(loginBody))
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	raw, _ := io.ReadAll(loginResp.Body)
	_ = loginResp.Body.Close()
	if loginResp.StatusCode != 200 {
		t.Fatalf("login: %d %s", loginResp.StatusCode, raw)
	}
	var tok struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(raw, &tok); err != nil || tok.Token == "" {
		t.Fatalf("token: %s (%v)", raw, err)
	}

	req, _ := http.NewRequest(http.MethodGet, base+"/admin", nil)
	req.Header.Set("Authorization", "Bearer "+tok.Token)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("admin with token: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"ok":"1"`) {
		t.Fatalf("admin: %d %s", resp.StatusCode, body)
	}

	req, _ = http.NewRequest(http.MethodGet, base+"/auth/me", nil)
	req.Header.Set("Authorization", "Bearer "+tok.Token)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("me: %v", err)
	}
	body, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(body), "alice") {
		t.Fatalf("me: %d %s", resp.StatusCode, body)
	}
}
