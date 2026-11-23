package flags

import (
	"context"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"
)

func TestDefaultsAndEmptyKey(t *testing.T) {
	ctx := context.Background()
	f := New(NewConfig(map[string]any{}))

	for _, key := range []string{"missing", "", "   "} {
		if !f.Bool(ctx, key, true) {
			t.Fatalf("Bool(%q) должен вернуть def", key)
		}
		if got := f.String(ctx, key, "def"); got != "def" {
			t.Fatalf("String(%q) = %q, want def", key, got)
		}
		if got := f.Int(ctx, key, 7); got != 7 {
			t.Fatalf("Int(%q) = %d, want def 7", key, got)
		}
	}
}

func TestPriorityLastProviderWins(t *testing.T) {
	ctx := context.Background()
	low := NewConfig(map[string]any{"a": "low", "b": "low", "flag": true, "n": 1})
	high := NewConfig(map[string]any{"a": "high", "flag": false, "empty": ""})

	f := New(low, high)
	if got := f.String(ctx, "a", ""); got != "high" {
		t.Fatalf("String(a) = %q, want high", got)
	}
	if got := f.String(ctx, "b", ""); got != "low" {
		t.Fatalf("String(b) = %q, want low", got)
	}
	if got := f.Int(ctx, "n", 0); got != 1 {
		t.Fatalf("Int(n) = %d, want 1", got)
	}

	// Значение верхнего слоя перекрывает нижний, даже если оно false/пустое.
	if f.Bool(ctx, "flag", true) {
		t.Fatal("false из верхнего провайдера должно перекрывать true из нижнего")
	}
	if got := f.String(ctx, "empty", "def"); got != "" {
		t.Fatalf("String(empty) = %q, want пустую строку из верхнего слоя", got)
	}
}

func TestSetOverridesAllProviders(t *testing.T) {
	ctx := context.Background()
	f := New(NewConfig(map[string]any{"a": 1, "b": true}))

	f.Set("A", 5)
	if got := f.Int(ctx, "a", 0); got != 5 {
		t.Fatalf("после Set Int(a) = %d, want 5", got)
	}
	if got := f.String(ctx, "A", ""); got != "5" {
		t.Fatalf("String(A) = %q, want 5", got)
	}

	f.Set("b", "false")
	if f.Bool(ctx, "b", true) {
		t.Fatal("строковое false из Set должно давать false")
	}

	// nil снимает оверрайд и снова открывает провайдер.
	f.Set("b", nil)
	if !f.Bool(ctx, "b", false) {
		t.Fatal("после снятия оверрайда должен быть виден провайдер")
	}
	if _, ok := f.All(ctx)["b"]; !ok {
		t.Fatal("после снятия оверрайда b должен приходить из провайдера")
	}

	// Пустой ключ игнорируется.
	f.Set("", 1)
	f.Set("  ", 2)
	if _, ok := f.All(ctx)[""]; ok {
		t.Fatal("пустой ключ не должен попадать в All")
	}
}

func TestSubscribeOnSet(t *testing.T) {
	ctx := context.Background()
	f := New()

	type event struct {
		key   string
		value any
	}
	var got []event
	f.Subscribe(func(key string, value any) { got = append(got, event{key, value}) })
	f.Subscribe(nil) // nil игнорируется

	f.Set("Debug", 1)
	f.Set("debug", 2)
	f.Set("", 3) // пустой ключ не уведомляет

	want := []event{{"debug", 1}, {"debug", 2}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("события: %#v, want %#v", got, want)
	}

	// nil-значение тоже уведомляет: подписчик видит снятие оверрайда.
	var removed bool
	f.Subscribe(func(key string, value any) { removed = key == "debug" && value == nil })
	f.Set("debug", nil)
	if !removed {
		t.Fatal("подписчик не получил уведомление о снятии оверрайда")
	}

	// Подписка не проигрывает историю.
	calls := 0
	f.Subscribe(func(string, any) { calls++ })
	if calls != 0 {
		t.Fatalf("подписчик получил %d старых событий", calls)
	}

	// Из подписчика можно снова вызывать Set и читать значения: блокировка
	// не удерживается во время уведомления.
	done := make(chan struct{})
	f.Subscribe(func(key string, value any) {
		if key != "outer" {
			return
		}
		f.Set("inner", 1)
		if got := f.Int(ctx, "inner", 0); got != 1 {
			t.Errorf("Int(inner) = %d, want 1", got)
		}
		close(done)
	})
	f.Set("outer", true)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("подписчик не завершился: похоже на дедлок")
	}
}

