// Package flecta — модульный фреймворк для веб-приложений и микросервисов.
//
// Фасад над тремя подсистемами:
//
//	di     — граф компонентов;
//	config — секции, плейсхолдеры, Props;
//	events — внутрипроцессная шина событий.
//
// Компоненты регистрируются в main (Run) или в init пакета (Use).
package flecta

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"syscall"

	"github.com/baibeicha/flecta/config"
	"github.com/baibeicha/flecta/di"
	"github.com/baibeicha/flecta/events"
	"github.com/baibeicha/flecta/log"
)

// Component — описание компонента графа.
type Component interface{ isComponent() }

// Option — настройка приложения, передаётся в Run/New рядом с компонентами.
type Option interface{ isOption() }

type componentKind int

const (
	kindOf componentKind = iota
	kindAuto
	kindValue
	kindConfig
	kindMock
	kindDecorate
)

type component struct {
	kind componentKind
	ctor any
	val  any
	typ  reflect.Type
	opts []Opt
	site di.Site
	pkg  string
}

func (*component) isComponent() {}

// Of регистрирует компонент по конструктору.
func Of(ctor any, opts ...Opt) Component {
	site, pkg := captureSite(2)
	return &component{kind: kindOf, ctor: ctor, typ: reflect.TypeOf(ctor), opts: opts, site: site, pkg: pkg}
}

// Auto регистрирует компонент по типу структуры: поля заполняются тегами inject/value.
func Auto[T any](opts ...Opt) Component {
	site, pkg := captureSite(2)
	return &component{kind: kindAuto, typ: reflect.TypeFor[T](), opts: opts, site: site, pkg: pkg}
}

// Value регистрирует готовый инстанс под его точным типом.
func Value[T any](v T, opts ...Opt) Component {
	site, pkg := captureSite(2)
	return &component{kind: kindValue, val: v, typ: reflect.TypeFor[T](), opts: opts, site: site, pkg: pkg}
}

// Config регистрирует секцию конфига под путём flecta.<модуль>.
func Config[T any](opts ...Opt) Component {
	site, pkg := captureSite(2)
	return &component{kind: kindConfig, typ: reflect.TypeFor[T](), opts: opts, site: site, pkg: pkg}
}

// Mock подменяет компонент: конструктор, инстанс или модификатор func(*T).
func Mock[T any](v T, opts ...Opt) Component {
	site, pkg := captureSite(2)
	return &component{kind: kindMock, val: v, typ: reflect.TypeFor[T](), opts: opts, site: site, pkg: pkg}
}

// Decorate оборачивает уже зарегистрированный компонент: func(T) T.
func Decorate(fn any, opts ...Opt) Component {
	site, pkg := captureSite(2)
	return &component{kind: kindDecorate, ctor: fn, typ: reflect.TypeOf(fn), opts: opts, site: site, pkg: pkg}
}

func captureSite(skip int) (di.Site, string) {
	pc, file, line, ok := runtime.Caller(skip)
	if !ok {
		return di.Site{}, ""
	}
	site := di.Site{File: file, Line: line}
	fn := runtime.FuncForPC(pc)
	if fn == nil {
		return site, ""
	}
	name := fn.Name()
	site.Func = name
	return site, pkgOf(name)
}

func pkgOf(sym string) string {
	slash := strings.LastIndex(sym, "/")
	name := sym[slash+1:]
	dot := strings.IndexByte(name, '.')
	if dot < 0 {
		return sym
	}
	return sym[:slash+1+dot]
}

var (
	registryMu   sync.Mutex
	registry     []any
	registryOnce = map[any]struct{}{}
)

type module struct {
	items []any
}

func (*module) isComponent() {}

// Module объединяет компоненты и опции в stateless-бандл, который можно
// передавать в New/Run/Use без глобального состояния.
func Module(items ...any) Component {
	return &module{items: normalize(items, 3)}
}

// Use добавляет компоненты в глобальный реестр (обычно из init).
// Ошибки регистрации не паникуют, а накапливаются до Build.
func Use(items ...any) {
	normalized := normalize(items, 3)
	registryMu.Lock()
	defer registryMu.Unlock()
	registry = append(registry, normalized...)
}

