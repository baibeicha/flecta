package cli

import (
	"bytes"
	"runtime"
	"runtime/debug"
	"strings"
	"testing"
)

// TestVersion проверяет вывод `flecta version` и разбор BuildInfo.
func TestVersion(t *testing.T) {
	var out, errb bytes.Buffer
	if code := Main([]string{"version"}, &out, &errb); code != exitOK {
		t.Fatalf("Main(version) = %d, stderr: %s", code, errb.String())
	}

	got := out.String()
	if !strings.HasPrefix(got, "flecta ") {
		t.Errorf("first line must start with %q:\n%s", "flecta ", got)
	}
	if !strings.Contains(got, runtime.Version()) {
		t.Errorf("output must contain %s:\n%s", runtime.Version(), got)
	}
	if strings.Contains(got, "(devel)") {
		t.Errorf("raw go placeholder leaked into output:\n%s", got)
	}
	if lines := strings.Count(strings.TrimRight(got, "\n"), "\n") + 1; lines < 2 {
		t.Errorf("expected at least two lines, got:\n%s", got)
	}

	// Синтетическая сборка из рабочего дерева с VCS-метаданными.
	bi := &debug.BuildInfo{
		Path: "github.com/baibeicha/flecta/cmd/flecta",
		Main: debug.Module{Path: "github.com/baibeicha/flecta/cmd/flecta", Version: "(devel)"},
		Settings: []debug.BuildSetting{
			{Key: "vcs.revision", Value: "0123456789abcdef0123"},
			{Key: "vcs.time", Value: "2026-11-23T09:00:00Z"},
			{Key: "vcs.modified", Value: "true"},
		},
	}
	text := versionFromBuildInfo(bi, "go1.27.4").String()
	for _, want := range []string{
		"flecta devel\n",
		"  go      go1.27.4\n",
		"  module  github.com/baibeicha/flecta/cmd/flecta\n",
		"  commit  0123456789ab (modified)\n",
		"  built   2026-11-23T09:00:00Z\n",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("%q not found in\n%s", want, text)
		}
	}

	// Релизная сборка показывает тег модуля.
	release := versionFromBuildInfo(&debug.BuildInfo{
		Main: debug.Module{Path: "example.com/x", Version: "v0.1.0"},
	}, "go1.27.4")
	if got := release.String(); !strings.HasPrefix(got, "flecta v0.1.0\n") {
		t.Errorf("release build must show the module version:\n%s", got)
	}

	// Пустая версия тоже считается локальной сборкой.
	if got := moduleVersion(""); got != "devel" {
		t.Errorf("moduleVersion(%q) = %q, want devel", "", got)
	}
}
