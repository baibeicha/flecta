// Package di реализует граф компонентов: ключи, топологию, резолв.
//
// Движок ничего не знает о фасаде: контейнер принимает определения,
// валидирует граф и строит компоненты в топологическом порядке.
package di

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
)

var (
	// ErrNotFound — компонент не найден и реализатор не выводится однозначно.
	ErrNotFound = errors.New("di: component not found")
	// ErrAmbiguous — несколько реализаторов и нет Primary.
	ErrAmbiguous = errors.New("di: ambiguous component")
	// ErrCycle — цикл зависимостей.
	ErrCycle = errors.New("di: dependency cycle")
	// ErrPrivate — компонент существует, но вне области видимости.
	ErrPrivate = errors.New("di: component is private")
	// ErrDuplicate — ключ зарегистрирован дважды.
	ErrDuplicate = errors.New("di: duplicate component")
	// ErrInvalid — некорректное определение провайдера.
	ErrInvalid = errors.New("di: invalid provider")
	// ErrBuild — ошибка создания компонента.
	ErrBuild = errors.New("di: build failed")
	// ErrNotBuilt — контейнер не собран.
	ErrNotBuilt = errors.New("di: container is not built")
	// ErrScopedLookup — scoped-компонент запрошен у контейнера, а не у scope.
	ErrScopedLookup = errors.New("di: scoped component must be resolved from a Scope")
)

// Key — композитный ключ узла графа.
type Key struct {
	Type  reflect.Type
	Name  string
	Group string
}

func (k Key) String() string {
	if k.Type == nil {
		return "<nil>"
	}
	s := k.Type.String()
	if k.Name != "" {
		s += "#" + k.Name
	}
	if k.Group != "" {
		s += "[" + k.Group + "]"
	}
	return s
}

// Site — место регистрации компонента.
type Site struct {
	File string
	Line int
	Func string
}

func (s Site) String() string {
	if s.File == "" {
		return "<unknown>"
	}
	return fmt.Sprintf("%s:%d", s.File, s.Line)
}

// Diagnostic — ошибка графа: вид, цепочка, места регистрации, подсказка.
type Diagnostic struct {
	Kind  error
	Chain []Key
	Sites []Site
	Hint  string
	Err   error
}

func (d *Diagnostic) Error() string {
	var b strings.Builder
	b.WriteString("di: ")
	if d.Kind != nil {
		b.WriteString(strings.TrimPrefix(d.Kind.Error(), "di: "))
	} else {
		b.WriteString("error")
	}
	if len(d.Chain) > 0 {
		b.WriteString(": ")
		for i, k := range d.Chain {
			if i > 0 {
				b.WriteString(" -> ")
			}
			b.WriteString(k.String())
		}
	}
	if d.Err != nil {
		b.WriteString(": ")
		b.WriteString(d.Err.Error())
	}
	for _, s := range d.Sites {
		b.WriteString("\n  ")
		b.WriteString(s.String())
		if s.Func != "" {
			b.WriteString(" (")
			b.WriteString(s.Func)
			b.WriteString(")")
		}
	}
	if d.Hint != "" {
		b.WriteString("\n  hint: ")
		b.WriteString(d.Hint)
	}
	return b.String()
}

func (d *Diagnostic) Unwrap() []error {
	errs := make([]error, 0, 2)
	if d.Kind != nil {
		errs = append(errs, d.Kind)
	}
	if d.Err != nil {
		errs = append(errs, d.Err)
	}
	return errs
}

// In помечает структуру параметров конструктора.
type In struct{}

func (In) isIn() {}

// Out помечает структуру результатов конструктора.
type Out struct{}

func (Out) isOut() {}

type (
	inMarker  interface{ isIn() }
	outMarker interface{ isOut() }
)

var (
	inMarkerType  = reflect.TypeFor[inMarker]()
	outMarkerType = reflect.TypeFor[outMarker]()
	inType        = reflect.TypeFor[In]()
	outType       = reflect.TypeFor[Out]()
	ctxType       = reflect.TypeFor[context.Context]()
	errType       = reflect.TypeFor[error]()
)

func isInStruct(t reflect.Type) bool {
	return t.Kind() == reflect.Struct && t.Implements(inMarkerType)
}

