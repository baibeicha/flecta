package flags

import (
	"context"
	"reflect"
	"testing"
)

func TestEnvProviderDefaultPrefix(t *testing.T) {
	t.Setenv("FLECTA_FLAG_DEBUG", "true")
	t.Setenv("FLECTA_FLAG_WORKERS", "8")
	t.Setenv("FLECTA_FLAG_NAME", "svc")
	t.Setenv("FLECTA_FLAG_OFF", "0")

	ctx := context.Background()
	p := NewEnv("")

	if !p.Bool(ctx, "debug", false) {
		t.Fatal("Bool(debug) = false, want true")
	}
	if !p.Bool(ctx, "DEBUG", false) {
		t.Fatal("Bool(DEBUG): регистр ключа не должен влиять")
	}
	if got := p.Int(ctx, "workers", 0); got != 8 {
		t.Fatalf("Int(workers) = %d, want 8", got)
	}
	if got := p.String(ctx, "name", ""); got != "svc" {
		t.Fatalf("String(name) = %q, want svc", got)
	}
	if p.Bool(ctx, "off", true) {
		t.Fatal("Bool(off) = true, want false из FLECTA_FLAG_OFF=0")
	}

	// Отсутствующий и пустой ключи — def.
	if !p.Bool(ctx, "missing", true) {
		t.Fatal("Bool(missing) должен вернуть def")
	}
	if got := p.Int(ctx, "missing", 5); got != 5 {
		t.Fatalf("Int(missing) = %d, want def 5", got)
	}
	if got := p.String(ctx, "", "def"); got != "def" {
		t.Fatalf(`String("") = %q, want def`, got)
	}
}

func TestEnvValueParsing(t *testing.T) {
	const prefix = "FLTEST_PARSE"
	t.Setenv(prefix+"_T", "TRUE")
	t.Setenv(prefix+"_F", "False")
	t.Setenv(prefix+"_ONE", "1")
	t.Setenv(prefix+"_ZERO", "0")
	t.Setenv(prefix+"_NEG", "-12")
	t.Setenv(prefix+"_SPACED", " 7 ")
	t.Setenv(prefix+"_FLOAT", "3.5")
	t.Setenv(prefix+"_TEXT", "hello world")
	t.Setenv(prefix+"_EMPTY", "")

	p := NewEnv(prefix)
	want := map[string]any{
		"t":      true,
		"f":      false,
		"one":    1, // числа остаются int: Bool всё равно прочитает их как true
		"zero":   0,
		"neg":    -12,
		"spaced": 7,
		"float":  "3.5",
		"text":   "hello world",
		"empty":  "",
	}
	if got := p.All(context.Background()); !reflect.DeepEqual(got, want) {
		t.Fatalf("All:\n got %#v\nwant %#v", got, want)
	}

	ctx := context.Background()
	if !p.Bool(ctx, "one", false) {
		t.Fatal(`Bool("1") = false, want true`)
	}
	if got := p.Int(ctx, "one", 0); got != 1 {
		t.Fatalf(`Int("1") = %d, want 1`, got)
	}
	if got := p.String(ctx, "one", ""); got != "1" {
		t.Fatalf(`String("1") = %q, want 1`, got)
	}
	if p.Bool(ctx, "zero", true) {
		t.Fatal(`Bool("0") = true, want false`)
	}
	if got := p.Int(ctx, "neg", 0); got != -12 {
		t.Fatalf("Int(-12) = %d, want -12", got)
	}
	if got := p.String(ctx, "float", ""); got != "3.5" {
		t.Fatalf("String(3.5) = %q, want 3.5", got)
	}
}

func TestEnvCustomPrefixIsolation(t *testing.T) {
	t.Setenv("FLTEST_APP_DEBUG", "1")
	t.Setenv("FLECTA_FLAG_DEBUG", "0")

	p := NewEnv("FLTEST_APP")
	ctx := context.Background()

	if !p.Bool(ctx, "debug", false) {
		t.Fatal("Bool(debug) = false, want true из FLTEST_APP_DEBUG=1")
	}
	all := p.All(ctx)
	if len(all) != 1 || all["debug"] != 1 {
		t.Fatalf("All = %#v, want только debug из префикса FLTEST_APP_", all)
	}
}

