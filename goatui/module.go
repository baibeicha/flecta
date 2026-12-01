package goatui

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"sync"
	"time"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/di"
	"github.com/baibeicha/flecta/events"
	"github.com/baibeicha/goatui"
	"github.com/baibeicha/goatui/pkg/router"
	"github.com/baibeicha/goatui/pkg/tea"
	"github.com/baibeicha/goatui/pkg/theme"
	"github.com/baibeicha/goatui/pkg/window"
)

// TabProvider регистрирует вкладки в *goatui.App (режим ModeApp).
//
// Все компоненты DI-контейнера, реализующие TabProvider, обнаруживаются и
// вызываются автоматически при подготовке Host.
type TabProvider interface {
	RegisterTabs(app *goatui.App)
}

// Routable регистрирует маршруты экранов в *router.Router (режим ModeWindow).
//
// Все компоненты DI-контейнера, реализующие Routable, обнаруживаются и
// вызываются автоматически при подготовке Host.
type Routable interface {
	Routes(r *router.Router)
}

// Sender отправляет сообщения в цикл событий активного TUI и позволяет
// программно завершить приложение из фоновых сервисов или обработчиков событий.
type Sender interface {
	Send(msg tea.Msg)
	Quit()
}

// inspectorPlugin позволяет встроенной панели инспектора подключаться к
// выбранному пользователем режиму (App или WindowManager), не смещая
// автоопределение ModeAuto.
type inspectorPlugin interface {
	attachApp(app *goatui.App, host *Host)
	attachRouter(r *router.Router, host *Host)
	screen() window.Screen
	inspectorRoute() string
}

type hostOptions struct {
	programOpts []tea.ProgramOption
	appSetup    func(*goatui.App)
	routerSetup func(*router.Router, *window.WindowManager)
	model       tea.Model
	onExit      func(error)
}

// Option настраивает Host, создаваемый Module/Enable/NewHostWithOptions.
type Option func(*hostOptions)

// WithProgramOptions добавляет низкоуровневые tea.ProgramOption (например,
// tea.WithDriver(mock) в тестах или настройку FPS).
func WithProgramOptions(opts ...tea.ProgramOption) Option {
	return func(o *hostOptions) {
		for _, opt := range opts {
			if opt != nil {
				o.programOpts = append(o.programOpts, opt)
			}
		}
	}
}

// WithAppSetup задаёт хук настройки *goatui.App в режиме ModeApp (горячие
// клавиши, статус-бар, стартовая вкладка) после регистрации TabProvider.
func WithAppSetup(fn func(*goatui.App)) Option {
	return func(o *hostOptions) { o.appSetup = fn }
}

// WithRouterSetup задаёт хук настройки *router.Router и *window.WindowManager
// в режиме ModeWindow (middleware, экран 404, элементы Omnibar).
func WithRouterSetup(fn func(*router.Router, *window.WindowManager)) Option {
	return func(o *hostOptions) { o.routerSetup = fn }
}

// WithModel задаёт произвольную корневую модель tea.Model (активирует ModeModel
// при Section.Mode == "auto" или "model").
func WithModel(m tea.Model) Option {
	return func(o *hostOptions) { o.model = m }
}

// WithOnExit задаёт callback, вызываемый после завершения цикла tea.Program
// (полезно в режиме Section.Background=true, чтобы узнать о выходе пользователя
// из TUI).
func WithOnExit(fn func(error)) Option {
	return func(o *hostOptions) { o.onExit = fn }
}

// HostDeps — зависимости для NewHost/NewHostWithOptions в DI.
type HostDeps struct {
	di.In

	Container *di.Container
	Config    *Section            `optional:"true"`
	Themes    *theme.ThemeManager `optional:"true"`
	Logs      *LogBuffer          `optional:"true"`
	Logger    *slog.Logger        `optional:"true"`
}