// UseOnce идемпотентно добавляет элементы в глобальный реестр под ключом key.
// Повторные вызовы с тем же ключом игнорируются до вызова ResetRegistry.
func UseOnce(key any, items ...any) {
	normalized := normalize(items, 3)
	registryMu.Lock()
	defer registryMu.Unlock()
	if _, seen := registryOnce[key]; seen {
		return
	}
	registryOnce[key] = struct{}{}
	registry = append(registry, normalized...)
}

// ResetRegistry очищает глобальный реестр и ключи UseOnce (для тестов).
func ResetRegistry() {
	registryMu.Lock()
	defer registryMu.Unlock()
	registry = nil
	clear(registryOnce)
}

// New создаёт приложение из глобального реестра и явных компонентов.
func New(items ...any) *App {
	normalized := normalize(items, 3)
	registryMu.Lock()
	all := make([]any, 0, len(registry)+len(normalized))
	all = append(all, registry...)
	all = append(all, normalized...)
	registryMu.Unlock()

	return &App{items: all}
}

// normalize превращает голые конструкторы в компоненты и разворачивает Module.
func normalize(items []any, skip int) []any {
	out := make([]any, 0, len(items))
	for _, it := range items {
		if m, ok := it.(*module); ok {
			out = append(out, m.items...)
			continue
		}
		if rt := reflect.TypeOf(it); rt != nil && rt.Kind() == reflect.Func {
			if _, ok := it.(Component); !ok {
				site, pkg := captureSite(skip)
				out = append(out, &component{kind: kindOf, ctor: it, typ: rt, site: site, pkg: pkg})
				continue
			}
		}
		out = append(out, it)
	}
	return out
}

// App — приложение: определения компонентов плюс собранный граф.
type App struct {
	items []any

	c      *di.Container
	loader *config.Loader
	bus    *events.Bus
	comps  []*component

	logger    *slog.Logger
	logCloser io.Closer

	mu     sync.Mutex
	built  bool
	closed bool
	err    error
}

// Build выполняет фазы Collect..Init. Повторный вызов возвращает ту же ошибку.
func (a *App) Build(ctx context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.built {
		return a.err
	}
	a.built = true
	if err := a.build(ctx); err != nil {
		a.err = err
		_ = a.close(ctx)
	}
	return a.err
}

