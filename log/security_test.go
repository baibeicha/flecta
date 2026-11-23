package log_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/baibeicha/flecta/log"
)

// TestSecretValuesRedactedText проверяет S-03: значения секретных ключей не
// попадают в текстовый лог, а url/uri редактируют userinfo.
func TestSecretValuesRedactedText(t *testing.T) {
	cfg := log.LogSection{Template: "{msg}{attrs}"}
	l, buf := newBuffered(t, cfg, slog.LevelInfo, nil)

	l.Info("request",
		"password", "hunter2",
		"passwd", "hunter3",
		"secret", "s3cr3t",
		"token", "tok-abc",
		"api_key", "key-123",
		"apikey", "key-456",
		"authorization", "Bearer eyJhbGciOi",
		"cookie", "sid=deadbeef",
		"dsn", "postgres://user:pw@db/app",
		"url", "https://user:pw@example.com/path?x=1",
		"username", "alice",
		"request_id", "rid-1",
		slog.Group("db", "password", "group-pw", "host", "db.internal"),
	)

	out := buf.String()
	for _, leaked := range []string{
		"hunter2", "hunter3", "s3cr3t", "tok-abc", "key-123", "key-456",
		"eyJhbGciOi", "deadbeef", "user:pw", "group-pw",
	} {
		if strings.Contains(out, leaked) {
			t.Fatalf("log leaks %q:\n%s", leaked, out)
		}
	}
	for _, want := range []string{
		"password=[REDACTED]",
		"api_key=[REDACTED]",
		"db=password=[REDACTED]",
		"username=alice",
		"request_id=rid-1",
		"https://[REDACTED]@example.com/path?x=1",
		"host=db.internal",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("output has no %q:\n%s", want, out)
		}
	}
}

// TestSecretValuesRedactedJSON проверяет редакцию в JSON-handler'е.
func TestSecretValuesRedactedJSON(t *testing.T) {
	var buf bytes.Buffer
	cfg := log.LogSection{Format: "json", Level: "info"}
	l, err := log.NewWithWriter(&buf, cfg)
	if err != nil {
		t.Fatalf("logger: %v", err)
	}

	l.Info("login",
		"user", "alice",
		"password", "hunter2",
		"token", "tok-abc",
		"url", "postgres://u:p@db/app",
		slog.Group("db", "password", "group-pw", "host", "db.internal"),
	)

	out := buf.String()
	for _, leaked := range []string{"hunter2", "tok-abc", "u:p@", "group-pw"} {
		if strings.Contains(out, leaked) {
			t.Fatalf("json log leaks %q: %s", leaked, out)
		}
	}
	var m map[string]any
	if err := json.Unmarshal(buf.Bytes(), &m); err != nil {
		t.Fatalf("not json: %v (%q)", err, out)
	}
	if m["password"] != "[REDACTED]" || m["token"] != "[REDACTED]" {
		t.Fatalf("json values are not redacted: %v", m)
	}
	if m["user"] != "alice" {
		t.Fatalf("non-secret value changed: %v", m)
	}
	if m["url"] != "postgres://[REDACTED]@db/app" {
		t.Fatalf("url userinfo is not redacted: %v", m["url"])
	}
	group, ok := m["db"].(map[string]any)
	if !ok || group["password"] != "[REDACTED]" || group["host"] != "db.internal" {
		t.Fatalf("group is not redacted: %v", m["db"])
	}
}

// TestRotationPermissions проверяет S-01: 0600 для файла и бэкапов, 0700 для
// каталога. На Windows POSIX-права не выражаются, поэтому проверка
// пропускается.
func TestRotationPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX file modes are not supported on Windows")
	}

	dir := filepath.Join(t.TempDir(), "logs")
	path := filepath.Join(dir, "app.log")
	cfg := log.LogSection{
		Level:  "debug",
		Stdout: false,
		File: &log.FileSection{
			Path:       path,
			MaxSizeMB:  1,
			MaxBackups: 2,
			Compress:   true,
		},
	}
	l, closer, err := log.New(cfg)
	if err != nil {
		t.Fatalf("logger: %v", err)
	}
	defer func() { _ = closer.Close() }()

	line := strings.Repeat("x", 1024)
	for i := 0; i < 2100; i++ {
		l.Info(line)
	}

	assertMode(t, dir, 0o700)
	assertMode(t, path, 0o600)

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var backups int
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "app.log.1") {
			backups++
			assertMode(t, filepath.Join(dir, e.Name()), 0o600)
		}
	}
	if backups == 0 {
		t.Fatalf("no compressed backups: %v", entries)
	}
}

func assertMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if got := fi.Mode().Perm(); got != want {
		t.Fatalf("%s mode = %#o, want %#o", path, got, want)
	}
}

// TestExistingLogFileTightened проверяет, что файл, созданный ранее с 0644,
// получает 0600 при следующем открытии.
func TestExistingLogFileTightened(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX file modes are not supported on Windows")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "old.log")
	if err := os.WriteFile(path, []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := log.LogSection{Stdout: false, File: &log.FileSection{Path: path}}
	_, closer, err := log.New(cfg)
	if err != nil {
		t.Fatalf("log.New: %v", err)
	}
	defer func() { _ = closer.Close() }()
	assertMode(t, path, 0o600)
}