// Host управляет жизненным циклом программы GoatUI внутри flecta:
// обнаружением TabProvider/Routable, горячей перезагрузкой тем, безопасным
// логированием и остановкой при Shutdown.
type Host struct {
	container *di.Container
	cfg       Section
	themes    *theme.ThemeManager
	buf       *LogBuffer
	log       *slog.Logger
	opts      hostOptions

	initMu     sync.Mutex
	mu         sync.Mutex
	prepared   bool
	started    bool
	running    bool
	closed     bool
	mode       string
	app        *goatui.App
	router     *router.Router
	wm         *window.WindowManager
	rootModel  tea.Model
	program    *tea.Program
	inspectors []inspectorPlugin
	stopWatch  func()
	pending    []tea.Msg
	notifyCh   chan struct{}
	bgCancel   context.CancelFunc
	doneCh     chan struct{}
	runErr     error
	shutOnce   sync.Once
}

// NewHost создаёт Host с настройками по умолчанию для DI.
func NewHost(deps HostDeps) *Host {
	return NewHostWithOptions(deps)
}

// NewHostWithOptions создаёт Host с дополнительными опциями.
func NewHostWithOptions(deps HostDeps, opts ...Option) *Host {
	var o hostOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	l := deps.Logger
	if l == nil {
		l = slog.Default()
	}
	tm := deps.Themes
	if tm == nil {
		tm = theme.NewThemeManager()
	}
	cfg := normalizeSection(deps.Config)
	buf := deps.Logs
	if buf == nil {
		buf = NewLogBuffer(cfg.LogCapacity)
	}
	return &Host{
		container: deps.Container,
		cfg:       cfg,
		themes:    tm,
		buf:       buf,
		log:       l,
		opts:      o,
		notifyCh:  make(chan struct{}, 1),
		doneCh:    make(chan struct{}),
	}
}

type moduleKey struct{}

func decorateHostLogger(prev *slog.Logger) *slog.Logger {
	return wrapLogger(prev, NewLogBuffer(DefaultLogCapacity))
}

func provideLogBuffer(cfg *Section, l *slog.Logger) *LogBuffer {
	s := normalizeSection(cfg)
	if buf := bufferFromLogger(l); buf != nil {
		buf.SetCapacity(s.LogCapacity)
		return buf
	}
	return NewLogBuffer(s.LogCapacity)
}

// Module возвращает stateless-бандл интеграции с GoatUI для flecta.New(...):
// секцию flecta.goatui, *theme.ThemeManager, *LogBuffer, безопасный декоратор
// *slog.Logger и *Host (также доступный как Sender).
func Module(opts ...Option) flecta.Component {
	constructor := any(NewHost)
	if len(opts) > 0 {
		copied := append([]Option(nil), opts...)
		constructor = func(deps HostDeps) *Host {
			return NewHostWithOptions(deps, copied...)
		}
	}
	return flecta.Module(
		flecta.Config[Section](flecta.Path("goatui")),
		flecta.Of(NewThemeManager),
		flecta.Decorate(decorateHostLogger),
		flecta.Of(provideLogBuffer),
		flecta.Of(constructor, flecta.As[Sender]()),
	)
}

// Enable регистрирует модуль goatui в глобальном реестре flecta.
// Идемпотентен до вызова flecta.ResetRegistry; opts применяются при первой регистрации.
func Enable(opts ...Option) {
	flecta.UseOnce(moduleKey{}, Module(opts...))
}

// Config возвращает нормализованную конфигурацию Host.
func (h *Host) Config() Section { return h.cfg }

// Mode возвращает выбранный режим ("app", "window" или "model") после Prepare/Init.
func (h *Host) Mode() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.mode
}

// ThemeManager возвращает менеджер тем GoatUI.
func (h *Host) ThemeManager() *theme.ThemeManager { return h.themes }

// LogBuffer возвращает кольцевой буфер логов, связанный с Host.
func (h *Host) LogBuffer() *LogBuffer { return h.buf }

// App возвращает *goatui.App (не nil в режиме ModeApp после Prepare/Init).
func (h *Host) App() *goatui.App {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.app
}

// Router возвращает *router.Router (не nil в режиме ModeWindow после Prepare/Init).
func (h *Host) Router() *router.Router {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.router
}

// WindowManager возвращает *window.WindowManager (не nil в режиме ModeWindow после Prepare/Init).
func (h *Host) WindowManager() *window.WindowManager {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.wm
}

// Program возвращает собранный *tea.Program (не nil после Prepare/Init).
func (h *Host) Program() *tea.Program {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.program
}

