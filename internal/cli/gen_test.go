package cli

import (
	"bytes"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// parseGoFile разбирает файл через go/parser: сгенерированный код обязан быть
// синтаксически корректным Go.
func parseGoFile(t *testing.T, path string) *ast.File {
	t.Helper()
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	file, err := parser.ParseFile(token.NewFileSet(), path, src, parser.ParseComments)
	if err != nil {
		t.Fatalf("go/parser %s: %v\n%s", path, err, src)
	}
	return file
}

// hasType сообщает, объявлен ли в файле тип с таким именем.
func hasType(file *ast.File, name string) bool {
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.TYPE {
			continue
		}
		for _, spec := range gen.Specs {
			if typeSpec, ok := spec.(*ast.TypeSpec); ok && typeSpec.Name.Name == name {
				return true
			}
		}
	}
	return false
}

// hasFunc сообщает, объявлена ли в файле функция или метод с таким именем.
func hasFunc(file *ast.File, name string) bool {
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == name {
			return true
		}
	}
	return false
}

// readFile читает файл и падает при ошибке.
func readFile(t *testing.T, path string) string {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(body)
}

// TestGenModule проверяет состав пакета-модуля, разбор файлов go/parser и
// отказ на непустом каталоге без --force.
func TestGenModule(t *testing.T) {
	parent := t.TempDir()
	var out, errOut bytes.Buffer

	if code := Main([]string{"gen", "module", "widget", "--dir", parent}, &out, &errOut); code != exitOK {
		t.Fatalf("Main(gen module) = %d, stderr:\n%s", code, errOut.String())
	}

	root := filepath.Join(parent, "widget")
	for _, name := range []string{"doc.go", "widget.go", "widget_test.go"} {
		file := parseGoFile(t, filepath.Join(root, name))
		if got := file.Name.Name; got != "widget" {
			t.Errorf("%s: package = %q, want widget", name, got)
		}
	}

	doc := readFile(t, filepath.Join(root, "doc.go"))
	if !strings.HasPrefix(doc, "// Package widget") {
		t.Errorf("doc.go must start with the package comment:\n%s", doc)
	}

	source := parseGoFile(t, filepath.Join(root, "widget.go"))
	for _, name := range []string{"Section", "Module"} {
		if !hasType(source, name) {
			t.Errorf("widget.go: type %s is missing", name)
		}
	}
	for _, name := range []string{"Bundle", "Enable", "New", "Config"} {
		if !hasFunc(source, name) {
			t.Errorf("widget.go: func %s is missing", name)
		}
	}
	body := readFile(t, filepath.Join(root, "widget.go"))
	for _, want := range []string{
		"flecta.Config[Section](flecta.Path(\"widget\"))",
		"flecta.Of(New)",
		"flecta.UseOnce",
		"json:\"enabled\"",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("widget.go: %q not found:\n%s", want, body)
		}
	}

	moduleTest := parseGoFile(t, filepath.Join(root, "widget_test.go"))
	for _, name := range []string{"TestNew", "TestEnableIdempotent"} {
		if !hasFunc(moduleTest, name) {
			t.Errorf("widget_test.go: %s is missing", name)
		}
	}

	if !strings.Contains(out.String(), "created module in") {
		t.Errorf("report must mention the created module:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "widget.Enable()") {
		t.Errorf("report must show the next step:\n%s", out.String())
	}

	t.Run("existing directory", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, "widget"), 0o755); err != nil {
			t.Fatal(err)
		}
		err := GenModule(GenModuleOptions{Name: "widget", Dir: dir})
		if err == nil || !strings.Contains(err.Error(), "use --force") {
			t.Fatalf("GenModule over an existing directory = %v, want a --force error", err)
		}
		if _, statErr := os.Stat(filepath.Join(dir, "widget", "widget.go")); !errors.Is(statErr, fs.ErrNotExist) {
			t.Fatalf("nothing must be written without --force, stat = %v", statErr)
		}
		if err := GenModule(GenModuleOptions{Name: "widget", Dir: dir, Force: true}); err != nil {
			t.Fatalf("GenModule with --force: %v", err)
		}
		if _, statErr := os.Stat(filepath.Join(dir, "widget", "widget.go")); statErr != nil {
			t.Fatalf("widget.go was not written with --force: %v", statErr)
		}
	})

	t.Run("module files exist", func(t *testing.T) {
		err := GenModule(GenModuleOptions{Name: "widget", Dir: parent})
		if err == nil || !strings.Contains(err.Error(), "use --force") {
			t.Fatalf("GenModule without --force = %v, want a --force error", err)
		}
		if err := GenModule(GenModuleOptions{Name: "widget", Dir: parent, Force: true}); err != nil {
			t.Fatalf("GenModule with --force: %v", err)
		}
		if !hasType(parseGoFile(t, filepath.Join(root, "widget.go")), "Module") {
			t.Fatal("widget.go lost its content after --force")
		}
	})

	t.Run("target is a file", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "widget"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := GenModule(GenModuleOptions{Name: "widget", Dir: dir, Force: true}); err == nil {
			t.Fatal("GenModule over a file: expected error")
		}
	})
}