func (a *App) build(ctx context.Context) error {
	comps, loader, busOpts, err := a.prepare()
	if err != nil {
		return err
	}
	a.comps = comps

	if err := loader.Load(ctx); err != nil {
		return err
	}
	a.loader = loader

	a.c = di.New()
	a.c.UseValues(func(expr string, t reflect.Type) (reflect.Value, error) {
		return loader.ResolveValue(expr, t)
	})

	for _, c := range comps {
		if c.kind != kindConfig {
			continue
		}
		v, ok := loader.Value(c.typ)
		if !ok {
			return fmt.Errorf("flecta: config section %s is not loaded", c.typ)
		}
		if err := a.c.Provide(di.Provider{
			Value:   v,
			Private: hasOpt(c.opts, optPrivate),
			Site:    c.site,
			Pkg:     c.pkg,
		}); err != nil {
			return err
		}
	}

	for _, c := range comps {
		if c.kind == kindConfig || c.kind == kindMock || c.kind == kindDecorate {
			continue
		}
		p, err := providerOf(c)
		if err != nil {
			return err
		}
		if err := a.c.Provide(p); err != nil {
			return err
		}
	}

	for _, c := range comps {
		if c.kind != kindMock || isPatchFn(reflect.TypeOf(c.val)) {
			continue
		}
		p, err := providerOf(c)
		if err != nil {
			return err
		}
		p.Override = true
		if err := a.c.Provide(p); err != nil {
			return err
		}
	}

	for _, c := range comps {
		if c.kind != kindMock || !isPatchFn(reflect.TypeOf(c.val)) {
			continue
		}
		d := di.Decorator{Fn: patchWrapper(reflect.ValueOf(c.val)), Site: c.site, Pkg: c.pkg}
		applyDecoratorOpts(&d, c.opts)
		if err := a.c.Decorate(d); err != nil {
			return err
		}
	}

	for _, c := range comps {
		if c.kind != kindDecorate {
			continue
		}
		d := di.Decorator{Fn: c.ctor, Site: c.site, Pkg: c.pkg}
		applyDecoratorOpts(&d, c.opts)
		if err := a.c.Decorate(d); err != nil {
			return err
		}
	}

	if !a.c.Has(di.Key{Type: reflect.TypeFor[*di.Container]()}) {
		if err := a.c.Provide(di.Provider{Value: a.c}); err != nil {
			return err
		}
	}

	busKey := di.Key{Type: reflect.TypeFor[*events.Bus]()}
	emitterKey := di.Key{Type: reflect.TypeFor[events.Emitter]()}
	hasBus := a.c.Has(busKey)
	hasEmitter := a.c.Has(emitterKey)

	a.bus = events.New(busOpts...)
	switch {
	case !hasBus && !hasEmitter:
		if err := a.c.Provide(di.Provider{
			Value: a.bus,
			As:    []reflect.Type{reflect.TypeFor[events.Emitter]()},
		}); err != nil {
			return err
		}
	case hasBus && !hasEmitter:
		if err := a.c.Provide(di.Provider{
			Ctor: func(b *events.Bus) events.Emitter { return b },
		}); err != nil {
			return err
		}
	case !hasBus && hasEmitter:
		if err := a.c.Provide(di.Provider{Value: a.bus}); err != nil {
			return err
		}
	}

	loggerKey := di.Key{Type: reflect.TypeFor[*slog.Logger]()}
	switch {
	case a.logger != nil:
		if !a.c.Has(loggerKey) {
			if err := a.c.Provide(di.Provider{Value: a.logger}); err != nil {
				return err
			}
		}
		slog.SetDefault(a.logger)
	case !a.c.Has(loggerKey):
		cfg := log.Default()
		if v, ok := loader.Value(reflect.TypeFor[log.LogSection]()); ok {
			if ls, ok := v.(*log.LogSection); ok {
				cfg = *ls
			}
		}
		l, closer, err := log.New(cfg)
		if err != nil {
			return err
		}
		a.logger, a.logCloser = l, closer
		if err := a.c.Provide(di.Provider{Value: l}); err != nil {
			return err
		}
	}

	if err := a.c.Build(ctx); err != nil {
		return err
	}
	if b, err := a.c.Resolve[*events.Bus](); err == nil {
		a.bus = b
	}
	if a.logger == nil {
		if l, err := a.c.Resolve[*slog.Logger](); err == nil {
			a.logger = l
			slog.SetDefault(l)
		}
	}
	if err := a.attach(); err != nil {
		return err
	}
	return a.c.Start(ctx)
}

func (a *App) prepare() ([]*component, *config.Loader, []events.Option, error) {
	var (
		comps   []*component
		opts    []*option
		busOpts []events.Option
	)
	for _, it := range a.items {
		switch v := it.(type) {
		case *component:
			comps = append(comps, v)
		case *option:
			opts = append(opts, v)
		default:
			return nil, nil, nil, fmt.Errorf("flecta: cannot use %T as a component", it)
		}
	}

	var loaderOpts []config.Option
	for _, o := range opts {
		switch o.kind {
		case optionWithConfig:
			loaderOpts = append(loaderOpts, config.WithFile(o.path))
		case optionWithProfile:
			loaderOpts = append(loaderOpts, config.WithProfile(o.names...))
		case optionSet:
			loaderOpts = append(loaderOpts, config.Set(o.path, o.value))
		case optionLenient:
			loaderOpts = append(loaderOpts, config.Lenient())
		case optionEvents:
			busOpts = append(busOpts, o.opts...)
		case optionLogger:
			a.logger = o.logger
		}
	}

	loader := config.New(loaderOpts...)
	if !hasConfigType(comps, reflect.TypeFor[log.LogSection]()) {
		site, pkg := captureSite(2)
		comps = append(comps, &component{kind: kindConfig, typ: reflect.TypeFor[log.LogSection](), site: site, pkg: pkg})
	}
	registered := make(map[reflect.Type]bool, len(comps)+1)
	for _, c := range comps {
		if c.kind != kindConfig {
			continue
		}
		if registered[c.typ] {
			continue // дубль Config[T] — молчаливое no-op
		}
		registered[c.typ] = true
		path := "flecta." + moduleName(c.typ)
		if p := optString(c.opts, optPath); p != "" {
			path = "flecta." + strings.TrimPrefix(p, "flecta.")
		}
		if err := loader.Register(config.Section{
			Path: path,
			Type: c.typ,
			File: c.site.File,
			Line: c.site.Line,
		}); err != nil {
			return nil, nil, nil, err
		}
	}
	return comps, loader, busOpts, nil
}

