package di

import (
	"context"
	"errors"
	"reflect"
	"sync"
)

// ErrScopeViolation — синглтон зависит от scoped-компонента.
var ErrScopeViolation = errors.New("di: singleton depends on scoped component")

// ErrScopeClosed — scope уже закрыт.
var ErrScopeClosed = errors.New("di: scope is closed")

// Scope — дочерний контейнер со своим кешем scoped-компонентов.
type Scope struct {
	c   *Container
	ctx context.Context

	mu    sync.Mutex
	vals  map[*provider]reflect.Value
	built []*provider

	closed bool
}

// NewScope создаёт scope; ctx используется для конструкторов и Init.
func (c *Container) NewScope(ctx context.Context) *Scope {
	if ctx == nil {
		ctx = context.Background()
	}
	return &Scope{c: c, ctx: ctx, vals: make(map[*provider]reflect.Value)}
}

// Resolve возвращает компонент из scope: локальный кеш, затем контейнер.
func (s *Scope) Resolve[T any]() (T, error) {
	var zero T
	var out T
	if err := s.ResolveInto(&out); err != nil {
		return zero, err
	}
	return out, nil
}

// ResolveInto записывает компонент в dst.
func (s *Scope) ResolveInto(dst any, opts ...ResolveOption) error {
	if s == nil || s.c == nil {
		return errors.New("di: nil scope")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrScopeClosed
	}
	if !s.c.built {
		return ErrNotBuilt
	}

	rv := reflect.ValueOf(dst)
	if rv.Kind() != reflect.Ptr || rv.IsNil() {
		return errors.New("di: dst must be a non-nil pointer")
	}
	opt := resolveOption{}
	for _, o := range opts {
		if ro, ok := o.(resolveOption); ok {
			opt = ro
		}
	}
	t, err := s.c.lookupOne(Key{Type: rv.Elem().Type(), Name: opt.name, Group: opt.group}, nil)
	if err != nil {
		if opt.optional && errors.Is(err, ErrNotFound) {
			return nil
		}
		return err
	}
	v, err := s.getLocked(t.p, t.o)
	if err != nil {
		return err
	}
	if !v.Type().AssignableTo(rv.Elem().Type()) {
		return errors.New("di: scope value is not assignable to dst")
	}
	rv.Elem().Set(v)
	return nil
}

// Close вызывает Shutdown scoped-компонентов в обратном порядке.
func (s *Scope) Close(ctx context.Context) error {
	if s == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true

	var errs []error
	for i := len(s.built) - 1; i >= 0; i-- {
		p := s.built[i]
		v, ok := s.vals[p]
		if !ok {
			continue
		}
		if err := shutdownValue(ctx, v); err != nil {
			errs = append(errs, err)
		}
	}
	s.vals = nil
	s.built = nil
	return errors.Join(errs...)
}

func (s *Scope) getLocked(p *provider, o out) (reflect.Value, error) {
	if !p.scoped {
		if !s.c.built {
			return reflect.Value{}, ErrNotBuilt
		}
		return p.outValue(o), nil
	}
	if v, ok := s.vals[p]; ok {
		return pickOut(v, o), nil
	}
	if err := s.buildLocked(p); err != nil {
		return reflect.Value{}, err
	}
	return pickOut(s.vals[p], o), nil
}

func pickOut(v reflect.Value, o out) reflect.Value {
	if o.field < 0 {
		return v
	}
	return v.Field(o.field)
}

func (s *Scope) buildLocked(p *provider) error {
	if s.closed {
		return ErrScopeClosed
	}
	if !s.c.built {
		return ErrNotBuilt
	}
	if _, ok := s.vals[p]; ok {
		return nil
	}

	results, err := buildProvider(p, s.depValue, s.c.values)
	if err != nil {
		return err
	}
	if len(results) != 1 {
		return &Diagnostic{
			Kind:  ErrInvalid,
			Chain: p.primaryKeys(),
			Err:   errors.New("scoped provider must return exactly one value"),
		}
	}
	s.vals[p] = results[0]

	s.built = append(s.built, p)
	if v, ok := s.vals[p]; ok && v.CanInterface() {
		if init, ok := v.Interface().(interface{ Init(context.Context) error }); ok {
			if err := init.Init(s.ctx); err != nil {
				return &Diagnostic{Kind: ErrBuild, Chain: p.primaryKeys(), Sites: []Site{p.site}, Err: err}
			}
		}
	}
	return nil
}

func (s *Scope) depValue(d dep, consumer *provider) (reflect.Value, error) {
	if d.key.Type == ctxType {
		return reflect.ValueOf(s.ctx), nil
	}
	targets, direct, err := s.c.depTargets(d, consumer)
	if err != nil {
		return reflect.Value{}, err
	}
	if d.multi && !direct {
		slice := reflect.MakeSlice(reflect.SliceOf(d.elem), 0, len(targets))
		for _, t := range targets {
			v, err := s.getLocked(t.p, t.o)
			if err != nil {
				return reflect.Value{}, err
			}
			if !v.Type().AssignableTo(d.elem) {
				return reflect.Value{}, errors.New("di: scoped value is not assignable to group element")
			}
			slice = reflect.Append(slice, v)
		}
		return slice, nil
	}
	if len(targets) == 0 {
		if d.optional {
			return reflect.Zero(d.key.Type), nil
		}
		return reflect.Value{}, &Diagnostic{Kind: ErrNotFound, Chain: []Key{d.key}}
	}
	return s.getLocked(targets[0].p, targets[0].o)
}