// Done возвращается и закрывается после завершения выполнения tea.Program.Run.
func (h *Host) Done() <-chan struct{} { return h.doneCh }

// Prepare обнаруживает TabProvider/Routable/Inspector в DI, собирает модель
// выбранного режима и создаёт *tea.Program без запуска терминального цикла.
// Повторные вызовы идемпотентны.
func (h *Host) Prepare(ctx context.Context) error {
	_ = ctx
	h.initMu.Lock()
	defer h.initMu.Unlock()

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return ErrHostClosed
	}
	if h.prepared {
		h.mu.Unlock()
		return nil
	}
	h.mu.Unlock()

	if err := validateSection(h.cfg); err != nil {
		return err
	}

	disc := h.discover()
	mode, err := h.resolveMode(disc)
	if err != nil {
		return err
	}

	var (
		app       *goatui.App
		rtr       *router.Router
		wm        *window.WindowManager
		rootModel tea.Model
	)

	switch mode {
	case ModeApp:
		app = disc.app
		if app == nil {
			app = goatui.NewApp(h.cfg.Title)
		}
		for _, tp := range disc.tabProviders {
			tp.RegisterTabs(app)
		}
		for _, ins := range disc.inspectors {
			ins.attachApp(app, h)
		}
		if h.opts.appSetup != nil {
			h.opts.appSetup(app)
		}
		extra := make([]window.Screen, 0, len(disc.inspectors))
		for _, ins := range disc.inspectors {
			if scr := ins.screen(); scr != nil {
				extra = append(extra, scr)
			}
		}
		rootModel = newAppModel(app, extra)

	case ModeWindow:
		rtr = disc.router
		if rtr == nil {
			rtr = router.NewRouter()
		}
		for _, rb := range disc.routables {
			rb.Routes(rtr)
		}
		for _, ins := range disc.inspectors {
			ins.attachRouter(rtr, h)
		}
		wm = disc.wm
		if wm == nil {
			wm = window.NewWindowManager(rtr)
		}
		if h.opts.routerSetup != nil {
			h.opts.routerSetup(rtr, wm)
		}
		initialRoute := h.resolveInitialRoute(rtr, disc.inspectors)
		rootModel = &windowModel{wm: wm, initialRoute: initialRoute}

	case ModeModel:
		m := h.opts.model
		if m == nil {
			m = disc.model
		}
		if m == nil {
			return fmt.Errorf("%w: mode %q requires WithModel(...) or a tea.Model component", ErrInvalidConfig, ModeModel)
		}
		rootModel = m
	}

	pOpts := make([]tea.ProgramOption, 0, 3+len(h.opts.programOpts))
	pOpts = append(pOpts, tea.WithCatchCtrlC(h.cfg.CatchCtrlC))
	if h.cfg.FPS > 0 {
		pOpts = append(pOpts, tea.WithFPS(h.cfg.FPS))
	}
	if h.cfg.KittyKeyboard {
		pOpts = append(pOpts, tea.WithKittyKeyboard(0))
	} else {
		pOpts = append(pOpts, tea.WithoutKittyKeyboard())
	}
	pOpts = append(pOpts, h.opts.programOpts...)

	prog := tea.NewProgram(rootModel, pOpts...)

	var stopWatch func()
	if h.cfg.ThemeDir != "" && h.themes != nil {
		stopWatch = h.themes.WatchDirectory(h.cfg.ThemeDir, 500*time.Millisecond, func(t theme.Theme) {
			h.Send(theme.ThemeChangedMsg{Theme: t})
		})
	}

	h.buf.SetOnAppend(func(uint64) {
		select {
		case h.notifyCh <- struct{}{}:
		default:
		}
	})

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		if stopWatch != nil {
			stopWatch()
		}
		return ErrHostClosed
	}
	h.mode = mode
	h.app = app
	h.router = rtr
	h.wm = wm
	h.rootModel = rootModel
	h.program = prog
	h.inspectors = disc.inspectors
	h.stopWatch = stopWatch
	h.prepared = true
	h.mu.Unlock()

	return nil
}