// TestGenModuleValidation проверяет отказ на плохих именах: ни одного файла
// при этом появиться не должно.
func TestGenModuleValidation(t *testing.T) {
	parent := t.TempDir()
	cases := []struct{ name, module string }{
		{"empty", ""},
		{"space", "bad name"},
		{"path traversal", "../evil"},
		{"slash", "x/y"},
		{"keyword", "func"},
		{"leading digit", "1widget"},
		{"upper case", "Widget"},
		{"leading underscore", "_hidden"},
		{"doc collision", "doc"},
		{"too long", strings.Repeat("n", maxModuleName+1)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := GenModule(GenModuleOptions{Name: tc.module, Dir: parent}); err == nil {
				t.Fatalf("GenModule(%q): expected error", tc.module)
			}
		})
	}

	entries, err := os.ReadDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		t.Fatalf("nothing must be written on validation errors, got %v", names)
	}
}

// clientSpec — минимальный документ OpenAPI 3.1: одна схема и одна операция.
const clientSpec = `{
  "openapi": "3.1.0",
  "info": {"title": "widgets", "version": "1.0.0"},
  "paths": {
    "/widgets": {
      "get": {
        "operationId": "listWidgets",
        "responses": {
          "200": {
            "description": "OK",
            "content": {
              "application/json": {
                "schema": {"type": "array", "items": {"$ref": "#/components/schemas/Widget"}}
              }
            }
          }
        }
      }
    }
  },
  "components": {
    "schemas": {
      "Widget": {
        "type": "object",
        "required": ["id"],
        "properties": {
          "id": {"type": "string"},
          "name": {"type": "string"}
        }
      }
    }
  }
}`

// writeSpecFile пишет документ OpenAPI во временный файл.
func writeSpecFile(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "openapi.json")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write spec: %v", err)
	}
	return path
}

