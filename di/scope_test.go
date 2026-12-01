package di_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/baibeicha/flecta/di"
)

type ReqCtx struct {
	ID int
	tr *Tracker
}

func (r *ReqCtx) Init(context.Context) error {
	if r.tr != nil {
		r.tr.add("init:req")
	}
	return nil
}

func (r *ReqCtx) Shutdown(context.Context) error {
	if r.tr != nil {
		r.tr.add("stop:req")
	}
	return nil
}

func TestScopeIsolation(t *testing.T) {
	c := di.New()
	must(t, c.Provide(di.Provider{
		Ctor:   func() *ReqCtx { return &ReqCtx{} },
		Scoped: true,
	}))
	mustBuild(t, c)

	s1 := c.NewScope(context.Background())
	defer func() { _ = s1.Close(context.Background()) }()
	s2 := c.NewScope(context.Background())
	defer func() { _ = s2.Close(context.Background()) }()

	a, err := s1.Resolve[*ReqCtx]()
	must(t, err)
	a.ID = 1

	b, err := s2.Resolve[*ReqCtx]()
	must(t, err)
	if b.ID != 0 {
		t.Fatalf("scopes share state: %d", b.ID)
	}

	again, err := s1.Resolve[*ReqCtx]()
	must(t, err)
	if again != a {
		t.Fatal("scope must cache its instance")
	}
}

func TestScopeSingletonDependency(t *testing.T) {
	c := di.New()
	must(t, c.Provide(di.Provider{
		Ctor:   func(e *Engine) *ReqCtx { return &ReqCtx{} },
		Scoped: true,
	}))
	must(t, c.Provide(di.Provider{Ctor: NewEngine}))
	mustBuild(t, c)

	s := c.NewScope(context.Background())
	defer func() { _ = s.Close(context.Background()) }()
	if _, err := s.Resolve[*ReqCtx](); err != nil {
		t.Fatalf("scoped -> singleton: %v", err)
	}
}

func TestSingletonCannotDependOnScoped(t *testing.T) {
	c := di.New()
	must(t, c.Provide(di.Provider{
		Ctor:   func() *ReqCtx { return &ReqCtx{} },
		Scoped: true,
	}))
	must(t, c.Provide(di.Provider{Ctor: func(r *ReqCtx) *Engine { return &Engine{} }}))

	err := c.Validate()
	if !errors.Is(err, di.ErrScopeViolation) {
		t.Fatalf("want ErrScopeViolation, got %v", err)
	}
}

func TestContainerRejectsScopedResolve(t *testing.T) {
	c := di.New()
	must(t, c.Provide(di.Provider{
		Ctor:   func() *ReqCtx { return &ReqCtx{} },
		Scoped: true,
	}))
	mustBuild(t, c)

	if _, err := c.Resolve[*ReqCtx](); !errors.Is(err, di.ErrScopedLookup) {
		t.Fatalf("want ErrScopedLookup, got %v", err)
	}
}

func TestScopeLifecycle(t *testing.T) {
	tr := &Tracker{}
	c := di.New()
	must(t, c.Provide(di.Provider{
		Ctor:   func() *ReqCtx { return &ReqCtx{tr: tr} },
		Scoped: true,
	}))
	mustBuild(t, c)

	s := c.NewScope(context.Background())
	if _, err := s.Resolve[*ReqCtx](); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(context.Background()); err != nil {
		t.Fatalf("close: %v", err)
	}

	want := []string{"init:req", "stop:req"}
	got := tr.get()
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("lifecycle: %v, want %v", got, want)
	}

	if _, err := s.Resolve[*ReqCtx](); !errors.Is(err, di.ErrScopeClosed) {
		t.Fatalf("want ErrScopeClosed, got %v", err)
	}
	if err := s.Close(context.Background()); err != nil {
		t.Fatalf("second close: %v", err)
	}
}

func TestScopeFillFieldsParity(t *testing.T) {
	type scopedAuto struct {
		Primary *Engine `inject:"primary"`
		Missing *Car    `inject:"optional"`
		Ignored *Engine `inject:"-"`
	}

	c := di.New()
	must(t, c.Provide(di.Provider{Ctor: NewEngine, Name: "primary"}))
	must(t, c.Provide(di.Provider{Type: reflect.TypeFor[scopedAuto](), Scoped: true}))

	// Scope before Build must return ErrNotBuilt.
	early := c.NewScope(context.Background())
	if _, err := early.Resolve[*scopedAuto](); !errors.Is(err, di.ErrNotBuilt) {
		t.Fatalf("want ErrNotBuilt before Build, got %v", err)
	}

	mustBuild(t, c)
	s := c.NewScope(context.Background())
	defer func() { _ = s.Close(context.Background()) }()

	got, err := s.Resolve[*scopedAuto]()
	must(t, err)
	if got.Primary == nil || got.Primary.Name != "v8" {
		t.Fatalf("named inject failed in scope: %+v", got)
	}
	if got.Missing != nil {
		t.Fatalf("optional inject should be nil, got %+v", got.Missing)
	}
	if got.Ignored != nil {
		t.Fatalf("inject:\"-\" should be ignored, got %+v", got.Ignored)
	}
}
