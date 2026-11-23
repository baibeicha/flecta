package cli

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestDoctor проверяет проверки окружения через инъекцию lookPath/goVersion.
func TestDoctor(t *testing.T) {
	t.Run("ok", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module demo\n\ngo 1.27\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		var out bytes.Buffer
		d := &Doctor{
			LookPath:  func(string) (string, error) { return "/usr/local/go/bin/go", nil },
			GoVersion: func() (string, error) { return "go version go1.27.4 windows/amd64", nil },
			Getwd:     func() (string, error) { return dir, nil },
			Stdout:    &out,
		}
		if !d.Run() {
			t.Fatalf("doctor must pass:\n%s", out.String())
		}
		for _, want := range []string{
			"flecta doctor",
			"/usr/local/go/bin/go",
			"go1.27.4",
			"go.mod",
			"result: ok",
		} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("%q not found in\n%s", want, out.String())
			}
		}
	})

	t.Run("old go", func(t *testing.T) {
		var out bytes.Buffer
		d := &Doctor{
			LookPath:      func(string) (string, error) { return "/usr/bin/go", nil },
			GoVersion:     func() (string, error) { return "go version go1.26.9 linux/amd64", nil },
			Getwd:         func() (string, error) { return "/tmp", nil },
			FindWorkspace: func(string) (string, string) { return "", "" },
			Stdout:        &out,
		}
		if d.Run() {
			t.Fatalf("doctor must fail on go 1.26:\n%s", out.String())
		}
		if !strings.Contains(out.String(), "go1.26.9 is too old") {
			t.Errorf("version problem is not reported:\n%s", out.String())
		}
		if !strings.Contains(out.String(), "1.27") {
			t.Errorf("required version is not reported:\n%s", out.String())
		}
	})

	t.Run("go missing", func(t *testing.T) {
		var out bytes.Buffer
		d := &Doctor{
			LookPath:      func(string) (string, error) { return "", errors.New("not found") },
			GoVersion:     func() (string, error) { return "", errors.New(`exec: "go": executable file not found in $PATH`) },
			Getwd:         func() (string, error) { return "/tmp", nil },
			FindWorkspace: func(string) (string, string) { return "", "" },
			Stdout:        &out,
		}
		if d.Run() {
			t.Fatalf("doctor must fail without go:\n%s", out.String())
		}
		if !strings.Contains(out.String(), "go not found in PATH") {
			t.Errorf("missing go is not reported:\n%s", out.String())
		}
	})

	t.Run("no workspace warns", func(t *testing.T) {
		var out bytes.Buffer
		d := &Doctor{
			LookPath:      func(string) (string, error) { return "go", nil },
			GoVersion:     func() (string, error) { return "go version go1.27.1 linux/amd64", nil },
			Getwd:         func() (string, error) { return "/tmp/empty", nil },
			FindWorkspace: func(string) (string, string) { return "", "" },
			Stdout:        &out,
		}
		if !d.Run() {
			t.Fatalf("warnings must not fail the check:\n%s", out.String())
		}
		if !strings.Contains(out.String(), "no go.work or go.mod") {
			t.Errorf("missing workspace is not reported:\n%s", out.String())
		}
		if !strings.Contains(out.String(), "warning") {
			t.Errorf("summary must mention warnings:\n%s", out.String())
		}
	})
}

// TestParseGoVersion проверяет разбор версии из вывода go version.
func TestParseGoVersion(t *testing.T) {
	cases := []struct {
		raw          string
		major, minor int
		ok           bool
	}{
		{"go version go1.27.4 windows/amd64", 1, 27, true},
		{"go1.28", 1, 28, true},
		{"devel go1.27-abcdef", 1, 27, true},
		{"gccgo", 0, 0, false},
		{"", 0, 0, false},
	}
	for _, tc := range cases {
		v, ok := parseGoVersion(tc.raw)
		if ok != tc.ok {
			t.Errorf("%q: ok = %v, want %v", tc.raw, ok, tc.ok)
			continue
		}
		if ok && (v.major != tc.major || v.minor != tc.minor) {
			t.Errorf("%q: got %d.%d, want %d.%d", tc.raw, v.major, v.minor, tc.major, tc.minor)
		}
	}

	if !(goVersion{major: 1, minor: 27}).atLeast(1, 27) {
		t.Error("1.27 must satisfy >= 1.27")
	}
	if (goVersion{major: 1, minor: 26}).atLeast(1, 27) {
		t.Error("1.26 must not satisfy >= 1.27")
	}
	if !(goVersion{major: 2, minor: 0}).atLeast(1, 27) {
		t.Error("2.0 must satisfy >= 1.27")
	}
}