func isOutStruct(t reflect.Type) bool {
	return t.Kind() == reflect.Struct && t.Implements(outMarkerType)
}

func invalidf(format string, args ...any) error {
	return &Diagnostic{Kind: ErrInvalid, Err: fmt.Errorf(format, args...)}
}

// Provider — определение одного компонента.
type Provider struct {
	// Ctor — конструктор; взаимоисключим с Value и Type.
	Ctor any
	// Value — готовый инстанс; взаимоисключим с Ctor и Type.
	Value any
	// Type — тип для Auto: аллоцируется new(T), поля заполняются тегами.
	Type reflect.Type
	// Name и Group попадают в ключ результата.
	Name  string
	Group string
	// As — дополнительные интерфейсные ключи.
	As []reflect.Type
	// Private ограничивает видимость пакетом регистрации.
	Private bool
	// Primary помечает реализатор как предпочитаемый.
	Primary bool
	// Scoped делает компонент экземпляром на scope.
	Scoped bool
	// Override заменяет компоненты с теми же ключами.
	Override bool
	// Site и Pkg заполняет фасад (file:line и путь пакета регистрации).
	Site Site
	Pkg  string
}

type provider struct {
	id      int
	ctor    reflect.Value
	ctorTyp reflect.Type
	hasErr  bool
	auto    reflect.Type
	value   reflect.Value

	deps   []dep
	fields []fieldSpec
	outs   []out

	site    Site
	pkg     string
	private bool
	primary bool
	scoped  bool
	decor   bool

	state int // 0 — не собран, 1 — в процессе, 2 — собран
	vals  []reflect.Value
}

type out struct {
	key   Key
	idx   int
	field int
	alias bool
}

type fieldSpec struct {
	outIdx    int
	fieldIdx  int
	fieldName string
	fieldType reflect.Type
	depIdx    int
	valueExpr string
	hasValue  bool
}

type dep struct {
	paramIdx int
	fieldIdx int
	holder   reflect.Type
	key      Key
	optional bool
	multi    bool
	collect  bool
	elem     reflect.Type
	group    string
	forced   *provider
}

func (p *provider) outValue(o out) reflect.Value {
	if o.field < 0 {
		return p.vals[o.idx]
	}
	return p.vals[o.idx].Field(o.field)
}

func (p *provider) outByKey(k Key) (out, bool) {
	for _, o := range p.outs {
		if o.key == k {
			return o, true
		}
	}
	return out{}, false
}

func (p *provider) outAssignableTo(t reflect.Type) (out, bool) {
	for _, o := range p.outs {
		if o.alias {
			continue
		}
		if o.key.Type.AssignableTo(t) {
			return o, true
		}
	}
	return out{}, false
}

func (p *provider) keys() []Key {
	keys := make([]Key, 0, len(p.outs))
	for _, o := range p.outs {
		keys = append(keys, o.key)
	}
	return keys
}

// Container — граф компонентов.
type Container struct {
	providers  []*provider
	byKey      map[Key]*provider
	order      []*provider
	values     ValueResolver
	decorators []*decoratorSpec

	built     bool
	startOnce sync.Once
	startErr  error
	closed    bool
	applied   bool
}

// Decorator — описание декоратора компонента.
type Decorator struct {
	// Fn — func(T) T или func(T) (T, error).
	Fn      any
	Name    string
	Group   string
	Private bool
	Site    Site
	Pkg     string
}

type decoratorSpec struct {
	fn      reflect.Value
	typ     reflect.Type
	hasErr  bool
	name    string
	group   string
	private bool
	site    Site
	pkg     string
}

// ValueResolver резолвит value-теги (плейсхолдеры) в типизированное значение.
type ValueResolver func(expr string, typ reflect.Type) (reflect.Value, error)

// New создаёт пустой контейнер.
func New() *Container { return &Container{byKey: make(map[Key]*provider)} }

// UseValues подключает резолвер value-тегов.
func (c *Container) UseValues(fn ValueResolver) { c.values = fn }

