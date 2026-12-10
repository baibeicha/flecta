package config_test

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/baibeicha/flecta/config"
)

// SecuritySection — секция для проверки маскировки по имени ключа.
type SecuritySection struct {
	URL      string            `json:"url"`
	URI      string            `json:"uri"`
	DSN      string            `json:"dsn"`
	Password string            `json:"password"`
	Token    string            `json:"token"`
	APIKey   string            `json:"api_key"`
	Headers  map[string]string `json:"headers"`
	Host     string            `json:"host"`
}

func loadSecurity(t *testing.T, body string) *config.Loader {
	t.Helper()
	dir := t.TempDir()
	base := write(t, dir, "config.json", body)
	l := config.New(config.WithFile(base))
	reg(t, l, "flecta.sec", reflect.TypeFor[SecuritySection]())
	must(t, l.Load(context.Background()))
	return l
}

// TestDumpMasksSensitiveNames проверяет S-04: Dump маскирует поля по имени
// ключа (dsn, url, uri, password, secret, token, api_key) и учётные заголовки.
func TestDumpMasksSensitiveNames(t *testing.T) {
	l := loadSecurity(t, `{"flecta":{"sec":{
		"url":"https://user:pw@example.com/x?token=abc",
		"uri":"amqp://user:pw@broker:5672/",
		"dsn":"postgres://user:pw@db/app?sslmode=disable",
		"password":"hunter2",
		"token":"tok-abc",
		"api_key":"key-123",
		"headers":{"Authorization":"Bearer zzz","X-Api-Key":"key-456","Accept":"application/json"},
		"host":"db.internal"
	}}}`)

	var buf bytes.Buffer
	must(t, l.Dump(&buf))
	out := buf.String()

	for _, leaked := range []string{
		"user:pw", "hunter2", "tok-abc", "key-123", "Bearer zzz", "key-456",
		"sslmode=disable", "amqp://", "postgres://",
	} {
		if strings.Contains(out, leaked) {
			t.Fatalf("dump leaks %q:\n%s", leaked, out)
		}
	}
	for _, want := range []string{"[REDACTED]", `"host": "db.internal"`, `"Accept": "application/json"`} {
		if !strings.Contains(out, want) {
			t.Fatalf("dump has no %q:\n%s", want, out)
		}
	}
	// Каждое секретное поле получило маску: 6 полей + 2 заголовка.
	if got := strings.Count(out, "[REDACTED]"); got != 8 {
		t.Fatalf("redacted values = %d, want 8:\n%s", got, out)
	}
}

// TestPropsDumpMasksSensitiveNames проверяет ту же эвристику для Props.Dump,
// собранного из произвольного дерева.
func TestPropsDumpMasksSensitiveNames(t *testing.T) {
	p := config.NewProps(map[string]any{
		"flecta": map[string]any{
			"broker": map[string]any{
				"url":      "amqp://guest:guest@localhost:5672/",
				"password": "hunter2",
				"headers": map[string]any{
					"Authorization": "Bearer zzz",
					"Accept":        "application/json",
				},
			},
		},
	})

	var buf bytes.Buffer
	must(t, p.Dump(&buf))
	out := buf.String()
	for _, leaked := range []string{"guest:guest", "hunter2", "Bearer zzz", "amqp://"} {
		if strings.Contains(out, leaked) {
			t.Fatalf("props dump leaks %q:\n%s", leaked, out)
		}
	}
	if !strings.Contains(out, "[REDACTED]") || !strings.Contains(out, `"Accept": "application/json"`) {
		t.Fatalf("props dump mask is incomplete:\n%s", out)
	}
}

// TestWriteExampleKeepsReadable проверяет, что шаблон конфига не маскирует
// поля по имени: пример должен показывать структуру, а не набор [REDACTED].
func TestWriteExampleKeepsReadable(t *testing.T) {
	l := loadSecurity(t, `{"flecta":{"sec":{}}}`)
	var buf bytes.Buffer
	must(t, l.WriteExample(&buf))
	out := buf.String()
	if !strings.Contains(out, `"url"`) || !strings.Contains(out, `"headers"`) {
		t.Fatalf("example lost structure:\n%s", out)
	}
}

