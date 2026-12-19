package di_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/baibeicha/flecta/di"
)

// ─── фикстуры ──────────────────────────────────────────────────────────────

type Engine struct{ Name string }

func NewEngine() *Engine { return &Engine{Name: "v8"} }

type Car struct{ Engine *Engine }

func NewCar(e *Engine) *Car { return &Car{Engine: e} }

type Repo interface{ Find() string }

type Postgres struct{}

func (*Postgres) Find() string { return "pg" }

type Memory struct{}

func (*Memory) Find() string { return "mem" }

type Service struct{ Repo Repo }

func NewService(r Repo) *Service { return &Service{Repo: r} }

type Handler interface{ Handle() string }

type H1 struct{}

func (*H1) Handle() string { return "h1" }

type H2 struct{}

func (*H2) Handle() string { return "h2" }

type Multi struct{ Handlers []Handler }

func NewMulti(hs []Handler) *Multi { return &Multi{Handlers: hs} }

type A struct{}

type B struct{}

func NewA(b *B) *A { return &A{} }

func NewB(a *A) *B { return &B{} }

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func mustBuild(t *testing.T, c *di.Container) {
	t.Helper()
	must(t, c.Build(context.Background()))
	t.Cleanup(func() { _ = c.Close(context.Background()) })
}

// ─── базовые сценарии ──────────────────────────────────────────────────────

func TestProvideAndResolve(t *testing.T) {
	c := di.New()
	must(t, c.Provide(di.Provider{Ctor: NewEngine}))
	must(t, c.Provide(di.Provider{Ctor: NewCar}))
	mustBuild(t, c)

	car, err := c.Resolve[*Car]()
	must(t, err)
	if car.Engine == nil || car.Engine.Name != "v8" {
		t.Fatalf("car engine not injected: %+v", car)
	}

	engine, err := c.Resolve[*Engine]()
	must(t, err)
	if engine != car.Engine {
		t.Fatal("singleton violated: engine instances differ")
	}
}

func TestValue(t *testing.T) {
	tr := &Tracker{}
	c := di.New()
	must(t, c.Provide(di.Provider{Value: tr}))
	mustBuild(t, c)

	got, err := c.Resolve[*Tracker]()
	must(t, err)
	if got != tr {
		t.Fatal("Value must return the same instance")
	}
}

func TestMultiResult(t *testing.T) {
	calls := 0
	c := di.New()
	must(t, c.Provide(di.Provider{Ctor: func() (*Engine, *Car, error) {
		calls++
		e := &Engine{Name: "pair"}
		return e, &Car{Engine: e}, nil
	}}))
	mustBuild(t, c)

	e, err := c.Resolve[*Engine]()
	must(t, err)
	car, err := c.Resolve[*Car]()
	must(t, err)
	if e != car.Engine {
		t.Fatal("multi-result constructor must be called once")
	}
	if calls != 1 {
		t.Fatalf("ctor called %d times, want 1", calls)
	}
}

func TestAutoWithFields(t *testing.T) {
	type withTags struct {
		Engine *Engine `inject:""`
	}
	c := di.New()
	must(t, c.Provide(di.Provider{Ctor: NewEngine}))
	must(t, c.Provide(di.Provider{Type: reflect.TypeFor[withTags]()}))
	mustBuild(t, c)

	v, err := c.Resolve[*withTags]()
	must(t, err)
	if v.Engine == nil {
		t.Fatal("inject field not filled")
	}
}