// TestGenClient проверяет заголовок, разбор сгенерированного файла go/parser и
// понятные ошибки на пропущенном --spec, битом JSON и существующем client.go.
func TestGenClient(t *testing.T) {
	spec := writeSpecFile(t, clientSpec)
	outDir := filepath.Join(t.TempDir(), "client")
	var out, errOut bytes.Buffer

	if code := Main([]string{"gen", "client", "--spec", spec, "--out", outDir, "--package", "widgets"}, &out, &errOut); code != exitOK {
		t.Fatalf("Main(gen client) = %d, stderr:\n%s", code, errOut.String())
	}

	path := filepath.Join(outDir, clientFileName)
	body := readFile(t, path)
	if first := strings.SplitN(body, "\n", 2)[0]; first != generatedClientHeader {
		t.Errorf("first line = %q, want %q", first, generatedClientHeader)
	}
	if strings.Contains(body, "Code generated by clientgen") {
		t.Error("clientgen header was not replaced")
	}

	file := parseGoFile(t, path)
	if got := file.Name.Name; got != "widgets" {
		t.Errorf("package = %q, want widgets", got)
	}
	for _, name := range []string{"Widget", "Client"} {
		if !hasType(file, name) {
			t.Errorf("client.go: type %s is missing", name)
		}
	}
	for _, name := range []string{"New", "ListWidgets"} {
		if !hasFunc(file, name) {
			t.Errorf("client.go: func %s is missing", name)
		}
	}
	for _, want := range []string{`json:"id"`, `json:"name,omitempty"`} {
		if !strings.Contains(body, want) {
			t.Errorf("client.go: %q not found:\n%s", want, body)
		}
	}
	if !strings.Contains(out.String(), path) {
		t.Errorf("report must mention %s:\n%s", path, out.String())
	}

	t.Run("defaults", func(t *testing.T) {
		dir := t.TempDir()
		t.Chdir(dir)
		spec := writeSpecFile(t, clientSpec)

		var stdout, stderr bytes.Buffer
		if code := Main([]string{"gen", "client", "--spec", spec}, &stdout, &stderr); code != exitOK {
			t.Fatalf("Main(gen client) = %d, stderr:\n%s", code, stderr.String())
		}
		file := parseGoFile(t, filepath.Join(dir, "client", clientFileName))
		if got := file.Name.Name; got != "client" {
			t.Fatalf("package = %q, want client", got)
		}
	})

	t.Run("missing spec flag", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := Main([]string{"gen", "client", "--out", t.TempDir()}, &stdout, &stderr)
		if code != exitUsage {
			t.Fatalf("Main(gen client) = %d, want %d", code, exitUsage)
		}
		if !strings.Contains(stderr.String(), "--spec is required") {
			t.Errorf("stderr must explain the missing flag:\n%s", stderr.String())
		}
	})

	t.Run("invalid json", func(t *testing.T) {
		spec := writeSpecFile(t, `{"openapi": "3.1.0",`)
		var stdout, stderr bytes.Buffer
		code := Main([]string{"gen", "client", "--spec", spec, "--out", t.TempDir()}, &stdout, &stderr)
		if code != exitError {
			t.Fatalf("Main(gen client) = %d, want %d", code, exitError)
		}
		for _, want := range []string{"invalid JSON", spec} {
			if !strings.Contains(stderr.String(), want) {
				t.Errorf("stderr must contain %q:\n%s", want, stderr.String())
			}
		}
	})

	t.Run("not an object", func(t *testing.T) {
		spec := writeSpecFile(t, `[]`)
		var stdout, stderr bytes.Buffer
		if code := Main([]string{"gen", "client", "--spec", spec, "--out", t.TempDir()}, &stdout, &stderr); code != exitError {
			t.Fatalf("Main(gen client) = %d, want %d", code, exitError)
		}
		if !strings.Contains(stderr.String(), "must be a JSON object") {
			t.Errorf("stderr must explain the parse failure:\n%s", stderr.String())
		}
	})

	t.Run("utf-8 bom", func(t *testing.T) {
		spec := writeSpecFile(t, "\ufeff"+clientSpec)
		outDir := filepath.Join(t.TempDir(), "client")
		var stdout, stderr bytes.Buffer
		if code := Main([]string{"gen", "client", "--spec", spec, "--out", outDir}, &stdout, &stderr); code != exitOK {
			t.Fatalf("Main(gen client) = %d, stderr:\n%s", code, stderr.String())
		}
		if got := parseGoFile(t, filepath.Join(outDir, clientFileName)).Name.Name; got != "client" {
			t.Errorf("package = %q, want client", got)
		}
	})

	t.Run("missing spec file", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "absent.json")
		var stdout, stderr bytes.Buffer
		if code := Main([]string{"gen", "client", "--spec", missing, "--out", t.TempDir()}, &stdout, &stderr); code != exitError {
			t.Fatalf("Main(gen client) = %d, want %d", code, exitError)
		}
		if !strings.Contains(stderr.String(), "read spec") {
			t.Errorf("stderr must explain the unreadable spec:\n%s", stderr.String())
		}
	})

	t.Run("swagger 2.0", func(t *testing.T) {
		spec := writeSpecFile(t, `{"swagger": "2.0", "paths": {}}`)
		var stdout, stderr bytes.Buffer
		if code := Main([]string{"gen", "client", "--spec", spec, "--out", t.TempDir()}, &stdout, &stderr); code != exitError {
			t.Fatalf("Main(gen client) = %d, want %d", code, exitError)
		}
		if !strings.Contains(stderr.String(), "Swagger 2.0") {
			t.Errorf("stderr must explain the unsupported version:\n%s", stderr.String())
		}
	})

	t.Run("existing file", func(t *testing.T) {
		outDir := t.TempDir()
		path := filepath.Join(outDir, clientFileName)
		if err := os.WriteFile(path, []byte("// keep\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		spec := writeSpecFile(t, clientSpec)

		var stdout, stderr bytes.Buffer
		if code := Main([]string{"gen", "client", "--spec", spec, "--out", outDir}, &stdout, &stderr); code != exitError {
			t.Fatalf("Main(gen client) = %d, want %d", code, exitError)
		}
		if !strings.Contains(stderr.String(), "already exists") {
			t.Errorf("stderr must explain the existing file:\n%s", stderr.String())
		}
		if got := readFile(t, path); got != "// keep\n" {
			t.Errorf("existing client.go was overwritten:\n%s", got)
		}

		stdout.Reset()
		stderr.Reset()
		if code := Main([]string{"gen", "client", "--spec", spec, "--out", outDir, "--force"}, &stdout, &stderr); code != exitOK {
			t.Fatalf("Main(gen client --force) = %d, stderr:\n%s", code, stderr.String())
		}
		if got := readFile(t, path); !strings.HasPrefix(got, generatedClientHeader) {
			t.Errorf("client.go was not regenerated:\n%s", got)
		}
	})

	t.Run("bad package", func(t *testing.T) {
		outDir := filepath.Join(t.TempDir(), "client")
		var stdout, stderr bytes.Buffer
		code := Main([]string{"gen", "client", "--spec", spec, "--out", outDir, "--package", "bad-name"}, &stdout, &stderr)
		if code != exitError {
			t.Fatalf("Main(gen client) = %d, want %d", code, exitError)
		}
		if !strings.Contains(stderr.String(), "not a valid Go identifier") {
			t.Errorf("stderr must explain the bad package:\n%s", stderr.String())
		}
		if _, err := os.Stat(filepath.Join(outDir, clientFileName)); err == nil {
			t.Error("client.go must not be written on a generation error")
		}
	})

	t.Run("out is a file", func(t *testing.T) {
		outPath := filepath.Join(t.TempDir(), "client")
		if err := os.WriteFile(outPath, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		var stdout, stderr bytes.Buffer
		if code := Main([]string{"gen", "client", "--spec", spec, "--out", outPath}, &stdout, &stderr); code != exitError {
			t.Fatalf("Main(gen client) = %d, want %d", code, exitError)
		}
		if !strings.Contains(stderr.String(), "is not a directory") {
			t.Errorf("stderr must explain the bad --out:\n%s", stderr.String())
		}
	})

	if err := GenClient(GenClientOptions{Spec: "  "}); err == nil {
		t.Fatal("GenClient without Spec: expected error")
	}
}

// TestGenMigration проверяет нумерацию 0001→0002, пару --down и учёт
// существующих файлов, включая .down.sql.
func TestGenMigration(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "migrations")
	var out, errOut bytes.Buffer

	if code := Main([]string{"gen", "migration", "init", "--dir", dir}, &out, &errOut); code != exitOK {
		t.Fatalf("Main(gen migration) = %d, stderr:\n%s", code, errOut.String())
	}
	first := filepath.Join(dir, "0001_init.sql")
	body := readFile(t, first)
	for _, want := range []string{"-- 0001_init.sql", "sha256"} {
		if !strings.Contains(body, want) {
			t.Errorf("0001_init.sql: %q not found:\n%s", want, body)
		}
	}
	if !strings.Contains(out.String(), first) {
		t.Errorf("report must mention %s:\n%s", first, out.String())
	}

	out.Reset()
	errOut.Reset()
	if code := Main([]string{"gen", "migration", "add_users", "--dir", dir}, &out, &errOut); code != exitOK {
		t.Fatalf("Main(gen migration) = %d, stderr:\n%s", code, errOut.String())
	}
	readFile(t, filepath.Join(dir, "0002_add_users.sql"))

	out.Reset()
	errOut.Reset()
	if code := Main([]string{"gen", "migration", "audit", "--dir", dir, "--down"}, &out, &errOut); code != exitOK {
		t.Fatalf("Main(gen migration --down) = %d, stderr:\n%s", code, errOut.String())
	}
	readFile(t, filepath.Join(dir, "0003_audit.sql"))
	down := filepath.Join(dir, "0003_audit.down.sql")
	downBody := readFile(t, down)
	for _, want := range []string{"-- 0003_audit.down.sql", "0003_audit.sql", "откат"} {
		if !strings.Contains(downBody, want) {
			t.Errorf("0003_audit.down.sql: %q not found:\n%s", want, downBody)
		}
	}
	if !strings.Contains(out.String(), down) {
		t.Errorf("report must mention %s:\n%s", down, out.String())
	}

	// Нумерация идёт по максимуму существующих файлов, а не по количеству.
	manual := filepath.Join(dir, "0010_manual.sql")
	if err := os.WriteFile(manual, []byte("SELECT 10;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := GenMigration(GenMigrationOptions{Name: "late", Dir: dir}); err != nil {
		t.Fatalf("GenMigration: %v", err)
	}
	readFile(t, filepath.Join(dir, "0011_late.sql"))

	t.Run("default directory", func(t *testing.T) {
		workDir := t.TempDir()
		t.Chdir(workDir)
		var stdout, stderr bytes.Buffer
		if code := Main([]string{"gen", "migration", "boot"}, &stdout, &stderr); code != exitOK {
			t.Fatalf("Main(gen migration) = %d, stderr:\n%s", code, stderr.String())
		}
		readFile(t, filepath.Join(workDir, "migrations", "0001_boot.sql"))
	})

	t.Run("invalid names", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "migrations")
		for _, name := range []string{"", "bad name", "../evil", "a/b", "init.down", strings.Repeat("x", maxMigrationName+1)} {
			if err := GenMigration(GenMigrationOptions{Name: name, Dir: dir}); err == nil {
				t.Errorf("GenMigration(%q): expected error", name)
			}
		}
		if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("nothing must be created on validation errors, stat = %v", err)
		}
	})

	t.Run("no room for the next version", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "9999_last.sql"), []byte("SELECT 1;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		err := GenMigration(GenMigrationOptions{Name: "next", Dir: dir})
		if err == nil || !strings.Contains(err.Error(), "four digits") {
			t.Fatalf("GenMigration = %v, want a four-digit error", err)
		}
	})

	t.Run("existing file is kept", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "0001_init.sql")
		if err := os.WriteFile(path, []byte("-- keep\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := writeExclusive(path, "-- new\n"); err == nil || !strings.Contains(err.Error(), "already exists") {
			t.Fatalf("writeExclusive = %v, want already exists", err)
		}
		if got := readFile(t, path); got != "-- keep\n" {
			t.Fatalf("existing file was overwritten:\n%s", got)
		}
	})

	t.Run("dir is a file", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "migrations")
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := GenMigration(GenMigrationOptions{Name: "init", Dir: path}); err == nil {
			t.Fatal("GenMigration over a file: expected error")
		}
	})
}