// isPatchFn распознаёт модификатор Mock(func(*T)).
func isPatchFn(t reflect.Type) bool {
	if t == nil || t.Kind() != reflect.Func {
		return false
	}
	return t.NumIn() == 1 && t.NumOut() == 0 && t.In(0).Kind() == reflect.Ptr
}

// patchWrapper превращает func(*T) в декоратор func(*T) *T.
func patchWrapper(fn reflect.Value) any {
	in := fn.Type().In(0)
	wrapper := reflect.FuncOf([]reflect.Type{in}, []reflect.Type{in}, false)
	return reflect.MakeFunc(wrapper, func(args []reflect.Value) []reflect.Value {
		fn.Call(args)
		return args
	}).Interface()
}

func applyDecoratorOpts(d *di.Decorator, opts []Opt) {
	for _, o := range opts {
		v, ok := o.(*opt)
		if !ok {
			continue
		}
		switch v.kind {
		case optName:
			d.Name = v.name
		case optGroup:
			d.Group = v.group
		case optPrivate:
			d.Private = true
		}
	}
}

// hasConfigType сообщает, зарегистрирована ли секция данного типа.
func hasConfigType(comps []*component, t reflect.Type) bool {
	for _, c := range comps {
		if c.kind == kindConfig && c.typ == t {
			return true
		}
	}
	return false
}

func providerOf(c *component) (di.Provider, error) {
	p := di.Provider{Site: c.site, Pkg: c.pkg}
	switch c.kind {
	case kindOf:
		if c.ctor == nil {
			return p, errors.New("flecta: nil constructor")
		}
		p.Ctor = c.ctor
	case kindAuto:
		p.Type = c.typ
	case kindValue:
		p.Value = c.val
	case kindMock:
		if c.val != nil && reflect.TypeOf(c.val).Kind() == reflect.Func {
			p.Ctor = c.val
		} else {
			p.Value = c.val
		}
	default:
		return p, fmt.Errorf("flecta: unsupported component kind %d", c.kind)
	}
	for _, o := range c.opts {
		v, ok := o.(*opt)
		if !ok {
			continue
		}
		switch v.kind {
		case optAs:
			p.As = append(p.As, v.typ)
		case optName:
			p.Name = v.name
		case optGroup:
			p.Group = v.group
		case optPrivate:
			p.Private = true
		case optPrimary:
			p.Primary = true
		case optScoped:
			p.Scoped = true
		}
	}
	return p, nil
}

// attach подписывает компоненты с методом Handle(ctx, E) error на шину.
func (a *App) attach() error {
	skip := make(map[reflect.Type]bool)
	for _, c := range a.comps {
		if !hasOpt(c.opts, optNotListener) {
			continue
		}
		t := c.typ
		if t != nil && t.Kind() != reflect.Ptr && c.kind != kindOf {
			t = reflect.PointerTo(t)
		}
		if t != nil {
			skip[t] = true
		}
	}

	var errs []error
	for _, inst := range a.c.All() {
		rt := reflect.TypeOf(inst)
		if rt == nil || skip[rt] {
			continue
		}
		evType, ok := listenerEvent(rt)
		if !ok {
			continue
		}
		m := reflect.ValueOf(inst).MethodByName("Handle")
		handler := func(ctx context.Context, v any) error {
			out := m.Call([]reflect.Value{reflect.ValueOf(ctx), reflect.ValueOf(v)})
			if e, ok := out[0].Interface().(error); ok {
				return e
			}
			return nil
		}
		if _, err := a.bus.SubscribeAny(evType, handler); err != nil {
			errs = append(errs, fmt.Errorf("flecta: subscribe %s: %w", rt, err))
		}
	}
	return errors.Join(errs...)
}