// TestProfileValidation проверяет S-05: FLECTA_PROFILE и WithProfile
// принимают только ^[A-Za-z0-9_-]+$.
func TestProfileValidation(t *testing.T) {
	dir := t.TempDir()
	base := write(t, dir, "config.json", `{"flecta":{"http":{"addr":":8080"}}}`)

	cases := []struct {
		name    string
		profile string
		env     string
	}{
		{name: "option traversal", profile: "../evil"},
		{name: "option slash", profile: "dev/prod"},
		{name: "option space", profile: "dev prod"},
		{name: "option empty after trim", profile: "   "},
		{name: "env traversal", env: "../../etc/passwd"},
		{name: "env backslash", env: `..\evil`},
		{name: "env dot dot", env: ".."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("FLECTA_PROFILE", tc.env)
			opts := []config.Option{config.WithFile(base)}
			if tc.profile != "" {
				opts = append(opts, config.WithProfile(tc.profile))
			}
			l := config.New(opts...)
			reg(t, l, "flecta.http", reflect.TypeFor[HTTPSection]())
			err := l.Load(context.Background())
			if tc.profile == "   " && tc.env == "" {
				// Пустые имена после TrimSpace просто игнорируются.
				if err != nil {
					t.Fatalf("blank profile must be ignored: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "invalid profile") {
				t.Fatalf("Load() error = %v, want invalid profile", err)
			}
		})
	}
}

// TestProfileFromEnvAndLoggedFiles проверяет валидный профиль из env и запись
// итоговых файлов конфига в лог.
func TestProfileFromEnvAndLoggedFiles(t *testing.T) {
	dir := t.TempDir()
	base := write(t, dir, "config.json", `{"flecta":{"http":{"addr":":8080"}}}`)
	write(t, dir, "config.dev.json", `{"flecta":{"http":{"addr":":9090"}}}`)
	t.Setenv("FLECTA_PROFILE", "dev")

	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	l := config.New(config.WithFile(base), config.WithLogger(logger))
	reg(t, l, "flecta.http", reflect.TypeFor[HTTPSection]())
	must(t, l.Load(context.Background()))

	v, _ := l.Value(reflect.TypeFor[HTTPSection]())
	if v.(*HTTPSection).Addr != ":9090" {
		t.Fatalf("profile from env not applied: %q", v.(*HTTPSection).Addr)
	}

	out := logs.String()
	if !strings.Contains(out, "config: loaded files") {
		t.Fatalf("config file list is not logged:\n%s", out)
	}
	for _, want := range []string{"config.json", "config.dev.json", "dev"} {
		if !strings.Contains(out, want) {
			t.Fatalf("log has no %q:\n%s", want, out)
		}
	}
}

func TestRedactHelpers(t *testing.T) {
	if !config.IsSecretHeader("Authorization") || !config.IsSecretHeader("X-API-Key") {
		t.Fatal("expected Authorization and X-API-Key to be detected as secret headers")
	}
	if config.IsSecretHeader("Content-Type") {
		t.Fatal("Content-Type must not be flagged as secret header")
	}

	hdr := http.Header{
		"Authorization": []string{"Bearer super-secret-123"},
		"X-Custom-Note": []string{"prefix super-secret-123 suffix"},
		"Content-Type":  []string{"application/json"},
	}
	redacted := config.RedactHeaders(hdr, "super-secret-123")
	if got := redacted.Get("Authorization"); got != config.RedactedValue {
		t.Fatalf("Authorization = %q, want %q", got, config.RedactedValue)
	}
	if got := redacted.Get("X-Custom-Note"); got != "prefix "+config.RedactedValue+" suffix" {
		t.Fatalf("X-Custom-Note = %q", got)
	}
	if got := redacted.Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q", got)
	}
	if hdr.Get("Authorization") != "Bearer super-secret-123" {
		t.Fatal("original headers must not be mutated")
	}
}