// Decorate регистрирует декоратор: оборачивает компонент, не заменяя провайдер.
func (c *Container) Decorate(d Decorator) error {
	ft := reflect.TypeOf(d.Fn)
	if ft == nil || ft.Kind() != reflect.Func {
		return invalidf("decorator must be a function, got %T", d.Fn)
	}
	if ft.IsVariadic() || ft.NumIn() != 1 {
		return invalidf("decorator %s must take exactly one non-variadic argument", ft)
	}
	numOut := ft.NumOut()
	hasErr := numOut == 2 && ft.Out(1) == errType
	if !hasErr && numOut != 1 {
		return invalidf("decorator %s must return T or (T, error)", ft)
	}
	if !ft.Out(0).AssignableTo(ft.In(0)) {
		return invalidf("decorator %s must return a value assignable to %s", ft, ft.In(0))
	}
	c.decorators = append(c.decorators, &decoratorSpec{
		fn:      reflect.ValueOf(d.Fn),
		typ:     ft.In(0),
		hasErr:  hasErr,
		name:    d.Name,
		group:   d.Group,
		private: d.Private,
		site:    d.Site,
		pkg:     d.Pkg,
	})
	return nil
}

// Provide регистрирует компонент.
func (c *Container) Provide(p Provider) error {
	np, err := c.compile(p)
	if err != nil {
		return err
	}
	if p.Override {
		c.removeByKeys(np.keys())
	} else {
		for _, o := range np.outs {
			if old, ok := c.byKey[o.key]; ok {
				return &Diagnostic{
					Kind:  ErrDuplicate,
					Chain: []Key{o.key},
					Sites: []Site{old.site, np.site},
					Err:   fmt.Errorf("%s registered twice", o.key),
				}
			}
		}
	}
	np.id = len(c.providers)
	c.providers = append(c.providers, np)
	for _, o := range np.outs {
		c.byKey[o.key] = np
	}
	return nil
}

func (c *Container) removeByKeys(keys []Key) {
	kill := make(map[*provider]bool, len(keys))
	for _, k := range keys {
		if p, ok := c.byKey[k]; ok {
			kill[p] = true
		}
	}
	if len(kill) == 0 {
		return
	}
	keep := c.providers[:0]
	for _, p := range c.providers {
		if kill[p] {
			for _, o := range p.outs {
				delete(c.byKey, o.key)
			}
			continue
		}
		keep = append(keep, p)
	}
	c.providers = keep
}

func (c *Container) compile(p Provider) (*provider, error) {
	np := &provider{
		site:    p.Site,
		pkg:     p.Pkg,
		private: p.Private,
		primary: p.Primary,
		scoped:  p.Scoped,
	}

	switch {
	case p.Ctor != nil && (p.Value != nil || p.Type != nil):
		return nil, invalidf("provide %s: Ctor, Value and Type are mutually exclusive", p.Site)
	case p.Value != nil && p.Type != nil:
		return nil, invalidf("provide %s: Value and Type are mutually exclusive", p.Site)
	}

	switch {
	case p.Value != nil:
		v := reflect.ValueOf(p.Value)
		if !v.IsValid() {
			return nil, invalidf("provide %s: nil value", p.Site)
		}
		if isNilValue(v) {
			return nil, invalidf("provide %s: nil %s (typed nil is not allowed)", p.Site, v.Type())
		}
		np.value = v
		np.outs = []out{{key: Key{Type: v.Type(), Name: p.Name, Group: p.Group}, idx: 0, field: -1}}

	case p.Type != nil:
		t := p.Type
		elem := t
		if t.Kind() == reflect.Ptr {
			elem = t.Elem()
		}
		if elem.Kind() != reflect.Struct {
			return nil, invalidf("provide %s: Auto requires a struct type, got %s", p.Site, t)
		}
		np.auto = elem
		np.outs = []out{{key: Key{Type: reflect.PointerTo(elem), Name: p.Name, Group: p.Group}, idx: 0, field: -1}}
		if err := np.compileStructFields(elem, 0); err != nil {
			return nil, err
		}

	default:
		if err := np.compileCtor(p.Ctor, p); err != nil {
			return nil, err
		}
	}

	if err := np.compileAs(p.As); err != nil {
		return nil, err
	}
	if np.scoped {
		n := 0
		for _, o := range np.outs {
			if !o.alias {
				n++
			}
		}
		if n != 1 {
			return nil, invalidf("provide %s: scoped provider must expose exactly one component", p.Site)
		}
	}
	return np, nil
}

