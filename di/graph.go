package di

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
)

type target struct {
	p *provider
	o out
}

func (t target) value() reflect.Value { return t.p.outValue(t.o) }

func (c *Container) visible(p *provider, consumer *provider) bool {
	if !p.private {
		return true
	}
	if consumer == nil {
		return true
	}
	return p.pkg == consumer.pkg
}

func (c *Container) lookupOne(key Key, consumer *provider) (target, error) {
	if p, ok := c.byKey[key]; ok {
		if !c.visible(p, consumer) {
			return target{}, &Diagnostic{
				Kind:  ErrPrivate,
				Chain: []Key{key},
				Sites: []Site{p.site},
				Hint:  "component is private to package " + p.pkg,
			}
		}
		o, _ := p.outByKey(key)
		return target{p: p, o: o}, nil
	}

	if key.Group != "" || key.Name != "" || key.Type == nil || key.Type.Kind() != reflect.Interface {
		return target{}, &Diagnostic{Kind: ErrNotFound, Chain: []Key{key}, Hint: c.notFoundHint(key, consumer)}
	}

	cands := c.candidates(key.Type, consumer)
	switch len(cands) {
	case 0:
		return target{}, &Diagnostic{Kind: ErrNotFound, Chain: []Key{key}, Hint: c.notFoundHint(key, consumer)}
	case 1:
		return cands[0], nil
	}

	var prim []target
	for _, t := range cands {
		if t.p.primary {
			prim = append(prim, t)
		}
	}
	if len(prim) == 1 {
		return prim[0], nil
	}

	chain := make([]Key, 0, len(cands)+1)
	chain = append(chain, key)
	sites := make([]Site, 0, len(cands))
	for _, t := range cands {
		chain = append(chain, t.o.key)
		sites = append(sites, t.p.site)
	}
	return target{}, &Diagnostic{
		Kind:  ErrAmbiguous,
		Chain: chain,
		Sites: sites,
		Hint:  "mark one implementation with Primary(), or add As[" + key.Type.String() + "]() to the intended one",
	}
}

func (c *Container) candidates(iface reflect.Type, consumer *provider) []target {
	var out []target
	for _, p := range c.providers {
		if !c.visible(p, consumer) {
			continue
		}
		for _, o := range p.outs {
			if o.alias || o.key.Group != "" || o.key.Name != "" {
				continue
			}
			if !o.key.Type.Implements(iface) {
				continue
			}
			out = append(out, target{p: p, o: o})
		}
	}
	return out
}

func (c *Container) collect(elem reflect.Type, group string, consumer *provider) []target {
	var out []target
	for _, p := range c.providers {
		if !c.visible(p, consumer) {
			continue
		}
		for _, o := range p.outs {
			if o.alias {
				continue
			}
			if group != "" {
				if o.key.Group != group {
					continue
				}
			} else if o.key.Group != "" {
				continue
			}
			if elem.Kind() == reflect.Interface {
				if !o.key.Type.Implements(elem) {
					continue
				}
			} else if o.key.Type != elem {
				continue
			}
			out = append(out, target{p: p, o: o})
		}
	}
	return out
}

