package log_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/baibeicha/flecta/log"
)

func newBuffered(t *testing.T, cfg log.LogSection, level slog.Level, mods map[string]slog.Level) (*slog.Logger, *bytes.Buffer) {
	t.Helper()
	var buf bytes.Buffer
	h, err := log.NewHandler(&buf, cfg, level, mods)
	if err != nil {
		t.Fatalf("handler: %v", err)
	}
	return slog.New(h), &buf
}

func TestTemplateAndAttrs(t *testing.T) {
	cfg := log.LogSection{Template: "{level} {module}{msg}{attrs}"}
	l, buf := newBuffered(t, cfg, slog.LevelInfo, nil)

	log.Module(l, "http").Info("started", "addr", ":8080", "n", 3)

	out := buf.String()
	for _, want := range []string{"INFO", "http: ", "started", "addr=:8080", "n=3"} {
		if !strings.Contains(out, want) {
			t.Fatalf("output %q missing %q", out, want)
		}
	}
}

func TestDefaultTemplateHasTime(t *testing.T) {
	cfg := log.LogSection{}
	l, buf := newBuffered(t, cfg, slog.LevelInfo, nil)
	l.Info("hello")

	out := buf.String()
	if !strings.Contains(out, "hello") {
		t.Fatalf("msg missing: %q", out)
	}
	// 15:04:05.000 — 12 символов времени в начале
	if len(out) < 12 || out[2] != ':' {
		t.Fatalf("time prefix missing: %q", out)
	}
}

func TestColorEnabled(t *testing.T) {
	yes := true
	cfg := log.LogSection{Template: "{level} {msg}", Color: &yes}
	l, buf := newBuffered(t, cfg, slog.LevelInfo, nil)

	l.Warn("careful")
	if !strings.Contains(buf.String(), "\x1b[") {
		t.Fatalf("no ANSI: %q", buf.String())
	}

	no := false
	cfg.Color = &no
	l2, buf2 := newBuffered(t, cfg, slog.LevelInfo, nil)
	l2.Warn("careful")
	if strings.Contains(buf2.String(), "\x1b[") {
		t.Fatalf("unexpected ANSI: %q", buf2.String())
	}
}

func TestModuleLevels(t *testing.T) {
	cfg := log.LogSection{Template: "{module}{msg}"}
	mods := map[string]slog.Level{"quiet": slog.LevelError}
	l, buf := newBuffered(t, cfg, slog.LevelInfo, mods)

	log.Module(l, "quiet").Info("dropped")
	log.Module(l, "quiet").Error("kept")
	log.Module(l, "loud").Info("kept-loud")

	out := buf.String()
	if strings.Contains(out, "dropped") {
		t.Fatalf("module level ignored: %q", out)
	}
	if !strings.Contains(out, "kept") || !strings.Contains(out, "kept-loud") {
		t.Fatalf("allowed messages missing: %q", out)
	}
}

func TestRequestIDFromContext(t *testing.T) {
	cfg := log.LogSection{Template: "{msg}{attrs}"}
	l, buf := newBuffered(t, cfg, slog.LevelInfo, nil)

	ctx := log.WithID(context.Background(), "req-42")
	l.InfoContext(ctx, "handled")

	if !strings.Contains(buf.String(), "request_id=req-42") {
		t.Fatalf("request id missing: %q", buf.String())
	}
	if got := log.ID(ctx); got != "req-42" {
		t.Fatalf("ID: %q", got)
	}
}

func TestJSONFormat(t *testing.T) {
	var buf bytes.Buffer
	cfg := log.LogSection{Format: "json", Level: "info"}
	l, err := log.NewWithWriter(&buf, cfg)
	if err != nil {
		t.Fatalf("logger: %v", err)
	}

	log.Module(l, "http").Info("started", "addr", ":8080")

	var m map[string]any
	if err := json.Unmarshal(buf.Bytes(), &m); err != nil {
		t.Fatalf("not json: %v (%q)", err, buf.String())
	}
	if m["msg"] != "started" || m["module"] != "http" || m["addr"] != ":8080" {
		t.Fatalf("json fields: %v", m)
	}
}

func TestJSONModuleLevels(t *testing.T) {
	var buf bytes.Buffer
	cfg := log.LogSection{Format: "json", Level: "info", Modules: map[string]string{"quiet": "error"}}
	l, err := log.NewWithWriter(&buf, cfg)
	if err != nil {
		t.Fatalf("logger: %v", err)
	}

	log.Module(l, "quiet").Info("dropped")
	if buf.Len() != 0 {
		t.Fatalf("module filter ignored: %q", buf.String())
	}
	log.Module(l, "quiet").Error("kept")
	if !strings.Contains(buf.String(), "kept") {
		t.Fatalf("error message lost: %q", buf.String())
	}
}

func TestRotation(t *testing.T) {
	dir := t.TempDir()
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
	defer func() {
		if closer != nil {
			_ = closer.Close()
		}
	}()

	line := strings.Repeat("x", 1024)
	for i := 0; i < 2100; i++ {
		l.Info(line)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	hasCurrent, hasBackup := false, false
	for _, e := range entries {
		if e.Name() == "app.log" {
			hasCurrent = true
		}
		if strings.HasPrefix(e.Name(), "app.log.1") {
			hasBackup = true
		}
	}
	if !hasCurrent || !hasBackup {
		t.Fatalf("rotation not performed: %v", entries)
	}
}

func TestLevelParsing(t *testing.T) {
	if _, err := log.NewHandler(&bytes.Buffer{}, log.LogSection{}, slog.LevelInfo, nil); err != nil {
		t.Fatalf("handler: %v", err)
	}
	if _, err := log.NewWithWriter(&bytes.Buffer{}, log.LogSection{Level: "nope"}); err == nil {
		t.Fatal("want level error")
	}
}
