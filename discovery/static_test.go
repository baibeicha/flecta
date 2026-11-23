package discovery

import (
	"context"
	"errors"
	"testing"
)

func TestStaticResolve(t *testing.T) {
	services := map[string][]Instance{
		"users": {
			{Addr: "10.0.0.1:8080", Weight: 2, Metadata: map[string]string{"zone": "a"}},
			{Addr: "10.0.0.2:8080"},
		},
	}
	r := NewStatic(services)

	got, err := r.Resolve(context.Background(), "users")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if len(got) != 2 || got[0].Addr != "10.0.0.1:8080" || got[0].Weight != 2 {
		t.Fatalf("instances: %+v", got)
	}
	if got[0].Metadata["zone"] != "a" {
		t.Fatalf("metadata: %+v", got[0].Metadata)
	}
}

func TestStaticIsolation(t *testing.T) {
	services := map[string][]Instance{
		"users": {{Addr: "a:1", Metadata: map[string]string{"zone": "a"}}},
	}
	r := NewStatic(services)

	// Меняем исходную map и полученный результат — резолвер не должен
	// зависеть от внешних мутаций.
	services["users"][0].Addr = "mutated:1"
	got, err := r.Resolve(context.Background(), "users")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	got[0].Addr = "changed:1"
	got[0].Metadata["zone"] = "changed"

	got, err = r.Resolve(context.Background(), "users")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if got[0].Addr != "a:1" || got[0].Metadata["zone"] != "a" {
		t.Fatalf("resolver state leaked: %+v", got[0])
	}
}

func TestStaticNotFound(t *testing.T) {
	r := NewStatic(nil)
	_, err := r.Resolve(context.Background(), "missing")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestStaticEmptyService(t *testing.T) {
	r := NewStatic(map[string][]Instance{"users": {{Addr: "a:1"}}})
	_, err := r.Resolve(context.Background(), "")
	if !errors.Is(err, ErrInvalidService) {
		t.Fatalf("want ErrInvalidService, got %v", err)
	}
}

func TestStaticContextCanceled(t *testing.T) {
	r := NewStatic(map[string][]Instance{"users": {{Addr: "a:1"}}})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := r.Resolve(ctx, "users"); !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
}

func TestStaticWatchUnsupported(t *testing.T) {
	r := NewStatic(nil)
	err := r.Watch(context.Background(), "users", func([]Instance) {})
	if !errors.Is(err, ErrWatchUnsupported) {
		t.Fatalf("want ErrWatchUnsupported, got %v", err)
	}
}

func TestResolverFunc(t *testing.T) {
	var called bool
	var f ResolverFunc = func(_ context.Context, service string) ([]Instance, error) {
		called = true
		return []Instance{{Addr: service + ":1"}}, nil
	}

	got, err := f.Resolve(context.Background(), "users")
	if err != nil || !called || got[0].Addr != "users:1" {
		t.Fatalf("got=%+v err=%v called=%v", got, err, called)
	}
	if err := f.Watch(context.Background(), "users", func([]Instance) {}); !errors.Is(err, ErrWatchUnsupported) {
		t.Fatalf("want ErrWatchUnsupported, got %v", err)
	}

	var nilFn ResolverFunc
	if _, err := nilFn.Resolve(context.Background(), "users"); err == nil {
		t.Fatal("nil ResolverFunc must return an error")
	}
}