// Init подготавливает программу GoatUI. Если Section.Background == true,
// цикл программы запускается в фоне; в противном случае его следует запустить
// в главном потоке через goatui.Run или Host.Run.
func (h *Host) Init(ctx context.Context) error {
	if err := h.Prepare(ctx); err != nil {
		return err
	}
	if !h.cfg.Background {
		return nil
	}

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return ErrHostClosed
	}
	if h.started {
		h.mu.Unlock()
		return nil
	}
	h.started = true
	bgCtx, cancel := context.WithCancel(context.Background())
	h.bgCancel = cancel
	h.mu.Unlock()

	go func() {
		defer cancel()
		err := h.runProgram(bgCtx)
		h.mu.Lock()
		h.runErr = err
		h.mu.Unlock()
		close(h.doneCh)
		if h.opts.onExit != nil {
			h.opts.onExit(err)
		}
	}()
	return nil
}

// Run запускает цикл обработки событий GoatUI в текущем (обычно главном) потоке
// и блокируется до выхода пользователя, отмены ctx или вызова Quit/Shutdown.
func (h *Host) Run(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := h.Prepare(ctx); err != nil {
		return err
	}

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return ErrHostClosed
	}
	if h.started {
		h.mu.Unlock()
		return h.Wait()
	}
	h.started = true
	h.mu.Unlock()

	err := h.runProgram(ctx)
	h.mu.Lock()
	h.runErr = err
	h.mu.Unlock()
	close(h.doneCh)
	if h.opts.onExit != nil {
		h.opts.onExit(err)
	}
	return err
}

func (h *Host) runProgram(ctx context.Context) error {
	h.mu.Lock()
	prog := h.program
	pending := h.pending
	h.pending = nil
	h.running = true
	h.mu.Unlock()

	if h.cfg.SuppressStdout {
		h.buf.SetOutputSuppressed(true)
		defer h.buf.SetOutputSuppressed(false)
	}

	pumpCtx, cancelPump := context.WithCancel(ctx)
	var wg sync.WaitGroup

	if len(pending) > 0 {
		wg.Go(func() {
			for _, msg := range pending {
				select {
				case <-pumpCtx.Done():
					return
				default:
					prog.Send(msg)
				}
			}
		})
	}

	wg.Go(func() {
		for {
			select {
			case <-pumpCtx.Done():
				return
			case <-h.notifyCh:
				prog.Send(LogAppendedMsg{Seq: h.buf.Seq()})
			}
		}
	})

	_, err := prog.Run(ctx)

	cancelPump()
	h.mu.Lock()
	h.running = false
	h.mu.Unlock()
	wg.Wait()

	return err
}

// Wait ожидает завершения программы GoatUI и возвращает ошибку её цикла.
func (h *Host) Wait() error {
	<-h.doneCh
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.runErr
}

// Send безопасно отправляет сообщение в цикл обработки событий GoatUI.
// Сообщения, отправленные до старта Run, буферизуются и доставляются при старте.
func (h *Host) Send(msg tea.Msg) {
	if msg == nil {
		return
	}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	if !h.running {
		if len(h.pending) < 128 {
			h.pending = append(h.pending, msg)
		}
		h.mu.Unlock()
		return
	}
	prog := h.program
	h.mu.Unlock()

	if prog != nil {
		prog.Send(msg)
	}
}

// Quit запрашивает корректное завершение программы GoatUI.
func (h *Host) Quit() {
	h.mu.Lock()
	prog := h.program
	bgCancel := h.bgCancel
	h.mu.Unlock()

	if prog != nil {
		prog.Quit()
		return
	}
	if bgCancel != nil {
		bgCancel()
	}
}

// Close завершает работу Host с фоновым контекстом (реализация io.Closer).
func (h *Host) Close() error {
	return h.Shutdown(context.Background())
}