// TestGenDispatch проверяет маршрутизацию gen и коды выхода.
func TestGenDispatch(t *testing.T) {
	var stdout, stderr bytes.Buffer

	if code := Main([]string{"gen"}, &stdout, &stderr); code != exitUsage {
		t.Fatalf("Main(gen) = %d, want %d", code, exitUsage)
	}
	if !strings.Contains(stderr.String(), "a kind is required") {
		t.Errorf("stderr must explain the missing kind:\n%s", stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	if code := Main([]string{"gen", "route"}, &stdout, &stderr); code != exitUsage {
		t.Fatalf("Main(gen route) = %d, want %d", code, exitUsage)
	}
	if !strings.Contains(stderr.String(), `unknown kind "route"`) {
		t.Errorf("stderr must report the unknown kind:\n%s", stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	if code := Main([]string{"gen", "help"}, &stdout, &stderr); code != exitOK {
		t.Fatalf("Main(gen help) = %d, want %d", code, exitOK)
	}
	for _, kind := range []string{"module", "client", "migration"} {
		if !strings.Contains(stdout.String(), kind) {
			t.Errorf("gen help must mention %q:\n%s", kind, stdout.String())
		}
	}

	stdout.Reset()
	if code := Main([]string{"gen", "module", "--help"}, &stdout, &stderr); code != exitOK {
		t.Fatalf("Main(gen module --help) = %d, want %d", code, exitOK)
	}
	if !strings.Contains(stdout.String(), "usage: flecta gen module") {
		t.Errorf("module help is missing:\n%s", stdout.String())
	}

	stderr.Reset()
	if code := Main([]string{"gen", "module"}, &stdout, &stderr); code != exitUsage {
		t.Fatalf("Main(gen module) = %d, want %d", code, exitUsage)
	}
	if !strings.Contains(stderr.String(), "module name is required") {
		t.Errorf("stderr must explain the missing name:\n%s", stderr.String())
	}

	stdout.Reset()
	if code := Main([]string{"help"}, &stdout, &stderr); code != exitOK {
		t.Fatalf("Main(help) = %d, want %d", code, exitOK)
	}
	if !strings.Contains(stdout.String(), "gen <kind>") {
		t.Errorf("top-level help must mention gen:\n%s", stdout.String())
	}
}

// TestGenFlags проверяет общий разбор флагов gen-команд.
func TestGenFlags(t *testing.T) {
	var force bool
	var dir string
	set := func() flagSet {
		force, dir = false, "."
		return flagSet{
			bools:   map[string]*bool{"force": &force},
			strings: map[string]*string{"dir": &dir},
		}
	}

	pos, help, err := parseFlags([]string{"widget", "--dir", "x", "--force"}, set())
	if err != nil || help {
		t.Fatalf("parseFlags: help=%v, err=%v", help, err)
	}
	if len(pos) != 1 || pos[0] != "widget" {
		t.Errorf("positional = %v, want [widget]", pos)
	}
	if dir != "x" || !force {
		t.Errorf("dir=%q force=%v, want x/true", dir, force)
	}

	pos, _, err = parseFlags([]string{"--dir=y", "--force=false", "widget"}, set())
	if err != nil {
		t.Fatalf("parseFlags: %v", err)
	}
	if len(pos) != 1 || pos[0] != "widget" || dir != "y" || force {
		t.Errorf("got pos=%v dir=%q force=%v, want [widget] y false", pos, dir, force)
	}

	pos, _, err = parseFlags([]string{"--", "--force"}, set())
	if err != nil || len(pos) != 1 || pos[0] != "--force" || force {
		t.Errorf("after --: pos=%v force=%v err=%v", pos, force, err)
	}

	for _, arg := range []string{"-h", "--help"} {
		if _, help, err := parseFlags([]string{arg}, set()); err != nil || !help {
			t.Errorf("%s: help=%v, err=%v", arg, help, err)
		}
	}

	for _, args := range [][]string{{"--nope"}, {"--dir"}, {"--force=maybe"}} {
		if _, _, err := parseFlags(args, set()); err == nil {
			t.Errorf("%v: expected error", args)
		}
	}
}