func TestInStruct(t *testing.T) {
	type params struct {
		di.In
		Primary Repo      `name:"primary"`
		Extra   *Engine   `optional:"true"`
		All     []Handler `group:"handlers"`
	}
	type result struct {
		di.Out
		Svc *Service
		Tag string `name:"tag"`
	}

	c := di.New()
	must(t, c.Provide(di.Provider{
		Ctor: func() *Postgres { return &Postgres{} },
		Name: "primary",
		As:   []reflect.Type{reflect.TypeFor[Repo]()},
	}))
	must(t, c.Provide(di.Provider{Ctor: func() *H1 { return &H1{} }, Group: "handlers"}))
	must(t, c.Provide(di.Provider{Ctor: func(p params) result {
		return result{Svc: &Service{Repo: p.Primary}, Tag: "x"}
	}}))
	mustBuild(t, c)

	var main Repo
	must(t, c.ResolveInto(&main, di.WithName("primary")))
	if main.Find() != "pg" {
		t.Fatalf("named resolve: %v", main)
	}

	svc, err := c.Resolve[*Service]()
	must(t, err)
	if svc.Repo.Find() != "pg" {
		t.Fatalf("In struct not applied: %v", svc.Repo)
	}
}

func TestGroupsOrder(t *testing.T) {
	c := di.New()
	must(t, c.Provide(di.Provider{Ctor: func() *H1 { return &H1{} }}))
	must(t, c.Provide(di.Provider{Ctor: func() *H2 { return &H2{} }}))
	must(t, c.Provide(di.Provider{Ctor: NewMulti}))
	mustBuild(t, c)

	m, err := c.Resolve[*Multi]()
	must(t, err)
	if len(m.Handlers) != 2 || m.Handlers[0].Handle() != "h1" || m.Handlers[1].Handle() != "h2" {
		t.Fatalf("group order broken: %v", m.Handlers)
	}
}

func TestAutoAsUnique(t *testing.T) {
	c := di.New()
	must(t, c.Provide(di.Provider{Ctor: func() *Postgres { return &Postgres{} }}))
	must(t, c.Provide(di.Provider{Ctor: NewService}))
	mustBuild(t, c)

	svc, err := c.Resolve[*Service]()
	must(t, err)
	if svc.Repo.Find() != "pg" {
		t.Fatalf("auto-As failed: %v", svc.Repo)
	}
}

func TestAmbiguous(t *testing.T) {
	c := di.New()
	must(t, c.Provide(di.Provider{Ctor: func() *Postgres { return &Postgres{} }}))
	must(t, c.Provide(di.Provider{Ctor: func() *Memory { return &Memory{} }}))
	must(t, c.Provide(di.Provider{Ctor: NewService}))

	err := c.Validate()
	if !errors.Is(err, di.ErrAmbiguous) {
		t.Fatalf("want ErrAmbiguous, got %v", err)
	}
	if !strings.Contains(err.Error(), "Primary()") {
		t.Fatalf("hint missing: %v", err)
	}
}

func TestPrimary(t *testing.T) {
	c := di.New()
	must(t, c.Provide(di.Provider{Ctor: func() *Postgres { return &Postgres{} }, Primary: true}))
	must(t, c.Provide(di.Provider{Ctor: func() *Memory { return &Memory{} }}))
	must(t, c.Provide(di.Provider{Ctor: NewService}))
	mustBuild(t, c)

	svc, err := c.Resolve[*Service]()
	must(t, err)
	if svc.Repo.Find() != "pg" {
		t.Fatalf("primary not chosen: %v", svc.Repo)
	}
}

func TestAsNarrows(t *testing.T) {
	c := di.New()
	must(t, c.Provide(di.Provider{
		Ctor: func() *Postgres { return &Postgres{} },
		As:   []reflect.Type{reflect.TypeFor[Repo]()},
	}))
	mustBuild(t, c)

	var r Repo
	must(t, c.ResolveInto(&r))
	if r.Find() != "pg" {
		t.Fatal("As binding failed")
	}
}

func TestCycle(t *testing.T) {
	c := di.New()
	must(t, c.Provide(di.Provider{Ctor: NewA}))
	must(t, c.Provide(di.Provider{Ctor: NewB}))

	err := c.Validate()
	if !errors.Is(err, di.ErrCycle) {
		t.Fatalf("want ErrCycle, got %v", err)
	}
	if !strings.Contains(err.Error(), "->") {
		t.Fatalf("cycle chain missing: %v", err)
	}
}

