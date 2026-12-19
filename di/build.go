package di

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
)

func (p *provider) primaryKeys() []Key {
	keys := make([]Key, 0, len(p.outs))
	for _, o := range p.outs {
		if o.alias {
			continue
		}
		keys = append(keys, o.key)
	}
	return keys
}

// Build валидирует граф и строит все компоненты в топологическом порядке.
func (c *Container) Build(ctx context.Context) error {
	if c.built {
		return nil
	}
	order, err := c.sort()
	if err != nil {
		return err
	}
	for _, p := range order {
		if p.scoped {
			continue
		}
		if err := c.buildOne(ctx, p); err != nil {
			return err
		}
	}
	c.order = order
	c.built = true
	return nil
}

func (c *Container) buildOne(ctx context.Context, p *provider) error {
	if p.state == 2 {
		return nil
	}
	p.state = 1

	results, err := buildProvider(p, func(d dep, consumer *provider) (reflect.Value, error) {
		return c.depValue(ctx, d, consumer)
	}, c.values)
	if err != nil {
		p.state = 0
		return err
	}
	p.vals = results
	p.state = 2
	return nil
}

type depResolverFn func(d dep, consumer *provider) (reflect.Value, error)

func buildProvider(p *provider, resolve depResolverFn, values ValueResolver) ([]reflect.Value, error) {
	switch {
	case p.value.IsValid():
		return []reflect.Value{p.value}, nil

	case p.auto != nil:
		v := reflect.New(p.auto)
		if err := fillProviderFields(p, 0, v.Elem(), resolve, values); err != nil {
			return nil, &Diagnostic{Kind: ErrBuild, Chain: p.primaryKeys(), Sites: []Site{p.site}, Err: err}
		}
		return []reflect.Value{v}, nil

	default:
		args, err := callProviderArgs(p, resolve)
		if err != nil {
			return nil, err
		}
		results := p.ctor.Call(args)
		if p.hasErr {
			last := results[len(results)-1]
			if !last.IsNil() {
				return nil, &Diagnostic{
					Kind:  ErrBuild,
					Chain: p.primaryKeys(),
					Sites: []Site{p.site},
					Err:   last.Interface().(error),
				}
			}
			results = results[:len(results)-1]
		}
		for _, v := range results {
			if isNilValue(v) {
				return nil, &Diagnostic{
					Kind:  ErrBuild,
					Chain: []Key{{Type: v.Type()}},
					Sites: []Site{p.site},
					Err:   fmt.Errorf("constructor returned nil %s", v.Type()),
				}
			}
		}
		if !p.decor {
			for i, v := range results {
				if v.Kind() == reflect.Ptr && v.Elem().Kind() == reflect.Struct {
					if err := fillProviderFields(p, i, v.Elem(), resolve, values); err != nil {
						return nil, &Diagnostic{
							Kind:  ErrBuild,
							Chain: []Key{{Type: results[i].Type()}},
							Sites: []Site{p.site},
							Err:   err,
						}
					}
				}
			}
		}
		return results, nil
	}
}

func callProviderArgs(p *provider, resolve depResolverFn) ([]reflect.Value, error) {
	args := make([]reflect.Value, p.ctorTyp.NumIn())
	holders := make(map[int]reflect.Value, 2)

	for _, d := range p.deps {
		if d.paramIdx < 0 {
			continue
		}
		v, err := resolve(d, p)
		if err != nil {
			return nil, err
		}
		if d.fieldIdx < 0 {
			args[d.paramIdx] = v
			continue
		}
		h, ok := holders[d.paramIdx]
		if !ok {
			h = reflect.New(d.holder).Elem()
			holders[d.paramIdx] = h
		}
		h.Field(d.fieldIdx).Set(v)
	}
	for i, h := range holders {
		args[i] = h
	}
	return args, nil
}

