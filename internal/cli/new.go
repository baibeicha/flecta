package cli

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// DefaultFlectaVersion — версия flecta, на которую ссылается новый проект.
const DefaultFlectaVersion = "v0.1.0"

// maxProjectName — предельная длина имени проекта.
const maxProjectName = 64

// NewOptions — параметры команды new.
type NewOptions struct {
	Name   string    // имя проекта и каталога
	Dir    string    // родительский каталог, по умолчанию "."
	Module string    // путь модуля, по умолчанию Name
	Local  string    // локальный checkout flecta для replace
	Force  bool      // писать в непустой каталог
	Stdout io.Writer // куда печатать отчёт; nil — молча
}

const newUsage = `usage: flecta new <name> [flags]

flags:
  --dir D        parent directory for the project (default ".")
  --module PATH  module path written to go.mod (default: the project name)
  --local PATH   path to a local flecta checkout (adds a replace directive)
  --force        write into a non-empty directory (overwrites generated files)
  -h, --help     show this help
`

// runNew разбирает аргументы и создаёт проект.
func runNew(args []string, stdout, stderr io.Writer) int {
	o, help, err := parseNewArgs(args)
	if help {
		fmt.Fprint(stdout, newUsage)
		return exitOK
	}
	if err != nil {
		fmt.Fprintf(stderr, "flecta new: %v\n\n%s", err, newUsage)
		return exitUsage
	}

	o.Stdout = stdout
	if err := NewProject(o); err != nil {
		fmt.Fprintf(stderr, "flecta new: %v\n", err)
		return exitError
	}
	return exitOK
}

// parseNewArgs разбирает флаги; имя проекта может стоять до или после них.
func parseNewArgs(args []string) (opts NewOptions, help bool, err error) {
	opts.Dir = "."
	var names []string

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			names = append(names, args[i+1:]...)
			break
		}
		if arg == "-" || !strings.HasPrefix(arg, "-") {
			names = append(names, arg)
			continue
		}

		name, value, hasValue := strings.Cut(strings.TrimLeft(arg, "-"), "=")
		switch name {
		case "h", "help":
			return opts, true, nil
		case "dir", "module", "local":
			if !hasValue {
				if i+1 >= len(args) {
					return opts, false, fmt.Errorf("flag --%s requires a value", name)
				}
				i++
				value = args[i]
			}
			switch name {
			case "dir":
				opts.Dir = value
			case "module":
				opts.Module = value
			case "local":
				opts.Local = value
			}
		case "force":
			if !hasValue {
				opts.Force = true
				continue
			}
			force, perr := strconv.ParseBool(value)
			if perr != nil {
				return opts, false, fmt.Errorf("flag --force: %w", perr)
			}
			opts.Force = force
		default:
			return opts, false, fmt.Errorf("unknown flag %q", arg)
		}
	}

	switch len(names) {
	case 0:
		return opts, false, errors.New("project name is required")
	case 1:
		opts.Name = names[0]
		return opts, false, nil
	default:
		return opts, false, fmt.Errorf("expected one project name, got %d", len(names))
	}
}

// NewProject создаёт проект в Dir/Name, печатает отчёт в Stdout.
func NewProject(o NewOptions) error {
	name := strings.TrimSpace(o.Name)
	if err := validateProjectName(name); err != nil {
		return err
	}

	module := strings.TrimSpace(o.Module)
	if module == "" {
		module = name
	}
	if err := validateModulePath(module); err != nil {
		return err
	}

	replace, err := resolveLocalPath(o.Local)
	if err != nil {
		return err
	}

	parent := o.Dir
	if parent == "" {
		parent = "."
	}
	target := filepath.Join(parent, name)

	if info, statErr := os.Stat(target); statErr == nil && !info.IsDir() {
		return fmt.Errorf("%s already exists and is not a directory", target)
	}
	empty, err := dirIsEmpty(target)
	if err != nil {
		return fmt.Errorf("inspect %s: %w", target, err)
	}
	if !empty && !o.Force {
		return fmt.Errorf("%s is not empty (use --force to overwrite)", target)
	}

	if err := os.MkdirAll(target, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", target, err)
	}

	files := projectFiles(name, module, replace)
	for _, f := range files {
		path := filepath.Join(target, f.name)
		if err := os.WriteFile(path, []byte(f.content), f.perm); err != nil {
			return fmt.Errorf("write %s: %w", path, err)
		}
	}

	writeNewReport(o.Stdout, target, files)
	return nil
}

// writeNewReport печатает список созданных файлов и следующие шаги.
func writeNewReport(w io.Writer, target string, files []projectFile) {
	if w == nil {
		return
	}
	fmt.Fprintf(w, "created project in %s\n\n", target)
	for _, f := range files {
		fmt.Fprintf(w, "  %s\n", f.name)
	}
	fmt.Fprintf(w, "\nnext:\n  cd %s\n  go run .\n", target)
}

// validateProjectName проверяет имя: буквы, цифры, '-', '_' и '.', первый
// символ — буква или цифра. Так имя остаётся безопасным сегментом пути.
func validateProjectName(name string) error {
	if name == "" {
		return errors.New("project name must not be empty")
	}
	if len(name) > maxProjectName {
		return fmt.Errorf("project name %q is longer than %d characters", name, maxProjectName)
	}
	for i, r := range name {
		switch {
		case 'a' <= r && r <= 'z', 'A' <= r && r <= 'Z', '0' <= r && r <= '9':
		case i > 0 && (r == '-' || r == '_' || r == '.'):
		default:
			return fmt.Errorf("invalid project name %q: use letters, digits, '-', '_' or '.', starting with a letter or digit", name)
		}
	}
	return nil
}

// validateModulePath проверяет путь модуля: сегменты из букв, цифр, '-', '_'
// и '.', без ведущего, замыкающего и удвоенного слэша.
func validateModulePath(module string) error {
	if module == "" {
		return errors.New("module path must not be empty")
	}
	if strings.HasPrefix(module, "/") || strings.HasSuffix(module, "/") || strings.Contains(module, "//") {
		return fmt.Errorf("invalid module path %q: no leading, trailing or doubled '/'", module)
	}
	for _, r := range module {
		switch {
		case 'a' <= r && r <= 'z', 'A' <= r && r <= 'Z', '0' <= r && r <= '9':
		case r == '-', r == '_', r == '.', r == '/':
		default:
			return fmt.Errorf("invalid module path %q: use letters, digits, '-', '_', '.' or '/'", module)
		}
	}
	return nil
}

// resolveLocalPath приводит локальный checkout к абсолютному пути в
// go.mod-форме (прямые слэши). Пустая строка — replace не нужен.
func resolveLocalPath(p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", nil
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", fmt.Errorf("local path %q: %w", p, err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("local path %q: %w", p, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("local path %q is not a directory", p)
	}
	return filepath.ToSlash(abs), nil
}

// dirIsEmpty сообщает, что каталога нет или он пуст.
func dirIsEmpty(dir string) (bool, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return len(entries) == 0, nil
}