func listenerEvent(t reflect.Type) (reflect.Type, bool) {
	for m := range t.Methods() {
		if m.Name != "Handle" {
			continue
		}
		ft := m.Type
		if ft.NumIn() != 3 || ft.NumOut() != 1 {
			continue
		}
		if ft.In(1) != reflect.TypeFor[context.Context]() {
			continue
		}
		if ft.Out(0) != reflect.TypeFor[error]() {
			continue
		}
		return ft.In(2), true
	}
	return nil, false
}

// Close выполняет Shutdown компонентов и дренаж шины. Идемпотентен.
func (a *App) Close(ctx context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.close(ctx)
}

func (a *App) close(ctx context.Context) error {
	if a.closed {
		return nil
	}
	a.closed = true

	var errs []error
	if a.c != nil {
		if err := a.c.Close(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	if a.bus != nil {
		if err := a.bus.Shutdown(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	if a.logCloser != nil {
		if err := a.logCloser.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Container отдаёт контейнер для Resolve/Validate/Graph.
func (a *App) Container() *di.Container { return a.c }

// NewScope создаёт scope для per-request/tenant компонентов.
func (a *App) NewScope(ctx context.Context) *di.Scope {
	if a.c == nil {
		return nil
	}
	return a.c.NewScope(ctx)
}

// Props отдаёт эффективный конфиг.
func (a *App) Props() *config.Props {
	if a.loader == nil {
		return nil
	}
	return a.loader.Props()
}

// Run собирает приложение и блокируется до SIGINT/SIGTERM.
func Run(items ...any) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	app := New(items...)
	if err := app.Build(ctx); err != nil {
		return err
	}
	<-ctx.Done()
	return app.Close(context.WithoutCancel(ctx))
}

// WriteExample пишет шаблон конфига по секциям данного приложения.
func (a *App) WriteExample(w io.Writer) error {
	_, loader, _, err := a.prepare()
	if err != nil {
		return err
	}
	return loader.WriteExample(w)
}

// DumpConfig пишет эффективный конфиг приложения с маскировкой секретов.
func (a *App) DumpConfig(w io.Writer) error {
	_, loader, _, err := a.prepare()
	if err != nil {
		return err
	}
	if err := loader.Load(context.Background()); err != nil {
		return err
	}
	return loader.Dump(w)
}

// WriteExample пишет шаблон конфига по зарегистрированным секциям.
func WriteExample(w io.Writer) error { return New().WriteExample(w) }

// DumpConfig пишет эффективный конфиг с маскировкой секретов.
func DumpConfig(w io.Writer) error { return New().DumpConfig(w) }

// moduleName выводит имя модуля из типа секции: HTTPSection → http, DBConfig → db.
func moduleName(t reflect.Type) string {
	name := t.Name()
	if name == "" && t.Kind() == reflect.Ptr {
		name = t.Elem().Name()
	}
	for _, suffix := range []string{"Section", "Config", "Options", "Opts"} {
		if strings.HasSuffix(name, suffix) && len(name) > len(suffix) {
			name = strings.TrimSuffix(name, suffix)
			break
		}
	}
	return snake(name)
}

func snake(s string) string {
	var b strings.Builder
	runes := []rune(s)
	for i, r := range runes {
		if r >= 'A' && r <= 'Z' {
			prevLower := i > 0 && runes[i-1] >= 'a' && runes[i-1] <= 'z'
			nextLower := i+1 < len(runes) && runes[i+1] >= 'a' && runes[i+1] <= 'z'
			if i > 0 && (prevLower || nextLower) {
				b.WriteByte('_')
			}
			b.WriteRune(r + ('a' - 'A'))
			continue
		}
		if r == '-' {
			b.WriteByte('_')
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}