func isNilValue(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.Ptr, reflect.Interface, reflect.Map, reflect.Slice, reflect.Func, reflect.Chan:
		return v.IsNil()
	}
	return false
}

func (np *provider) compileCtor(ctor any, p Provider) error {
	ft := reflect.TypeOf(ctor)
	if ft == nil || ft.Kind() != reflect.Func {
		return invalidf("provide %s: constructor must be a function, got %T", p.Site, ctor)
	}
	if ft.IsVariadic() {
		return invalidf("provide %s: variadic constructor %s is not supported", p.Site, ft)
	}
	np.ctor = reflect.ValueOf(ctor)
	np.ctorTyp = ft

	numOut := ft.NumOut()
	if numOut > 0 && ft.Out(numOut-1) == errType {
		np.hasErr = true
		numOut--
	}
	if numOut == 0 {
		return invalidf("provide %s: constructor %s returns no components", p.Site, ft)
	}

	outStructs := 0
	for i := range numOut {
		if isOutStruct(ft.Out(i)) {
			outStructs++
		}
	}
	if outStructs > 0 {
		if numOut != 1 {
			return invalidf("provide %s: Out struct must be the only result of %s", p.Site, ft)
		}
		if err := np.compileOutStruct(ft.Out(0), p); err != nil {
			return err
		}
	} else {
		for i := range numOut {
			np.outs = append(np.outs, out{
				key:   Key{Type: ft.Out(i), Name: p.Name, Group: p.Group},
				idx:   i,
				field: -1,
			})
			if rt := ft.Out(i); rt.Kind() == reflect.Ptr && rt.Elem().Kind() == reflect.Struct {
				if err := np.compileStructFields(rt.Elem(), i); err != nil {
					return err
				}
			}
		}
	}

	for i := range ft.NumIn() {
		if err := np.compileParam(i, ft.In(i)); err != nil {
			return err
		}
	}
	return nil
}

func (np *provider) compileStructFields(t reflect.Type, outIdx int) error {
	for i := range t.NumField() {
		f := t.Field(i)
		injectTag, hasInject := f.Tag.Lookup("inject")
		valueExpr, hasValue := f.Tag.Lookup("value")
		if !hasInject && !hasValue {
			continue
		}
		if hasInject && hasValue {
			return invalidf("provide %s: field %s of %s: inject and value are mutually exclusive", np.site, f.Name, t)
		}
		if !f.IsExported() {
			return invalidf("provide %s: field %s of %s: must be exported", np.site, f.Name, t)
		}
		if hasInject {
			if injectTag == "-" {
				continue
			}
			name, optional := parseInjectTag(injectTag)
			d := dep{
				paramIdx: -1,
				fieldIdx: -1,
				key:      Key{Type: f.Type, Name: name},
				optional: optional,
			}
			if f.Type.Kind() == reflect.Slice {
				d.multi = true
				d.elem = f.Type.Elem()
			}
			depIdx := len(np.deps)
			np.deps = append(np.deps, d)
			np.fields = append(np.fields, fieldSpec{
				outIdx:    outIdx,
				fieldIdx:  f.Index[0],
				fieldName: f.Name,
				fieldType: f.Type,
				depIdx:    depIdx,
			})
			continue
		}
		np.fields = append(np.fields, fieldSpec{
			outIdx:    outIdx,
			fieldIdx:  f.Index[0],
			fieldName: f.Name,
			fieldType: f.Type,
			depIdx:    -1,
			valueExpr: valueExpr,
			hasValue:  true,
		})
	}
	return nil
}

func (np *provider) compileOutStruct(t reflect.Type, p Provider) error {
	for f := range t.Fields() {
		if f.Type == outType {
			continue
		}
		if !f.IsExported() {
			return invalidf("provide %s: field %s of %s must be exported", p.Site, f.Name, t)
		}
		key := Key{Type: f.Type, Name: p.Name, Group: p.Group}
		if tag, ok := f.Tag.Lookup("name"); ok && tag != "" {
			key.Name = tag
		}
		if tag, ok := f.Tag.Lookup("group"); ok && tag != "" {
			key.Group = tag
		}
		np.outs = append(np.outs, out{key: key, idx: 0, field: f.Index[0]})
	}
	if len(np.outs) == 0 {
		return invalidf("provide %s: Out struct %s has no exported fields", p.Site, t)
	}
	return nil
}

