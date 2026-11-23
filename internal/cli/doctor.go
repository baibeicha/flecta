package cli

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// Минимальная поддерживаемая версия Go.
const (
	minGoMajor = 1
	minGoMinor = 27
)

// Статусы проверок doctor.
const (
	statusOK   = "ok"
	statusWarn = "warn"
	statusFail = "fail"
)

// Doctor проверяет окружение: go в PATH, версию Go и признак рабочего
// пространства. Поля-функции подменяются в тестах.
type Doctor struct {
	LookPath      func(string) (string, error)
	GoVersion     func() (string, error)
	Getwd         func() (string, error)
	FindWorkspace func(dir string) (kind, path string)
	Stdout        io.Writer
}

// NewDoctor создаёт Doctor, работающий с реальным окружением.
func NewDoctor(w io.Writer) *Doctor { return &Doctor{Stdout: w} }

// Run печатает результаты проверок и сообщает, все ли они прошли.
// Предупреждения (warn) не считаются провалом.
func (d *Doctor) Run() bool {
	out := d.Stdout
	if out == nil {
		out = io.Discard
	}

	fmt.Fprintln(out, "flecta doctor")
	fmt.Fprintln(out)

	var failed, warned int
	report := func(label, status, detail string) {
		switch status {
		case statusFail:
			failed++
		case statusWarn:
			warned++
		}
		fmt.Fprintf(out, "  %-10s %-5s %s\n", label, status, detail)
	}

	// 1. go в PATH.
	if bin, err := d.lookPath()("go"); err != nil {
		report("go", statusFail, "go not found in PATH")
	} else {
		report("go", statusOK, bin)
	}

	// 2. Версия Go не ниже минимальной.
	if raw, err := d.goVersion()(); err != nil {
		report("version", statusFail, "cannot run go version: "+err.Error())
	} else if v, ok := parseGoVersion(raw); !ok {
		report("version", statusFail, fmt.Sprintf("cannot parse %q", raw))
	} else if !v.atLeast(minGoMajor, minGoMinor) {
		report("version", statusFail, fmt.Sprintf("%s is too old, want >= %d.%d", v.text, minGoMajor, minGoMinor))
	} else {
		report("version", statusOK, fmt.Sprintf("%s (>= %d.%d)", v.text, minGoMajor, minGoMinor))
	}

	// 3. Признак рабочего пространства: go.work или go.mod вверх по дереву.
	if wd, err := d.getwd()(); err != nil {
		report("workspace", statusWarn, "cannot determine working directory: "+err.Error())
	} else if kind, path := d.findWorkspace()(wd); kind != "" {
		report("workspace", statusOK, fmt.Sprintf("%s in %s", kind, filepath.Dir(path)))
	} else {
		report("workspace", statusWarn, "no go.work or go.mod found")
	}

	fmt.Fprintln(out)
	switch {
	case failed > 0:
		fmt.Fprintf(out, "result: %s (%d failed)\n", statusFail, failed)
		return false
	case warned > 0:
		fmt.Fprintf(out, "result: %s with %d warning(s)\n", statusOK, warned)
	default:
		fmt.Fprintln(out, "result: ok")
	}
	return true
}

func (d *Doctor) lookPath() func(string) (string, error) {
	if d.LookPath != nil {
		return d.LookPath
	}
	return exec.LookPath
}

func (d *Doctor) goVersion() func() (string, error) {
	if d.GoVersion != nil {
		return d.GoVersion
	}
	return runGoVersion
}

func (d *Doctor) getwd() func() (string, error) {
	if d.Getwd != nil {
		return d.Getwd
	}
	return os.Getwd
}

func (d *Doctor) findWorkspace() func(string) (string, string) {
	if d.FindWorkspace != nil {
		return d.FindWorkspace
	}
	return findWorkspace
}

// runGoVersion спрашивает версию у установленного go.
func runGoVersion() (string, error) {
	out, err := exec.Command("go", "version").Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// findWorkspace ищет go.work или go.mod вверх от dir.
func findWorkspace(dir string) (kind, path string) {
	for {
		for _, marker := range [...]string{"go.work", "go.mod"} {
			p := filepath.Join(dir, marker)
			if info, err := os.Stat(p); err == nil && !info.IsDir() {
				return marker, p
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", ""
		}
		dir = parent
	}
}

// goVersionRe вытаскивает "go1.27.4" или "go1.28" из вывода go version.
var goVersionRe = regexp.MustCompile(`go(\d+\.\d+(?:\.\d+)?)`)

// goVersion — разобранная версия Go.
type goVersion struct {
	major, minor int
	text         string
}

// parseGoVersion разбирает как "go1.27.4", так и полный вывод go version.
func parseGoVersion(raw string) (goVersion, bool) {
	m := goVersionRe.FindStringSubmatch(raw)
	if m == nil {
		return goVersion{}, false
	}
	parts := strings.Split(m[1], ".")
	if len(parts) < 2 {
		return goVersion{}, false
	}
	major, err := strconv.Atoi(parts[0])
	if err != nil {
		return goVersion{}, false
	}
	minor, err := strconv.Atoi(parts[1])
	if err != nil {
		return goVersion{}, false
	}
	return goVersion{major: major, minor: minor, text: m[0]}, true
}

// atLeast сравнивает версию с минимальной.
func (v goVersion) atLeast(major, minor int) bool {
	if v.major != major {
		return v.major > major
	}
	return v.minor >= minor
}