func TestDuplicate(t *testing.T) {
	c := di.New()
	must(t, c.Provide(di.Provider{Ctor: NewEngine}))
	err := c.Provide(di.Provider{Ctor: NewEngine})
	if !errors.Is(err, di.ErrDuplicate) {
		t.Fatalf("want ErrDuplicate, got %v", err)
	}
}

func TestOverride(t *testing.T) {
	c := di.New()
	must(t, c.Provide(di.Provider{Ctor: NewEngine}))
	must(t, c.Provide(di.Provider{Ctor: func() *Engine { return &Engine{Name: "fake"} }, Override: true}))
	mustBuild(t, c)

	e, err := c.Resolve[*Engine]()
	must(t, err)
	if e.Name != "fake" {
		t.Fatalf("override failed: %q", e.Name)
	}
}

func TestPrivate(t *testing.T) {
	c := di.New()
	must(t, c.Provide(di.Provider{Ctor: NewEngine, Private: true, Pkg: "app/db"}))
	must(t, c.Provide(di.Provider{Ctor: NewCar, Pkg: "app/http"}))

	err := c.Validate()
	if !errors.Is(err, di.ErrPrivate) {
		t.Fatalf("want ErrPrivate, got %v", err)
	}
}

func TestPrivateSamePackage(t *testing.T) {
	c := di.New()
	must(t, c.Provide(di.Provider{Ctor: NewEngine, Private: true, Pkg: "app/db"}))
	must(t, c.Provide(di.Provider{Ctor: NewCar, Pkg: "app/db"}))
	mustBuild(t, c)
}

func TestNotFoundHint(t *testing.T) {
	c := di.New()
	must(t, c.Provide(di.Provider{Ctor: NewEngine}))
	must(t, c.Provide(di.Provider{Ctor: NewService}))

	err := c.Validate()
	if !errors.Is(err, di.ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
	if !strings.Contains(err.Error(), "registered:") {
		t.Fatalf("hint missing: %v", err)
	}
}

func TestValidateDoesNotConstruct(t *testing.T) {
	calls := 0
	c := di.New()
	must(t, c.Provide(di.Provider{Ctor: func() *Engine { calls++; return &Engine{} }}))
	must(t, c.Validate())
	if calls != 0 {
		t.Fatalf("Validate called constructor %d times", calls)
	}
}

func TestTopoOrder(t *testing.T) {
	var mu sync.Mutex
	var order []string
	rec := func(name string) {
		mu.Lock()
		defer mu.Unlock()
		order = append(order, name)
	}

	c := di.New()
	must(t, c.Provide(di.Provider{Ctor: func() *Engine { rec("engine"); return &Engine{} }}))
	must(t, c.Provide(di.Provider{Ctor: func(e *Engine) *Car { rec("car"); return &Car{Engine: e} }}))
	must(t, c.Provide(di.Provider{Ctor: func(c *Car) *Multi { rec("multi"); return &Multi{} }}))
	mustBuild(t, c)

	if len(order) != 3 || order[0] != "engine" || order[1] != "car" || order[2] != "multi" {
		t.Fatalf("topo order: %v", order)
	}
}

func TestNilResult(t *testing.T) {
	c := di.New()
	must(t, c.Provide(di.Provider{Ctor: func() (*Engine, error) { return nil, nil }}))
	err := c.Build(context.Background())
	if !errors.Is(err, di.ErrBuild) {
		t.Fatalf("want ErrBuild, got %v", err)
	}
}

func TestResolveAll(t *testing.T) {
	c := di.New()
	must(t, c.Provide(di.Provider{Ctor: func() *H1 { return &H1{} }}))
	must(t, c.Provide(di.Provider{Ctor: func() *H2 { return &H2{} }}))
	mustBuild(t, c)

	hs, err := c.ResolveAll[Handler]()
	must(t, err)
	if len(hs) != 2 {
		t.Fatalf("ResolveAll got %d", len(hs))
	}
}

func TestGraph(t *testing.T) {
	c := di.New()
	must(t, c.Provide(di.Provider{Ctor: NewEngine}))
	must(t, c.Provide(di.Provider{Ctor: NewCar}))
	g := c.Graph()
	if !strings.Contains(g, "graph TD") || !strings.Contains(g, "-->") {
		t.Fatalf("bad graph:\n%s", g)
	}
}

func TestResolveBeforeBuild(t *testing.T) {
	c := di.New()
	must(t, c.Provide(di.Provider{Ctor: NewEngine}))
	_, err := c.Resolve[*Engine]()
	if !errors.Is(err, di.ErrNotBuilt) {
		t.Fatalf("want ErrNotBuilt, got %v", err)
	}
}

// ─── жизненный цикл ────────────────────────────────────────────────────────

type Tracker struct {
	mu     sync.Mutex
	events []string
}

func (t *Tracker) add(s string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.events = append(t.events, s)
}

func (t *Tracker) get() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]string(nil), t.events...)
}