func (np *provider) compileParam(idx int, t reflect.Type) error {
	if t == ctxType {
		np.deps = append(np.deps, dep{paramIdx: idx, fieldIdx: -1, key: Key{Type: t}})
		return nil
	}
	if isInStruct(t) {
		return np.compileInStruct(idx, t)
	}
	return np.addDep(idx, -1, t, "", "", false)
}

func (np *provider) compileInStruct(paramIdx int, t reflect.Type) error {
	for f := range t.Fields() {
		if f.Type == inType {
			continue
		}
		if !f.IsExported() {
			return invalidf("field %s of %s must be exported", f.Name, t)
		}
		name := f.Tag.Get("name")
		group := f.Tag.Get("group")
		optional := strings.TrimSpace(f.Tag.Get("optional")) == "true"
		if err := np.addDep(paramIdx, f.Index[0], f.Type, name, group, optional); err != nil {
			return err
		}
		if n := len(np.deps) - 1; n >= 0 {
			np.deps[n].holder = t
		}
	}
	return nil
}

func (np *provider) addDep(paramIdx, fieldIdx int, t reflect.Type, name, group string, optional bool) error {
	if group != "" {
		if t.Kind() != reflect.Slice {
			return invalidf("dependency %s with group tag must be a slice", t)
		}
		np.deps = append(np.deps, dep{
			paramIdx: paramIdx,
			fieldIdx: fieldIdx,
			key:      Key{Type: t, Name: name, Group: group},
			multi:    true,
			collect:  true,
			elem:     t.Elem(),
			group:    group,
			optional: optional,
		})
		return nil
	}
	if t.Kind() == reflect.Slice {
		np.deps = append(np.deps, dep{
			paramIdx: paramIdx,
			fieldIdx: fieldIdx,
			key:      Key{Type: t, Name: name},
			multi:    true,
			elem:     t.Elem(),
			optional: optional,
		})
		return nil
	}
	np.deps = append(np.deps, dep{
		paramIdx: paramIdx,
		fieldIdx: fieldIdx,
		key:      Key{Type: t, Name: name},
		optional: optional,
	})
	return nil
}

func (np *provider) compileAs(as []reflect.Type) error {
	base := append([]out(nil), np.outs...)
	for _, iface := range as {
		if iface.Kind() != reflect.Interface {
			return invalidf("As requires an interface, got %s", iface)
		}
		found := false
		for _, o := range base {
			if !o.key.Type.Implements(iface) {
				continue
			}
			np.outs = append(np.outs, out{
				key:   Key{Type: iface, Name: o.key.Name, Group: o.key.Group},
				idx:   o.idx,
				field: o.field,
				alias: true,
			})
			found = true
		}
		if !found {
			return invalidf("%s does not implement %s", baseTypes(base), iface)
		}
	}
	return nil
}

func baseTypes(outs []out) string {
	seen := make([]string, 0, len(outs))
	uniq := map[string]bool{}
	for _, o := range outs {
		if uniq[o.key.Type.String()] {
			continue
		}
		uniq[o.key.Type.String()] = true
		seen = append(seen, o.key.Type.String())
	}
	return strings.Join(seen, ", ")
}

// ResolveOption — опция резолва по имени/группе/optional.
type ResolveOption interface{ isResolveOption() }

type resolveOption struct {
	name     string
	group    string
	optional bool
}

func (resolveOption) isResolveOption() {}

// WithName резолвит компонент по имени.
func WithName(name string) ResolveOption { return resolveOption{name: name} }

// WithGroup резолвит компонент по группе.
func WithGroup(group string) ResolveOption { return resolveOption{group: group} }

// Optional разрешает отсутствие компонента.
func Optional() ResolveOption { return resolveOption{optional: true} }

// Resolver — негенерик-граница для моков: generic-метод интерфейс не реализует.
type Resolver interface {
	ResolveInto(dst any, opts ...ResolveOption) error
	Validate() error
}

// Resolve — типизированный сахар над Resolver.
func Resolve[T any](r Resolver, opts ...ResolveOption) (T, error) {
	var zero T
	if err := r.ResolveInto(&zero, opts...); err != nil {
		return zero, err
	}
	return zero, nil
}

var _ Resolver = (*Container)(nil)