func TestAllMerge(t *testing.T) {
	ctx := context.Background()
	low := NewConfig(map[string]any{"a": 1, "b": 1})
	high := NewConfig(map[string]any{"b": 2, "c": 3, "": 4})
	f := New(low, high)
	f.Set("C", 30)

	want := map[string]any{"a": 1, "b": 2, "c": 30}
	if got := f.All(ctx); !reflect.DeepEqual(got, want) {
		t.Fatalf("All = %#v, want %#v", got, want)
	}

	// All — независимая копия.
	all := f.All(ctx)
	all["a"] = 100
	if got := f.All(ctx)["a"]; got != 1 {
		t.Fatalf("All вернул внутреннюю карту: a = %v", got)
	}

	if got := New().All(ctx); len(got) != 0 {
		t.Fatalf("All пустого Flags = %v, want пусто", got)
	}
}

func TestZeroValueUsable(t *testing.T) {
	ctx := context.Background()
	var f Flags

	if !f.Bool(ctx, "x", true) {
		t.Fatal("нулевой Flags должен возвращать def")
	}
	if got := f.All(ctx); len(got) != 0 {
		t.Fatalf("All = %v, want пусто", got)
	}
	f.Set("x", 1)
	if got := f.Int(ctx, "x", 0); got != 1 {
		t.Fatalf("Int(x) = %d, want 1", got)
	}
}

func TestFlagsNestedAsProvider(t *testing.T) {
	ctx := context.Background()
	inner := New(NewConfig(map[string]any{"a": 1, "b": "inner"}))
	inner.Set("a", 2)

	outer := New(inner, NewConfig(map[string]any{"b": "outer"}))
	if got := outer.Int(ctx, "a", 0); got != 2 {
		t.Fatalf("Int(a) = %d, want 2 из оверрайда вложенного Flags", got)
	}
	if got := outer.String(ctx, "b", ""); got != "outer" {
		t.Fatalf("String(b) = %q, want outer", got)
	}
}

func TestConcurrentAccess(t *testing.T) {
	ctx := context.Background()
	f := New(NewConfig(map[string]any{"flag": true, "base": "v"}))

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 100 {
				_ = f.Bool(ctx, "flag", false)
				_ = f.String(ctx, "base", "")
				_ = f.Int(ctx, "n", 0)
				_ = f.All(ctx)
			}
		}()
	}
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			key := fmt.Sprintf("k%d", i)
			for j := range 100 {
				f.Set(key, j)
				f.Subscribe(func(string, any) {})
			}
		}()
	}
	wg.Wait()

	if got := f.Int(ctx, "k0", -1); got != 99 {
		t.Fatalf("Int(k0) = %d, want 99", got)
	}
	if !f.Bool(ctx, "flag", false) {
		t.Fatal("Bool(flag) = false, want true из провайдера")
	}
}

// allProvider — сторонний Provider, отдающий значения только через All.
// Ключи намеренно в верхнем регистре и с пробелами: Flags обязан их
// нормализовать.
type allProvider map[string]any

func (p allProvider) Bool(context.Context, string, bool) bool       { return false }
func (p allProvider) String(context.Context, string, string) string { return "" }
func (p allProvider) Int(context.Context, string, int) int          { return 0 }

func (p allProvider) All(context.Context) map[string]any {
	out := make(map[string]any, len(p))
	for k, v := range p {
		out[k] = v
	}
	return out
}

func TestExternalProviderKeysNormalized(t *testing.T) {
	ctx := context.Background()
	f := New(allProvider{" Debug ": true, "WORKERS": "4", "Name": "svc"})

	if !f.Bool(ctx, "debug", false) {
		t.Fatal("Bool(debug) = false, want true из All стороннего провайдера")
	}
	if got := f.Int(ctx, "workers", 0); got != 4 {
		t.Fatalf("Int(workers) = %d, want 4 из строкового значения", got)
	}
	if got := f.String(ctx, "NAME", ""); got != "svc" {
		t.Fatalf("String(NAME) = %q, want svc", got)
	}

	want := map[string]any{"debug": true, "workers": "4", "name": "svc"}
	if got := f.All(ctx); !reflect.DeepEqual(got, want) {
		t.Fatalf("All = %#v, want %#v", got, want)
	}
}

func TestSubscribeConcurrentWithSet(t *testing.T) {
	f := New()

	var mu sync.Mutex
	calls := 0
	f.Subscribe(func(string, any) {
		mu.Lock()
		calls++
		mu.Unlock()
	})

	const goroutines, perGoroutine = 8, 50
	var wg sync.WaitGroup
	for i := range goroutines {
		wg.Add(1)
		go func() {
			defer wg.Done()
			key := fmt.Sprintf("k%d", i)
			for j := range perGoroutine {
				f.Set(key, j)
			}
		}()
	}
	wg.Wait()

	mu.Lock()
	got := calls
	mu.Unlock()
	if want := goroutines * perGoroutine; got != want {
		t.Fatalf("подписчик вызван %d раз, want %d", got, want)
	}
}