type lifecycleA struct {
	tr *Tracker
}

func (l *lifecycleA) Init(context.Context) error     { l.tr.add("init:a"); return nil }
func (l *lifecycleA) Shutdown(context.Context) error { l.tr.add("stop:a"); return nil }

type lifecycleB struct {
	tr *Tracker
	a  *lifecycleA
}

func (l *lifecycleB) Init(context.Context) error     { l.tr.add("init:b"); return nil }
func (l *lifecycleB) Shutdown(context.Context) error { l.tr.add("stop:b"); return nil }

func TestLifecycleOrder(t *testing.T) {
	tr := &Tracker{}
	c := di.New()
	must(t, c.Provide(di.Provider{Ctor: func() *lifecycleA { return &lifecycleA{tr: tr} }}))
	must(t, c.Provide(di.Provider{Ctor: func(a *lifecycleA) *lifecycleB { return &lifecycleB{tr: tr, a: a} }}))
	mustBuild(t, c)
	must(t, c.Start(context.Background()))
	must(t, c.Close(context.Background()))

	want := []string{"init:a", "init:b", "stop:b", "stop:a"}
	got := tr.get()
	if len(got) != len(want) {
		t.Fatalf("events: %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("events: %v, want %v", got, want)
		}
	}
}

func TestCloseIdempotent(t *testing.T) {
	c := di.New()
	must(t, c.Provide(di.Provider{Ctor: NewEngine}))
	mustBuild(t, c)
	must(t, c.Close(context.Background()))
	must(t, c.Close(context.Background()))
}

func TestOptionalMissing(t *testing.T) {
	type params struct {
		di.In
		Missing *Engine `optional:"true"`
	}
	type result struct {
		di.Out
		Car *Car
	}

	c := di.New()
	must(t, c.Provide(di.Provider{Ctor: func(p params) result {
		if p.Missing != nil {
			t.Error("optional dependency must be zero")
		}
		return result{Car: &Car{}}
	}}))
	mustBuild(t, c)

	if _, err := c.Resolve[*Car](); err != nil {
		t.Fatalf("resolve: %v", err)
	}
}

func TestAsNonImplementor(t *testing.T) {
	c := di.New()
	err := c.Provide(di.Provider{
		Ctor: NewEngine,
		As:   []reflect.Type{reflect.TypeFor[Repo]()},
	})
	if !errors.Is(err, di.ErrInvalid) {
		t.Fatalf("want ErrInvalid, got %v", err)
	}
}

func TestResolveIntoOptional(t *testing.T) {
	c := di.New()
	mustBuild(t, c)

	var e *Engine
	if err := c.ResolveInto(&e, di.Optional()); err != nil {
		t.Fatalf("optional resolve: %v", err)
	}
	if e != nil {
		t.Fatalf("want nil, got %v", e)
	}
}

