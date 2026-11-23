package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestGeneratedConfigIsPrivate проверяет S-06: скаффолд создаёт config.yaml с
// правами 0600, предупреждает о секретах и копирует файл в образ с теми же
// правами.
func TestGeneratedConfigIsPrivate(t *testing.T) {
	// Права объявлены в скаффолде — проверяем их независимо от ОС (на
	// Windows POSIX-биты не сохраняются).
	var declared bool
	for _, f := range projectFiles("demo", "demo", "") {
		if f.name != "config.yaml" {
			continue
		}
		declared = true
		if f.perm != 0o600 {
			t.Fatalf("config.yaml perm = %#o, want 0600", f.perm)
		}
	}
	if !declared {
		t.Fatal("projectFiles has no config.yaml")
	}

	parent := t.TempDir()
	if err := NewProject(NewOptions{Name: "demo", Dir: parent, Stdout: &bytes.Buffer{}}); err != nil {
		t.Fatalf("NewProject: %v", err)
	}

	root := filepath.Join(parent, "demo")
	configPath := filepath.Join(root, "config.yaml")

	if runtime.GOOS != "windows" {
		fi, err := os.Stat(configPath)
		if err != nil {
			t.Fatalf("stat config.yaml: %v", err)
		}
		if got := fi.Mode().Perm(); got != 0o600 {
			t.Fatalf("config.yaml mode = %#o, want 0600", got)
		}
	}

	body, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("read config.yaml: %v", err)
	}
	for _, want := range []string{"0600", "${VAR}", "flecta:", "addr:"} {
		if !strings.Contains(string(body), want) {
			t.Fatalf("config.yaml has no %q:\n%s", want, body)
		}
	}

	dockerfile, err := os.ReadFile(filepath.Join(root, "Dockerfile"))
	if err != nil {
		t.Fatalf("read Dockerfile: %v", err)
	}
	if !strings.Contains(string(dockerfile), "COPY --chmod=600 config.yaml") {
		t.Fatalf("Dockerfile must copy config.yaml with 0600:\n%s", dockerfile)
	}
}