func (c *Container) depTargets(d dep, consumer *provider) ([]target, bool, error) {
	if d.key.Type == ctxType {
		return nil, false, nil
	}
	if d.forced != nil {
		if !c.visible(d.forced, consumer) {
			return nil, false, &Diagnostic{
				Kind:  ErrPrivate,
				Chain: []Key{d.key},
				Sites: []Site{d.forced.site},
				Hint:  "decorator cannot wrap a component from another package",
			}
		}
		o, ok := d.forced.outAssignableTo(d.key.Type)
		if !ok {
			return nil, false, &Diagnostic{
				Kind:  ErrInvalid,
				Chain: []Key{d.key},
				Err:   fmt.Errorf("decorated component does not satisfy %s", d.key.Type),
			}
		}
		return []target{{p: d.forced, o: o}}, true, nil
	}
	if d.collect {
		return c.collect(d.elem, d.group, consumer), false, nil
	}
	if d.key.Type != nil {
		if p, ok := c.byKey[d.key]; ok {
			if !c.visible(p, consumer) {
				if d.optional {
					return nil, false, nil
				}
				return nil, false, &Diagnostic{
					Kind:  ErrPrivate,
					Chain: []Key{d.key},
					Sites: []Site{p.site},
					Hint:  "component is private to package " + p.pkg,
				}
			}
			o, _ := p.outByKey(d.key)
			return []target{{p: p, o: o}}, true, nil
		}
	}
	if d.multi {
		return c.collect(d.elem, "", consumer), false, nil
	}
	t, err := c.lookupOne(d.key, consumer)
	if err != nil {
		if d.optional && errors.Is(err, ErrNotFound) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return []target{t}, true, nil
}

func (c *Container) notFoundHint(key Key, consumer *provider) string {
	var b strings.Builder
	b.WriteString("no provider for ")
	b.WriteString(key.String())
	b.WriteString("; registered: ")

	n := 0
	for _, p := range c.providers {
		if !c.visible(p, consumer) {
			continue
		}
		for _, o := range p.outs {
			if o.alias {
				continue
			}
			if n == 8 {
				b.WriteString(", ...")
				return b.String()
			}
			if n > 0 {
				b.WriteString(", ")
			}
			b.WriteString(o.key.String())
			n++
		}
	}
	if n == 0 {
		b.WriteString("<empty graph>")
	}
	return b.String()
}

// applyDecorators достраивает цепочку base → dec1 → dec2 для каждого декоратора.
func (c *Container) applyDecorators() error {
	if c.applied {
		return nil
	}
	for _, d := range c.decorators {
		key := Key{Type: d.typ, Name: d.name, Group: d.group}
		base, err := c.baseFor(key)
		if err != nil {
			return err
		}
		p := &provider{
			id:      len(c.providers),
			ctor:    d.fn,
			ctorTyp: d.fn.Type(),
			hasErr:  d.hasErr,
			site:    d.site,
			pkg:     d.pkg,
			private: d.private,
			decor:   true,
			scoped:  base.scoped,
			outs:    []out{{key: key, idx: 0, field: -1}},
			deps:    []dep{{paramIdx: 0, fieldIdx: -1, key: key, forced: base}},
		}
		if !c.visible(base, p) {
			return &Diagnostic{
				Kind:  ErrPrivate,
				Chain: []Key{key},
				Sites: []Site{base.site},
				Hint:  "decorator in package " + d.pkg + " cannot wrap a private component",
			}
		}
		c.providers = append(c.providers, p)
		c.byKey[key] = p
	}
	c.applied = true
	return nil
}

func (c *Container) baseFor(key Key) (*provider, error) {
	if p, ok := c.byKey[key]; ok {
		return p, nil
	}
	if key.Type != nil && key.Type.Kind() == reflect.Interface && key.Name == "" && key.Group == "" {
		cands := c.candidates(key.Type, nil)
		switch len(cands) {
		case 0:
			return nil, &Diagnostic{Kind: ErrNotFound, Chain: []Key{key}, Hint: c.notFoundHint(key, nil)}
		case 1:
			return cands[0].p, nil
		}
		var prim []*provider
		for _, t := range cands {
			if t.p.primary {
				prim = append(prim, t.p)
			}
		}
		if len(prim) == 1 {
			return prim[0], nil
		}
		return nil, &Diagnostic{
			Kind:  ErrAmbiguous,
			Chain: []Key{key},
			Hint:  "mark one implementation with Primary() before decorating",
		}
	}
	return nil, &Diagnostic{
		Kind:  ErrNotFound,
		Chain: []Key{key},
		Hint:  "decorate requires an existing component",
	}
}

// sort возвращает провайдеров в топологическом порядке и агрегирует ошибки графа.
func (c *Container) sort() ([]*provider, error) {
	if err := c.applyDecorators(); err != nil {
		return nil, err
	}
	color := make(map[*provider]int, len(c.providers))
	var order []*provider
	var stack []*provider
	var errs []error
	var cycleErr error

	var visit func(p *provider)
	visit = func(p *provider) {
		if cycleErr != nil {
			return
		}
		switch color[p] {
		case 2:
			return
		case 1:
			idx := 0
			for i, s := range stack {
				if s == p {
					idx = i
					break
				}
			}
			chain := make([]Key, 0, len(stack)-idx+1)
			sites := make([]Site, 0, len(stack)-idx)
			for _, s := range stack[idx:] {
				if len(s.outs) > 0 {
					chain = append(chain, s.outs[0].key)
				}
				sites = append(sites, s.site)
			}
			if len(p.outs) > 0 {
				chain = append(chain, p.outs[0].key)
			}
			cycleErr = &Diagnostic{Kind: ErrCycle, Chain: chain, Sites: sites}
			return
		}

		color[p] = 1
		stack = append(stack, p)
		for _, d := range p.deps {
			targets, _, err := c.depTargets(d, p)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			for _, t := range targets {
				if t.p.scoped && !p.scoped {
					errs = append(errs, &Diagnostic{
						Kind:  ErrScopeViolation,
						Chain: []Key{d.key},
						Sites: []Site{p.site, t.p.site},
						Hint:  "scoped component can only be injected into a scoped provider",
					})
					continue
				}
				visit(t.p)
			}
		}
		stack = stack[:len(stack)-1]
		color[p] = 2
		order = append(order, p)
	}

	for _, p := range c.providers {
		visit(p)
	}
	if cycleErr != nil {
		return nil, cycleErr
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return order, nil
}

// Has сообщает, зарегистрирован ли ключ.
func (c *Container) Has(k Key) bool {
	_, ok := c.byKey[k]
	return ok
}

// Validate проверяет весь граф, не вызывая конструкторы.
func (c *Container) Validate() error {
	_, err := c.sort()
	return err
}
