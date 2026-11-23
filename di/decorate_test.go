package di_test

import (
	"context"
	"errors"
	"testing"

	"github.com/baibeicha/flecta/di"
)

type wrappedRepo struct{ Repo }

func TestDecorateConcrete(t *testing.T) {
	c := di.New()
	must(t, c.Provide(di.Provider{Ctor: NewEngine}))
	must(t, c.Decorate(di.Decorator{Fn: func(e *Engine) *Engine {
		e.Name += "-wrapped"
		return e
	}}))
	mustBuild(t, c)

	e, err := c.Resolve[*Engine]()
	must(t, err)
	if e.Name != "v8-wrapped" {
		t.Fatalf("decorated name: %q", e.Name)
	}
}

func TestDecorateChain(t *testing.T) {
	c := di.New()
	must(t, c.Provide(di.Provider{Ctor: NewEngine}))
	must(t, c.Decorate(di.Decorator{Fn: func(e *Engine) *Engine { e.Name += "-1"; return e }}))
	must(t, c.Decorate(di.Decorator{Fn: func(e *Engine) *Engine { e.Name += "-2"; return e }}))
	mustBuild(t, c)

	e, err := c.Resolve[*Engine]()
	must(t, err)
	if e.Name != "v8-1-2" {
		t.Fatalf("chain order: %q", e.Name)
	}
}

func TestDecorateInterface(t *testing.T) {
	c := di.New()
	must(t, c.Provide(di.Provider{Ctor: func() *Postgres { return &Postgres{} }}))
	must(t, c.Decorate(di.Decorator{Fn: func(r Repo) Repo { return wrappedRepo{Repo: r} }}))
	mustBuild(t, c)

	var r Repo
	must(t, c.ResolveInto(&r))
	if _, ok := r.(wrappedRepo); !ok {
		t.Fatalf("interface not decorated: %T", r)
	}

	raw, err := c.Resolve[*Postgres]()
	must(t, err)
	if _, ok := any(raw).(wrappedRepo); ok {
		t.Fatal("concrete key must stay undecorated")
	}
}

func TestDecorateMissing(t *testing.T) {
	c := di.New()
	must(t, c.Decorate(di.Decorator{Fn: func(e *Engine) *Engine { return e }}))

	err := c.Validate()
	if !errors.Is(err, di.ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestDecorateError(t *testing.T) {
	c := di.New()
	must(t, c.Provide(di.Provider{Ctor: NewEngine}))
	must(t, c.Decorate(di.Decorator{Fn: func(e *Engine) (*Engine, error) {
		return nil, errors.New("nope")
	}}))

	err := c.Build(context.Background())
	if !errors.Is(err, di.ErrBuild) {
		t.Fatalf("want ErrBuild, got %v", err)
	}
}

func TestDecoratePrivate(t *testing.T) {
	c := di.New()
	must(t, c.Provide(di.Provider{Ctor: NewEngine, Private: true, Pkg: "app/db"}))
	must(t, c.Decorate(di.Decorator{
		Fn:  func(e *Engine) *Engine { return e },
		Pkg: "app/http",
	}))

	err := c.Validate()
	if !errors.Is(err, di.ErrPrivate) {
		t.Fatalf("want ErrPrivate, got %v", err)
	}
}
