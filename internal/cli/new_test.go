package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestNewProject проверяет состав скаффолда, отказ на непустом каталоге
// без --force и успешную перезапись с --force.
func TestNewProject(t *testing.T) {
	parent := t.TempDir()
	var out bytes.Buffer
	opts := NewOptions{Name: "demo", Dir: parent, Stdout: &out}

	if err := NewProject(opts); err != nil {
		t.Fatalf("NewProject: %v", err)
	}

	root := filepath.Join(parent, "demo")
	want := map[string][]string{
		"go.mod": {
			"module demo",
			"go 1.27",
			"require github.com/baibeicha/flecta " + DefaultFlectaVersion,
		},
		"main.go": {
			"package main",
			"web.Enable()",
			"health.Enable()",
			`r.GET("/hello"`,
			"lifecycle.Run(app)",
		},
		"config.yaml": {
			"flecta:",
			"  http:",
			`addr: ":8080"`,
			"  log:",
			"level: info",
			"  health:",
			"live_path: /healthz",
			"ready_path: /readyz",
		},
		"Dockerfile": {
			"FROM golang:1.27",
			"AS build",
			"CGO_ENABLED=0",
			"FROM alpine",
			"COPY --from=build",
		},
		"README.md":  {"# demo", "go run .", "/hello"},
		".gitignore": {"/bin/", ".env"},
		"Makefile": {
			"run:",
			"\t$(GO) run .",
			"test:",
			"\t$(GO) test ./... -count=1",
			"build:",
			"CGO_ENABLED=0 $(GO) build",
		},
	}
	for name, snippets := range want {
		body, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		for _, snippet := range snippets {
			if !strings.Contains(string(body), snippet) {
				t.Errorf("%s: %q not found in\n%s", name, snippet, body)
			}
		}
	}

	// Без --local replace не пишется.
	gomod, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(gomod), "replace ") {
		t.Errorf("go.mod must not contain replace:\n%s", gomod)
	}

	if !strings.Contains(out.String(), "created project in") {
		t.Errorf("report must mention the created project, got:\n%s", out.String())
	}

	// Повтор без --force запрещён.
	if err := NewProject(opts); err == nil {
		t.Fatal("second NewProject without --force: expected error")
	}

	// С --force файлы перезаписываются.
	opts.Force = true
	if err := NewProject(opts); err != nil {
		t.Fatalf("NewProject with --force: %v", err)
	}
	if body, err := os.ReadFile(filepath.Join(root, "go.mod")); err != nil {
		t.Fatal(err)
	} else if !strings.Contains(string(body), "module demo") {
		t.Errorf("go.mod lost its content after --force:\n%s", body)
	}
}

// TestNewProjectLocal проверяет --module и --local (replace на локальный путь).
func TestNewProjectLocal(t *testing.T) {
	parent := t.TempDir()
	checkout := filepath.Join(parent, "flecta-checkout")
	if err := os.Mkdir(checkout, 0o755); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	err := NewProject(NewOptions{
		Name:   "api",
		Dir:    parent,
		Module: "example.com/team/api",
		Local:  checkout,
		Stdout: &out,
	})
	if err != nil {
		t.Fatalf("NewProject: %v", err)
	}

	root := filepath.Join(parent, "api")
	gomod, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"module example.com/team/api",
		"replace github.com/baibeicha/flecta => " + filepath.ToSlash(checkout),
	} {
		if !strings.Contains(string(gomod), want) {
			t.Errorf("%q not found in go.mod:\n%s", want, gomod)
		}
	}

	main, err := os.ReadFile(filepath.Join(root, "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(main), "hello from api") {
		t.Errorf("main.go must mention the project name:\n%s", main)
	}
}

// TestNewProjectValidation проверяет отказ на плохих именах, путях модуля
// и отсутствующем --local, не создавая при этом ни одного файла.
func TestNewProjectValidation(t *testing.T) {
	parent := t.TempDir()
	cases := []struct {
		name string
		opts NewOptions
	}{
		{"empty name", NewOptions{Dir: parent}},
		{"space in name", NewOptions{Name: "bad name", Dir: parent}},
		{"path traversal", NewOptions{Name: "../evil", Dir: parent}},
		{"dot", NewOptions{Name: ".", Dir: parent}},
		{"slash", NewOptions{Name: "x/y", Dir: parent}},
		{"too long", NewOptions{Name: strings.Repeat("n", maxProjectName+1), Dir: parent}},
		{"bad module", NewOptions{Name: "demo", Dir: parent, Module: "bad module"}},
		{"absolute module", NewOptions{Name: "demo", Dir: parent, Module: "/abs"}},
		{"missing local", NewOptions{Name: "demo", Dir: parent, Local: filepath.Join(parent, "missing")}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := NewProject(tc.opts); err == nil {
				t.Fatalf("%+v: expected error", tc.opts)
			}
		})
	}

	entries, err := os.ReadDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("nothing must be written on validation errors, got %v", names)
	}
}

// TestParseNewArgs проверяет порядок имени и флагов.
func TestParseNewArgs(t *testing.T) {
	cases := []struct {
		args []string
		opts NewOptions
	}{
		{[]string{"demo"}, NewOptions{Name: "demo", Dir: "."}},
		{[]string{"demo", "--force"}, NewOptions{Name: "demo", Dir: ".", Force: true}},
		{[]string{"--force", "demo"}, NewOptions{Name: "demo", Dir: ".", Force: true}},
		{[]string{"demo", "--dir", "x", "--module", "m", "--local", "l"},
			NewOptions{Name: "demo", Dir: "x", Module: "m", Local: "l"}},
		{[]string{"demo", "--dir=x", "--force=false"},
			NewOptions{Name: "demo", Dir: "x"}},
	}
	for _, tc := range cases {
		got, help, err := parseNewArgs(tc.args)
		if err != nil || help {
			t.Fatalf("%v: got (help=%v, err=%v)", tc.args, help, err)
		}
		if got != tc.opts {
			t.Errorf("%v: got %+v, want %+v", tc.args, got, tc.opts)
		}
	}

	if _, help, err := parseNewArgs([]string{"--help"}); err != nil || !help {
		t.Errorf("--help: got (help=%v, err=%v)", help, err)
	}
	for _, args := range [][]string{{}, {"a", "b"}, {"--nope", "demo"}, {"demo", "--dir"}} {
		if _, _, err := parseNewArgs(args); err == nil {
			t.Errorf("%v: expected error", args)
		}
	}
}
