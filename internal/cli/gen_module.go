package cli

import (
	"errors"
	"fmt"
	"go/format"
	"go/token"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// maxModuleName — предельная длина имени модуля.
const maxModuleName = 64

// GenModuleOptions — параметры команды gen module.
type GenModuleOptions struct {
	Name   string    // имя модуля, каталога и пакета
	Dir    string    // родительский каталог, по умолчанию "."
	Force  bool      // писать в непустой каталог
	Stdout io.Writer // куда печатать отчёт; nil — молча
}

const genModuleUsage = `usage: flecta gen module <name> [flags]

creates <dir>/<name>/ with a flecta module package. <name> is both the package
and the directory name, so it must be lower-case letters, digits and '_':
  doc.go          package documentation
  <name>.go       Section, Enable, New and Module
  <name>_test.go  smoke tests for the module

flags:
  --dir D   parent directory (default ".")
  --force   write into an existing <dir>/<name>
  -h, --help
`

// runGenModule разбирает аргументы и создаёт пакет-модуль.
func runGenModule(args []string, stdout, stderr io.Writer) int {
	opts := GenModuleOptions{Dir: "."}
	pos, help, err := parseFlags(args, flagSet{
		bools:   map[string]*bool{"force": &opts.Force},
		strings: map[string]*string{"dir": &opts.Dir},
	})
	if help {
		fmt.Fprint(stdout, genModuleUsage)
		return exitOK
	}
	if err != nil {
		return genUsageError(stderr, "gen module", err, genModuleUsage)
	}
	name, err := onePositional(pos, "module name")
	if err != nil {
		return genUsageError(stderr, "gen module", err, genModuleUsage)
	}

	opts.Name = name
	opts.Stdout = stdout
	if err := GenModule(opts); err != nil {
		fmt.Fprintf(stderr, "flecta gen module: %v\n", err)
		return exitError
	}
	return exitOK
}

// GenModule создаёт в Dir/Name пакет-модуль flecta и печатает отчёт в Stdout.
//
// Существующий каталог перезаписывается только с Force: шаблоны могли бы
// затереть ручные правки.
func GenModule(o GenModuleOptions) error {
	name := strings.TrimSpace(o.Name)
	if err := validateModuleName(name); err != nil {
		return err
	}

	parent := strings.TrimSpace(o.Dir)
	if parent == "" {
		parent = "."
	}
	target := filepath.Join(parent, name)

	info, err := os.Stat(target)
	switch {
	case err == nil && !info.IsDir():
		return fmt.Errorf("%s already exists and is not a directory", target)
	case err == nil && !o.Force:
		// Каталог уже есть: файлы модуля могли быть изменены вручную,
		// поэтому без --force ничего не пишем.
		return fmt.Errorf("%s already exists (use --force to overwrite)", target)
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("inspect %s: %w", target, err)
	}

	files, err := moduleFiles(name)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(target, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", target, err)
	}
	for _, f := range files {
		path := filepath.Join(target, f.name)
		if err := os.WriteFile(path, []byte(f.content), f.perm); err != nil {
			return fmt.Errorf("write %s: %w", path, err)
		}
	}

	writeModuleReport(o.Stdout, target, name, files)
	return nil
}

// writeModuleReport печатает список созданных файлов и следующий шаг.
func writeModuleReport(w io.Writer, target, name string, files []projectFile) {
	if w == nil {
		return
	}
	fmt.Fprintf(w, "created module in %s\n\n", target)
	for _, f := range files {
		fmt.Fprintf(w, "  %s\n", f.name)
	}
	fmt.Fprintf(w, "\nnext:\n  import the package and call %s.Enable() from main\n", name)
}

// validateModuleName проверяет имя модуля. Оно становится и каталогом, и
// именем пакета, поэтому допускаются только строчные латинские буквы, цифры и
// '_', а первый символ — буква. Отдельно отвергаются ключевые слова Go, "main"
// (пакет main нельзя импортировать) и имя "doc": <name>.go иначе совпало бы с
// doc.go.
func validateModuleName(name string) error {
	switch {
	case name == "":
		return errors.New("module name must not be empty")
	case len(name) > maxModuleName:
		return fmt.Errorf("module name %q is longer than %d characters", name, maxModuleName)
	}
	for i, r := range name {
		switch {
		case 'a' <= r && r <= 'z':
		case i > 0 && ('0' <= r && r <= '9' || r == '_'):
		default:
			return fmt.Errorf("invalid module name %q: use lower-case letters, digits and '_', starting with a letter", name)
		}
	}
	if token.IsKeyword(name) {
		return fmt.Errorf("invalid module name %q: %q is a Go keyword", name, name)
	}
	switch name {
	case "main":
		return fmt.Errorf("invalid module name %q: package main cannot be imported", name)
	case "doc":
		return fmt.Errorf("invalid module name %q: it collides with the doc.go template", name)
	}
	return nil
}

// moduleFiles собирает файлы пакета-модуля и форматирует их gofmt, чтобы
// шаблон не разъехался с каноническим видом.
func moduleFiles(name string) ([]projectFile, error) {
	sub := strings.NewReplacer(
		"{{NAME}}", name,
		"{{BT}}", "`",
	)
	files := []projectFile{
		{name: "doc.go", content: sub.Replace(moduleDocFile), perm: 0o644},
		{name: name + ".go", content: sub.Replace(moduleSourceFile), perm: 0o644},
		{name: name + "_test.go", content: sub.Replace(moduleTestFile), perm: 0o644},
	}
	for i := range files {
		formatted, err := format.Source([]byte(files[i].content))
		if err != nil {
			return nil, fmt.Errorf("format %s: %w", files[i].name, err)
		}
		files[i].content = string(formatted)
	}
	return files, nil
}

// moduleDocFile — документация пакета-модуля.
const moduleDocFile = `// Package {{NAME}} — модуль flecta: секция конфига flecta.{{NAME}} и компонент
// *Module.
//
// Конфигурация (в файле сервиса):
//
//	flecta:
//	  {{NAME}}:
//	    enabled: true
//
// Enable регистрирует модуль в приложении. Вызывайте его из main после
// импорта пакета:
//
//	func main() {
//		{{NAME}}.Enable()
//		// ... собрать приложение ...
//	}
package {{NAME}}
`

// moduleSourceFile — секция конфига, идемпотентный Enable и конструктор.
const moduleSourceFile = `package {{NAME}}

import (
	"time"

	"github.com/baibeicha/flecta"
)

// Section — секция конфига flecta.{{NAME}}.
type Section struct {
	// Enabled включает модуль.
	Enabled bool {{BT}}json:"enabled" default:"false"{{BT}}

	// Timeout ограничивает одну операцию модуля; 0 — без таймаута.
	Timeout time.Duration {{BT}}json:"timeout" default:"0s"{{BT}}
}

type moduleKey struct{}

// Bundle возвращает stateless-бандл модуля (секция flecta.{{NAME}} и *Module).
func Bundle() flecta.Component {
	return flecta.Module(
		flecta.Config[Section](flecta.Path("{{NAME}}")),
		flecta.Of(New),
	)
}

// Enable регистрирует модуль: секцию flecta.{{NAME}} и компонент *Module.
// Идемпотентен до вызова flecta.ResetRegistry.
func Enable() {
	flecta.UseOnce(moduleKey{}, Bundle())
}

// Module — компонент модуля; создаётся после загрузки конфига.
type Module struct {
	cfg *Section
}

// New создаёт Module из секции конфига.
func New(cfg *Section) *Module {
	return &Module{cfg: cfg}
}

// Config возвращает эффективную конфигурацию модуля.
func (m *Module) Config() *Section { return m.cfg }
`

// moduleTestFile — тесты нового модуля: конструктор и идемпотентность Enable.
const moduleTestFile = `package {{NAME}}

import "testing"

// TestNew проверяет, что секция конфига становится конфигурацией модуля.
func TestNew(t *testing.T) {
	cfg := &Section{Enabled: true}
	m := New(cfg)
	if m == nil {
		t.Fatal("New returned nil")
	}
	if m.Config() != cfg {
		t.Fatal("Config() must return the section passed to New")
	}
}

// TestEnableIdempotent проверяет, что повторный Enable не паникует:
// регистрация защищена sync.Once.
func TestEnableIdempotent(t *testing.T) {
	Enable()
	Enable()
}
`