// Shutdown останавливает watch-таймер тем, запрашивает завершение tea.Program
// и, если цикл был запущен, ждёт восстановления терминала до ctx.Done().
func (h *Host) Shutdown(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}

	var bgCancel context.CancelFunc
	h.shutOnce.Do(func() {
		h.mu.Lock()
		h.closed = true
		stopWatch := h.stopWatch
		h.stopWatch = nil
		prog := h.program
		bgCancel = h.bgCancel
		started := h.started
		h.mu.Unlock()

		h.buf.SetOnAppend(nil)
		if stopWatch != nil {
			stopWatch()
		}
		if prog != nil {
			prog.Quit()
		} else if bgCancel != nil {
			bgCancel()
		}
		if !started {
			close(h.doneCh)
		}
	})

	select {
	case <-h.doneCh:
		if bgCancel != nil {
			bgCancel()
		}
		h.mu.Lock()
		err := h.runErr
		h.mu.Unlock()
		return err
	case <-ctx.Done():
		h.mu.Lock()
		cancel := h.bgCancel
		h.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		return ctx.Err()
	}
}

// RunOption настраивает запуск в функции Run.
type RunOption func(*runOptions)

type runOptions struct {
	ctx             context.Context
	shutdownTimeout time.Duration
}

// WithRunContext задаёт базовый контекст выполнения для Run.
func WithRunContext(ctx context.Context) RunOption {
	return func(o *runOptions) { o.ctx = ctx }
}

// WithShutdownTimeout задаёт таймаут app.Close после завершения TUI.
func WithShutdownTimeout(d time.Duration) RunOption {
	return func(o *runOptions) { o.shutdownTimeout = d }
}

// Run собирает flecta-приложение (включая фоновые серверы/БД), запускает
// зарегистрированный *goatui.Host в текущем потоке и по выходу из TUI корректно
// закрывает контейнер через app.Close.
func Run(app *flecta.App, opts ...RunOption) error {
	if app == nil {
		return errors.New("goatui: nil flecta.App")
	}
	ro := runOptions{
		ctx:             context.Background(),
		shutdownTimeout: 10 * time.Second,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&ro)
		}
	}
	if ro.ctx == nil {
		ro.ctx = context.Background()
	}

	if err := app.Build(ro.ctx); err != nil {
		return err
	}

	host, err := di.Resolve[*Host](app.Container())
	if err != nil {
		shutCtx, cancel := context.WithTimeout(context.WithoutCancel(ro.ctx), ro.shutdownTimeout)
		defer cancel()
		return errors.Join(fmt.Errorf("goatui: resolve Host: %w", err), app.Close(shutCtx))
	}

	runErr := host.Run(ro.ctx)

	shutCtx, cancel := context.WithTimeout(context.WithoutCancel(ro.ctx), ro.shutdownTimeout)
	defer cancel()
	closeErr := app.Close(shutCtx)

	return errors.Join(runErr, closeErr)
}

// Bridge подписывается на события типа E в шине flecta/events и пересылает
// преобразованные tea.Msg в GoatUI через Sender (обычно *Host).
func Bridge[E any](bus *events.Bus, target Sender, mapper func(E) tea.Msg, opts ...events.SubOption) (*events.Subscription, error) {
	if bus == nil {
		return nil, errors.New("goatui: nil events.Bus")
	}
	if target == nil {
		return nil, errors.New("goatui: nil Sender")
	}
	if mapper == nil {
		return nil, errors.New("goatui: nil mapper")
	}
	return bus.Subscribe(func(_ context.Context, e E) error {
		if msg := mapper(e); msg != nil {
			target.Send(msg)
		}
		return nil
	}, opts...)
}

type discovered struct {
	tabProviders []TabProvider
	routables    []Routable
	inspectors   []inspectorPlugin
	app          *goatui.App
	router       *router.Router
	wm           *window.WindowManager
	model        tea.Model
}

func (h *Host) discover() discovered {
	var d discovered
	if h.container == nil {
		return d
	}
	for _, inst := range h.container.All() {
		if inst == nil || inst == any(h) {
			continue
		}
		if ins, ok := inst.(inspectorPlugin); ok {
			d.inspectors = append(d.inspectors, ins)
			continue
		}
		switch v := inst.(type) {
		case *goatui.App:
			if d.app == nil {
				d.app = v
			}
		case *window.WindowManager:
			if d.wm == nil {
				d.wm = v
			}
		case *router.Router:
			if d.router == nil {
				d.router = v
			}
		}
		if tp, ok := inst.(TabProvider); ok {
			d.tabProviders = append(d.tabProviders, tp)
		}
		if rb, ok := inst.(Routable); ok {
			d.routables = append(d.routables, rb)
		}
		if m, ok := inst.(tea.Model); ok && d.model == nil {
			switch inst.(type) {
			case *goatui.App, *window.WindowManager:
			default:
				d.model = m
			}
		}
	}
	return d
}