func TestAutoOrderIndependent(t *testing.T) {
	type consumer struct {
		Engine *Engine `inject:""`
	}
	c := di.New()
	// Consumer registered BEFORE provider: must sort Engine before consumer.
	must(t, c.Provide(di.Provider{Type: reflect.TypeFor[consumer]()}))
	must(t, c.Provide(di.Provider{Ctor: NewEngine}))
	mustBuild(t, c)

	v, err := c.Resolve[*consumer]()
	must(t, err)
	if v.Engine == nil || v.Engine.Name != "v8" {
		t.Fatalf("engine not injected: %+v", v)
	}
}

func TestStructFieldValidation(t *testing.T) {
	t.Run("missing dependency caught by Validate", func(t *testing.T) {
		type needsEngine struct {
			Engine *Engine `inject:""`
		}
		c := di.New()
		must(t, c.Provide(di.Provider{Type: reflect.TypeFor[needsEngine]()}))
		if err := c.Validate(); !errors.Is(err, di.ErrNotFound) {
			t.Fatalf("want ErrNotFound, got %v", err)
		}
	})

	t.Run("cycle through inject field caught by Validate", func(t *testing.T) {
		type nodeA struct{}
		type nodeB struct {
			A *nodeA `inject:""`
		}
		c := di.New()
		must(t, c.Provide(di.Provider{Ctor: func(b *nodeB) *nodeA { return &nodeA{} }}))
		must(t, c.Provide(di.Provider{Type: reflect.TypeFor[nodeB]()}))
		if err := c.Validate(); !errors.Is(err, di.ErrCycle) {
			t.Fatalf("want ErrCycle, got %v", err)
		}
	})

	t.Run("scope violation through inject field caught by Validate", func(t *testing.T) {
		type reqState struct{}
		type singleton struct {
			Req *reqState `inject:""`
		}
		c := di.New()
		must(t, c.Provide(di.Provider{Ctor: func() *reqState { return &reqState{} }, Scoped: true}))
		must(t, c.Provide(di.Provider{Type: reflect.TypeFor[singleton]()}))
		if err := c.Validate(); !errors.Is(err, di.ErrScopeViolation) {
			t.Fatalf("want ErrScopeViolation, got %v", err)
		}
	})

	t.Run("unexported field rejected at Provide", func(t *testing.T) {
		type bad struct {
			engine *Engine `inject:""`
		}
		c := di.New()
		if err := c.Provide(di.Provider{Type: reflect.TypeFor[bad]()}); !errors.Is(err, di.ErrInvalid) {
			t.Fatalf("want ErrInvalid, got %v", err)
		}
	})
}

type closeCtxTracker struct {
	tr *Tracker
}

func (c *closeCtxTracker) Close(context.Context) error {
	c.tr.add("close:ctx")
	return nil
}

func TestCloseContextCascade(t *testing.T) {
	tr := &Tracker{}
	c := di.New()
	must(t, c.Provide(di.Provider{Ctor: func() *closeCtxTracker { return &closeCtxTracker{tr: tr} }}))
	mustBuild(t, c)
	must(t, c.Close(context.Background()))

	got := tr.get()
	if len(got) != 1 || got[0] != "close:ctx" {
		t.Fatalf("close cascade: %v", got)
	}
}

type brokenInit struct{ calls int }

func (b *brokenInit) Init(context.Context) error { b.calls++; return errors.New("broken") }
func TestFailedStartSticky(t *testing.T) {
	c := di.New()
	b := new(brokenInit)
	must(t, c.Provide(di.Provider{Ctor: func() *brokenInit { return b }}))
	mustBuild(t, c)
	a := c.Start(context.Background())
	if a == nil || a != c.Start(context.Background()) || b.calls != 1 {
		t.Fatal(a, b.calls)
	}
}
