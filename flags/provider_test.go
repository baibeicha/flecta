package flags

import (
	"context"
	"testing"
)

func TestConfigProvider(t *testing.T) {
	ctx := context.Background()
	src := map[string]any{
		"Debug":   true,
		"timeout": 30,
		"Name":    "svc",
		"":        "ignore",
	}
	p := NewConfig(src)

	if !p.Bool(ctx, "debug", false) {
		t.Fatal("Bool(debug) = false, want true")
	}
	if !p.Bool(ctx, "DEBUG", false) {
		t.Fatal("Bool(DEBUG): регистр ключа не должен влиять")
	}
	if got := p.String(ctx, "name", "def"); got != "svc" {
		t.Fatalf("String(name) = %q, want svc", got)
	}
	if got := p.Int(ctx, "timeout", 0); got != 30 {
		t.Fatalf("Int(timeout) = %d, want 30", got)
	}

	// Отсутствующий, пустой и пробельный ключи — def.
	if !p.Bool(ctx, "missing", true) {
		t.Fatal("Bool(missing) должен вернуть def")
	}
	if got := p.String(ctx, "missing", "def"); got != "def" {
		t.Fatalf("String(missing) = %q, want def", got)
	}
	if got := p.Int(ctx, "missing", 7); got != 7 {
		t.Fatalf("Int(missing) = %d, want def 7", got)
	}
	if got := p.String(ctx, "", "def"); got != "def" {
		t.Fatalf(`String("") = %q, want def`, got)
	}
	if got := p.String(ctx, "   ", "def"); got != "def" {
		t.Fatalf("String(пробелы) = %q, want def", got)
	}

	all := p.All(ctx)
	if len(all) != 3 {
		t.Fatalf("All = %#v, want 3 ключа (пустой отброшен)", all)
	}
	if all["debug"] != true || all["timeout"] != 30 || all["name"] != "svc" {
		t.Fatalf("All = %#v", all)
	}
	if _, ok := all[""]; ok {
		t.Fatalf("пустой ключ попал в All: %#v", all)
	}

	// Снапшот: изменения исходной карты не видны.
	src["Name"] = "changed"
	src["new"] = 1
	if got := p.String(ctx, "name", ""); got != "svc" {
		t.Fatalf("снапшот изменился: %q", got)
	}
	if _, ok := p.All(ctx)["new"]; ok {
		t.Fatal("новый ключ исходной карты попал в снапшот")
	}

	// All возвращает копию.
	all["name"] = "mutated"
	if got := p.All(ctx)["name"]; got != "svc" {
		t.Fatalf("All вернул внутреннюю карту: %q", got)
	}
}

func TestConfigProviderConversions(t *testing.T) {
	ctx := context.Background()
	p := NewConfig(map[string]any{
		"s_true":   "TRUE",
		"s_false":  "0",
		"numstr":   "8",
		"zero":     0,
		"integral": 2.0,
		"frac":     2.5,
		"bad":      "abc",
		"bytes":    []byte("raw"),
		"yes":      true,
	})

	if !p.Bool(ctx, "s_true", false) {
		t.Fatal(`Bool("TRUE") = false, want true`)
	}
	if p.Bool(ctx, "s_false", true) {
		t.Fatal(`Bool("0") = true, want false`)
	}
	if !p.Bool(ctx, "numstr", false) {
		t.Fatal(`Bool("8") = false, want true: ненулевое число в строке`)
	}
	if got := p.Int(ctx, "numstr", 0); got != 8 {
		t.Fatalf(`Int("8") = %d, want 8`, got)
	}
	if p.Bool(ctx, "zero", true) {
		t.Fatal("Bool(0) = true, want false")
	}
	if got := p.Int(ctx, "integral", 0); got != 2 {
		t.Fatalf("Int(2.0) = %d, want 2", got)
	}
	if got := p.Int(ctx, "frac", 9); got != 9 {
		t.Fatalf("Int(2.5) = %d, want def 9", got)
	}
	if got := p.Int(ctx, "bad", 9); got != 9 {
		t.Fatalf(`Int("abc") = %d, want def 9`, got)
	}
	if got := p.Int(ctx, "yes", 9); got != 9 {
		t.Fatalf("Int(bool) = %d, want def 9", got)
	}
	if got := p.String(ctx, "bytes", ""); got != "raw" {
		t.Fatalf("String([]byte) = %q, want raw", got)
	}
	if got := p.String(ctx, "integral", ""); got != "2" {
		t.Fatalf("String(2.0) = %q, want 2", got)
	}
	if got := p.String(ctx, "yes", ""); got != "true" {
		t.Fatalf("String(true) = %q, want true", got)
	}
}

func TestConfigProviderNilMap(t *testing.T) {
	ctx := context.Background()
	p := NewConfig(nil)

	if got := p.All(ctx); len(got) != 0 {
		t.Fatalf("All = %v, want пусто", got)
	}
	if !p.Bool(ctx, "x", true) {
		t.Fatal("Bool(x) должен вернуть def")
	}
	if got := p.Int(ctx, "", 4); got != 4 {
		t.Fatalf("Int(\"\") = %d, want def 4", got)
	}
}