func (h *Host) resolveMode(d discovered) (string, error) {
	if h.cfg.Mode != "" && h.cfg.Mode != ModeAuto {
		return h.cfg.Mode, nil
	}
	if h.opts.model != nil {
		return ModeModel, nil
	}
	if d.wm != nil || (len(d.routables) > 0 && len(d.tabProviders) == 0 && d.app == nil) {
		return ModeWindow, nil
	}
	if len(d.tabProviders) > 0 || d.app != nil || len(d.inspectors) > 0 {
		return ModeApp, nil
	}
	if d.model != nil {
		return ModeModel, nil
	}
	return ModeApp, nil
}

func (h *Host) resolveInitialRoute(r *router.Router, inspectors []inspectorPlugin) string {
	route := h.cfg.InitialRoute
	if route == "" {
		route = DefaultInitialRoute
	}
	if r != nil {
		if _, _, ok := r.Match(route); !ok {
			for _, ins := range inspectors {
				ir := ins.inspectorRoute()
				if ir != "" {
					if _, _, match := r.Match(ir); match {
						return ir
					}
				}
			}
		}
	}
	return route
}

// appModel оборачивает *goatui.App: жизненный цикл AddTabScreen и доставку
// сообщений в активную вкладку теперь ведёт сам goatui.App; appModel управляет
// только extraScreens (например, встроенным инспектором, подключённым через AddTab).
type appModel struct {
	app          *goatui.App
	extraScreens []window.Screen
}

func newAppModel(app *goatui.App, extra []window.Screen) *appModel {
	return &appModel{
		app:          app,
		extraScreens: extra,
	}
}

func (m *appModel) Init() tea.Cmd {
	var cmds []tea.Cmd
	if cmd := m.app.Init(); cmd != nil {
		cmds = append(cmds, cmd)
	}
	for _, s := range m.extraScreens {
		if s != nil {
			if cmd := s.Init(); cmd != nil {
				cmds = append(cmds, cmd)
			}
		}
	}
	return batchCmds(cmds)
}

func (m *appModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	_, appCmd := m.app.Update(msg)
	if len(m.extraScreens) == 0 || !shouldBroadcastToExtras(msg) {
		return m, appCmd
	}

	var cmds []tea.Cmd
	if appCmd != nil {
		cmds = append(cmds, appCmd)
	}
	for i, s := range m.extraScreens {
		if s == nil {
			continue
		}
		updated, cmd := s.Update(msg)
		m.extraScreens[i] = updated
		if cmd != nil {
			cmds = append(cmds, cmd)
		}
	}
	return m, batchCmds(cmds)
}

func (m *appModel) View(f *tea.Frame) {
	m.app.View(f)
}

func shouldBroadcastToExtras(msg tea.Msg) bool {
	if msg == nil {
		return false
	}
	switch msg.(type) {
	case tea.KeyMsg, tea.MouseMsg, tea.HitMsg, tea.PasteMsg,
		window.ShowModalMsg, window.CloseModalMsg, tea.KittyModeMsg:
		return false
	}
	if t := reflect.TypeOf(msg); t != nil && t.Name() == "appTickMsg" {
		return false
	}
	return true
}

type windowModel struct {
	wm           *window.WindowManager
	initialRoute string
}

func (m *windowModel) Init() tea.Cmd {
	if m.wm.ActiveScreen() == nil && m.initialRoute != "" {
		route := m.initialRoute
		return func() tea.Msg {
			return window.NavigateMsg{URL: route}
		}
	}
	return m.wm.Init()
}

func (m *windowModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	_, cmd := m.wm.Update(msg)
	return m, cmd
}

func (m *windowModel) View(f *tea.Frame) {
	m.wm.View(f)
}

func batchCmds(cmds []tea.Cmd) tea.Cmd {
	switch len(cmds) {
	case 0:
		return nil
	case 1:
		return cmds[0]
	default:
		return tea.Batch(cmds...)
	}
}