func TestEnvPrefixNormalization(t *testing.T) {
	t.Setenv("FLTEST_NORM_DEBUG", "true")

	ctx := context.Background()
	for _, prefix := range []string{"FLTEST_NORM", "FLTEST_NORM_", "fltest_norm", " fltest_norm "} {
		if p := NewEnv(prefix); !p.Bool(ctx, "debug", false) {
			t.Fatalf("префикс %q: Bool(debug) = false", prefix)
		}
	}
}

func TestEnvReadsLive(t *testing.T) {
	p := NewEnv("FLTEST_LIVE")
	ctx := context.Background()

	if !p.Bool(ctx, "debug", true) {
		t.Fatal("до установки переменной ожидался def")
	}
	t.Setenv("FLTEST_LIVE_DEBUG", "true")
	if !p.Bool(ctx, "debug", false) {
		t.Fatal("значение окружения не прочитано после Setenv")
	}
	if _, ok := p.All(ctx)["debug"]; !ok {
		t.Fatal("debug отсутствует в All")
	}
}

func TestEnvSkipsPrefixOnlyVariable(t *testing.T) {
	t.Setenv("FLTEST_ONLY_", "orphan")

	p := NewEnv("FLTEST_ONLY")
	if got := p.All(context.Background()); len(got) != 0 {
		t.Fatalf("All = %#v, want пусто: имя без ключа пропускается", got)
	}
	if got := p.String(context.Background(), "", "def"); got != "def" {
		t.Fatalf(`String("") = %q, want def`, got)
	}
}

// TestEnvTypedCoercion проверяет, что одно и то же значение окружения
// читается под запрошенный тип: "1" — это и Bool(true), и Int(1), и String("1").
func TestEnvTypedCoercion(t *testing.T) {
	const prefix = "FLTEST_TYPED"
	t.Setenv(prefix+"_NUM", "1")
	t.Setenv(prefix+"_COUNT", "8")
	t.Setenv(prefix+"_FLAG", "true")
	t.Setenv(prefix+"_RATE", "2.5")

	p := NewEnv(prefix)
	ctx := context.Background()

	if got := p.Int(ctx, "num", 0); got != 1 {
		t.Fatalf("Int(1) = %d, want 1", got)
	}
	if !p.Bool(ctx, "num", false) {
		t.Fatal("Bool(1) = false, want true")
	}
	if got := p.String(ctx, "num", ""); got != "1" {
		t.Fatalf(`String(1) = %q, want 1`, got)
	}

	if !p.Bool(ctx, "count", false) {
		t.Fatal("Bool(8) = false, want true: ненулевое число — true")
	}
	if got := p.Int(ctx, "count", 0); got != 8 {
		t.Fatalf("Int(8) = %d, want 8", got)
	}

	if !p.Bool(ctx, "flag", false) {
		t.Fatal("Bool(true) = false, want true")
	}
	if got := p.Int(ctx, "flag", 9); got != 9 {
		t.Fatalf(`Int("true") = %d, want def 9`, got)
	}
	if got := p.Int(ctx, "rate", 9); got != 9 {
		t.Fatalf(`Int("2.5") = %d, want def 9`, got)
	}
	if got := p.String(ctx, "rate", ""); got != "2.5" {
		t.Fatalf(`String("2.5") = %q, want 2.5`, got)
	}
}

// TestEnvOverridesLowerProvider — окружение, объявленное после конфига,
// перекрывает его, а Set перекрывает окружение.
func TestEnvOverridesLowerProvider(t *testing.T) {
	const prefix = "FLTEST_PRIO"
	t.Setenv(prefix+"_DEBUG", "1")
	t.Setenv(prefix+"_WORKERS", "7")

	f := New(
		NewConfig(map[string]any{"debug": false, "workers": 3, "name": "svc"}),
		NewEnv(prefix),
	)
	ctx := context.Background()

	if !f.Bool(ctx, "debug", false) {
		t.Fatal("Bool(debug) = false, want true: окружение выше конфига")
	}
	if got := f.Int(ctx, "workers", 0); got != 7 {
		t.Fatalf("Int(workers) = %d, want 7 из окружения", got)
	}
	if got := f.String(ctx, "name", ""); got != "svc" {
		t.Fatalf("String(name) = %q, want svc из конфига", got)
	}

	f.Set("debug", false)
	if f.Bool(ctx, "debug", true) {
		t.Fatal("Set(false) должен перекрывать окружение")
	}
}
