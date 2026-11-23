package flags_test

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/flags"
)

// build собирает приложение из глобального реестра, куда flags.Enable кладёт
// секцию и компонент; закрытие регистрируется в Cleanup.
func build(t *testing.T, items ...any) *flecta.App {
	t.Helper()
	all := []any{flecta.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))}
	app := flecta.New(append(all, items...)...)
	if err := app.Build(context.Background()); err != nil {
		t.Fatalf("build: %v", err)
	}
	t.Cleanup(func() { _ = app.Close(context.Background()) })
	return app
}

func resolveFlags(t *testing.T, app *flecta.App) *flags.Flags {
	t.Helper()
	f, err := app.Container().Resolve[*flags.Flags]()
	if err != nil {
		t.Fatalf("resolve *flags.Flags: %v", err)
	}
	return f
}

func TestEnableConfiguredSection(t *testing.T) {
	flags.Enable()
	flags.Enable() // идемпотентность: повторная регистрация не ломает сборку

	ctx := context.Background()
	app := build(t,
		flecta.Set("flecta.flags.values.debug", true),
		flecta.Set("flecta.flags.values.workers", 4),
		flecta.Set("flecta.flags.values.ratio", 1.5),
	)
	f := resolveFlags(t, app)

	if !f.Bool(ctx, "debug", false) {
		t.Fatal("Bool(debug) = false, want true из секции flecta.flags")
	}
	if got := f.Int(ctx, "workers", 0); got != 4 {
		t.Fatalf("Int(workers) = %d, want 4", got)
	}
	if got := f.String(ctx, "ratio", ""); got != "1.5" {
		t.Fatalf("String(ratio) = %q, want 1.5", got)
	}
	if got := f.String(ctx, "missing", "def"); got != "def" {
		t.Fatalf("String(missing) = %q, want def", got)
	}

	// Set поверх секции работает и на собранном из контейнера Flags.
	f.Set("workers", 8)
	if got := f.Int(ctx, "workers", 0); got != 8 {
		t.Fatalf("Int(workers) после Set = %d, want 8", got)
	}
}

func TestEnableFromConfigFile(t *testing.T) {
	flags.Enable()

	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"flecta":{"flags":{"values":{"debug":true,"workers":6}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	app := build(t, flecta.WithConfig(path))
	f := resolveFlags(t, app)

	ctx := context.Background()
	if !f.Bool(ctx, "debug", false) {
		t.Fatal("Bool(debug) = false, want true из config.json")
	}
	if got := f.Int(ctx, "workers", 0); got != 6 {
		t.Fatalf("Int(workers) = %d, want 6", got)
	}
}

func TestEnableSectionValuesWiring(t *testing.T) {
	flags.Enable()

	// Секция подменяется готовой: проверяется связка Section.Values → *Flags,
	// включая строковые значения.
	app := build(t, flecta.Mock[*flags.Section](&flags.Section{
		Values: map[string]any{"Name": "svc", "debug": true},
	}))
	f := resolveFlags(t, app)

	ctx := context.Background()
	if got := f.String(ctx, "name", ""); got != "svc" {
		t.Fatalf("String(name) = %q, want svc из Section.Values", got)
	}
	if !f.Bool(ctx, "debug", false) {
		t.Fatal("Bool(debug) = false, want true из Section.Values")
	}
}

func TestEnableDefaultsWithoutValues(t *testing.T) {
	flags.Enable()

	ctx := context.Background()
	app := build(t)
	f := resolveFlags(t, app)

	if f.Bool(ctx, "debug", false) {
		t.Fatal("пустая секция: Bool(debug) = true")
	}
	if !f.Bool(ctx, "debug", true) {
		t.Fatal("def не проброшен при пустой секции")
	}
	if got := f.Int(ctx, "workers", 3); got != 3 {
		t.Fatalf("Int(workers) = %d, want def 3", got)
	}
	if got := f.String(ctx, "name", "def"); got != "def" {
		t.Fatalf("String(name) = %q, want def", got)
	}
	if got := f.All(ctx); len(got) != 0 {
		t.Fatalf("All = %v, want пусто", got)
	}
}
