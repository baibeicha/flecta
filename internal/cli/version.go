package cli

import (
	"fmt"
	"runtime"
	"runtime/debug"
	"strings"
)

// VersionInfo — сведения о сборке бинарника.
type VersionInfo struct {
	Version  string // версия главного модуля, "devel" для локальной сборки
	Module   string // путь главного модуля
	Go       string // версия Go, которой собран бинарник
	Commit   string // vcs.revision, если VCS доступен при сборке
	Time     string // vcs.time, если VCS доступен при сборке
	Modified bool   // были ли незакоммиченные изменения
}

// ReadVersion собирает сведения из runtime/debug и runtime.
func ReadVersion() VersionInfo {
	info := VersionInfo{Version: "devel", Go: runtime.Version()}
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return info
	}
	return versionFromBuildInfo(bi, runtime.Version())
}

// versionFromBuildInfo разбирает BuildInfo; вынесено отдельно ради тестов.
func versionFromBuildInfo(bi *debug.BuildInfo, goVersion string) VersionInfo {
	v := VersionInfo{
		Version: moduleVersion(bi.Main.Version),
		Module:  bi.Main.Path,
		Go:      goVersion,
	}
	if v.Module == "" {
		v.Module = bi.Path
	}
	for _, s := range bi.Settings {
		switch s.Key {
		case "vcs.revision":
			v.Commit = shortCommit(s.Value)
		case "vcs.time":
			v.Time = s.Value
		case "vcs.modified":
			v.Modified = s.Value == "true"
		}
	}
	return v
}

// moduleVersion нормализует версию модуля: пустая и "(devel)" означают
// сборку из рабочего дерева.
func moduleVersion(v string) string {
	if v == "" || v == "(devel)" {
		return "devel"
	}
	return v
}

// shortCommit оставляет от хеша первые 12 символов.
func shortCommit(c string) string {
	const max = 12
	if len(c) > max {
		return c[:max]
	}
	return c
}

// String печатает сведения в формате команды version.
func (v VersionInfo) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "flecta %s\n", v.Version)
	fmt.Fprintf(&b, "  go      %s\n", v.Go)
	if v.Module != "" {
		fmt.Fprintf(&b, "  module  %s\n", v.Module)
	}
	if v.Commit != "" {
		fmt.Fprintf(&b, "  commit  %s", v.Commit)
		if v.Modified {
			b.WriteString(" (modified)")
		}
		b.WriteString("\n")
	}
	if v.Time != "" {
		fmt.Fprintf(&b, "  built   %s\n", v.Time)
	}
	return b.String()
}