func (c *Container) depValue(ctx context.Context, d dep, consumer *provider) (reflect.Value, error) {
	if d.key.Type == ctxType {
		if ctx == nil {
			ctx = context.Background()
		}
		return reflect.ValueOf(ctx), nil
	}

	targets, direct, err := c.depTargets(d, consumer)
	if err != nil {
		return reflect.Value{}, err
	}

	if d.multi && !direct {
		slice := reflect.MakeSlice(reflect.SliceOf(d.elem), 0, len(targets))
		for _, t := range targets {
			v := t.value()
			if !v.Type().AssignableTo(d.elem) {
				return reflect.Value{}, &Diagnostic{
					Kind:  ErrInvalid,
					Chain: []Key{d.key},
					Err:   fmt.Errorf("%s is not assignable to %s", v.Type(), d.elem),
				}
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
	return targets[0].value(), nil
}

func fillProviderFields(
	p *provider,
	outIdx int,
	sv reflect.Value,
	resolve depResolverFn,
	values ValueResolver,
) error {
	for _, fs := range p.fields {
		if fs.outIdx != outIdx {
			continue
		}
		fv := sv.Field(fs.fieldIdx)
		if !fs.hasValue {
			v, err := resolve(p.deps[fs.depIdx], p)
			if err != nil {
				return fmt.Errorf("field %s: %w", fs.fieldName, err)
			}
			if !v.Type().AssignableTo(fs.fieldType) {
				return fmt.Errorf("field %s: %s is not assignable to %s", fs.fieldName, v.Type(), fs.fieldType)
			}
			fv.Set(v)
			continue
		}

		if values == nil {
			return fmt.Errorf("field %s: value resolver is not configured", fs.fieldName)
		}
		v, err := values(fs.valueExpr, fs.fieldType)
		if err != nil {
			return fmt.Errorf("field %s: %w", fs.fieldName, err)
		}
		switch {
		case v.Type().AssignableTo(fs.fieldType):
			fv.Set(v)
		case v.Type().ConvertibleTo(fs.fieldType):
			fv.Set(v.Convert(fs.fieldType))
		default:
			return fmt.Errorf("field %s: %s is not assignable to %s", fs.fieldName, v.Type(), fs.fieldType)
		}
	}
	return nil
}

func parseInjectTag(tag string) (name string, optional bool) {
	for _, part := range strings.Split(tag, ",") {
		switch part {
		case "":
			continue
		case "optional":
			optional = true
		default:
			if name == "" {
				name = part
			}
		}
	}
	return name, optional
}

// Start вызывает Init компонентов в топологическом порядке.
func (c *Container) Start(ctx context.Context) error {
	if !c.built {
		return ErrNotBuilt
	}
	c.startOnce.Do(func() {
		var errs []error
		for _, p := range c.order {
			if p.scoped {
				continue
			}
			err := c.eachComponent(p, func(v reflect.Value) error {
				if init, ok := v.Interface().(interface{ Init(context.Context) error }); ok {
					return init.Init(ctx)
				}
				return nil
			})
			if err != nil {
				errs = append(errs, err)
			}
		}
		c.startErr = errors.Join(errs...)
	})
	return c.startErr
}

// Close вызывает Shutdown компонентов в обратном порядке. Идемпотентен.
func (c *Container) Close(ctx context.Context) error {
	if c.closed {
		return nil
	}
	c.closed = true
	var errs []error
	for i := len(c.order) - 1; i >= 0; i-- {
		p := c.order[i]
		if p.scoped {
			continue
		}
		err := c.eachComponent(p, func(v reflect.Value) error {
			if v.IsValid() && v.CanInterface() {
				if self, ok := v.Interface().(*Container); ok && self == c {
					return nil
				}
			}
			return shutdownValue(ctx, v)
		})
		if err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func shutdownValue(ctx context.Context, v reflect.Value) error {
	if !v.IsValid() || !v.CanInterface() {
		return nil
	}
	iface := v.Interface()
	if s, ok := iface.(interface{ Shutdown(context.Context) error }); ok {
		return s.Shutdown(ctx)
	}
	if c, ok := iface.(interface{ Close(context.Context) error }); ok {
		return c.Close(ctx)
	}
	return nil
}

func (c *Container) eachComponent(p *provider, fn func(reflect.Value) error) error {
	seen := make(map[uintptr]bool, len(p.outs))
	var errs []error
	for _, o := range p.outs {
		if o.alias {
			continue
		}
		v := p.outValue(o)
		if v.Kind() == reflect.Ptr {
			ptr := v.Pointer()
			if seen[ptr] {
				continue
			}
			seen[ptr] = true
		}
		if err := fn(v); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Resolve возвращает компонент под точным ключом T.
func (c *Container) Resolve[T any]() (T, error) {
	var zero T
	if !c.built {
		return zero, ErrNotBuilt
	}
	t, err := c.lookupOne(Key{Type: reflect.TypeFor[T]()}, nil)
	if err != nil {
		return zero, err
	}
	if t.p.scoped {
		return zero, ErrScopedLookup
	}
	return convertTo[T](t.value())
}

// ResolveAll возвращает все компоненты, реализующие T, в порядке регистрации.
func (c *Container) ResolveAll[T any]() ([]T, error) {
	if !c.built {
		return nil, ErrNotBuilt
	}
	t := reflect.TypeFor[T]()
	iface := t.Kind() == reflect.Interface
	var out []T
	for _, p := range c.providers {
		for _, o := range p.outs {
			if o.alias || o.key.Group != "" || p.scoped {
				continue
			}
			if o.key.Type != t && !(iface && o.key.Type.Implements(t)) {
				continue
			}
			v, err := convertTo[T](p.outValue(o))
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
	}
	return out, nil
}

// ResolveInto записывает компонент в dst по его типу.
func (c *Container) ResolveInto(dst any, opts ...ResolveOption) error {
	if !c.built {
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
	t, err := c.lookupOne(Key{Type: rv.Elem().Type(), Name: opt.name, Group: opt.group}, nil)
	if err != nil {
		if opt.optional && errors.Is(err, ErrNotFound) {
			return nil
		}
		return err
	}
	if t.p.scoped {
		return ErrScopedLookup
	}
	v := t.value()
	if !v.Type().AssignableTo(rv.Elem().Type()) {
		return fmt.Errorf("di: %s is not assignable to %s", v.Type(), rv.Elem().Type())
	}
	rv.Elem().Set(v)
	return nil
}

// All возвращает построенные компоненты в порядке инициализации.
func (c *Container) All() []any {
	out := make([]any, 0, len(c.order))
	for _, p := range c.order {
		if p.scoped {
			continue
		}
		for _, o := range p.outs {
			if o.alias {
				continue
			}
			v := p.outValue(o)
			if v.CanInterface() {
				out = append(out, v.Interface())
			}
		}
	}
	return out
}

// Graph возвращает mermaid-описание графа.
func (c *Container) Graph() string {
	ps := c.order
	if len(ps) == 0 {
		ps = c.providers
	}
	ids := make(map[*provider]int, len(ps))
	for i, p := range ps {
		ids[p] = i
	}

	var b strings.Builder
	b.WriteString("graph TD\n")
	for _, p := range ps {
		for _, o := range p.primaryKeys() {
			fmt.Fprintf(&b, "  n%d[\"%s\"]\n", ids[p], o.String())
		}
	}
	for _, p := range ps {
		for _, d := range p.deps {
			targets, _, err := c.depTargets(d, p)
			if err != nil {
				continue
			}
			for _, t := range targets {
				fmt.Fprintf(&b, "  n%d --> n%d\n", ids[t.p], ids[p])
			}
		}
	}
	return b.String()
}

func convertTo[T any](v reflect.Value) (T, error) {
	var out T
	rv := reflect.ValueOf(&out).Elem()
	if !v.IsValid() {
		return out, errors.New("di: invalid value")
	}
	switch {
	case v.Type().AssignableTo(rv.Type()):
		rv.Set(v)
	case v.Type().ConvertibleTo(rv.Type()):
		rv.Set(v.Convert(rv.Type()))
	default:
		return out, fmt.Errorf("di: %s is not assignable to %s", v.Type(), rv.Type())
	}
	return out, nil
}
