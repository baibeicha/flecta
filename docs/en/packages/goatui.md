# Package `goatui`

Import path: `github.com/baibeicha/flecta/goatui`

Terminal UI (TUI) integration for `flecta` applications built on `goatui` / Bubble Tea, providing a lifecycle-managed `Host`, theme management, an in-memory `LogBuffer` bridged from `slog`, an `Inspector` screen for health/metrics/logs, and an `events.Bus` bridge.

## Interfaces

- `TabProvider` — provides a tab title (`TabTitle() string`) for `Host` app mode.
- `Routable` — provides a route path (`Route() string`) for `Host` router mode.
- `Sender` — `Send(msg tea.Msg)` abstraction for delivering Bubble Tea messages.
- `InspectorProvider` — custom snapshot provider (`Snapshot(ctx context.Context) InspectorSnapshot`) for `Inspector`.

## Types

### `Section`

Configuration section bound at `flecta.goatui` (includes `Enabled`, `Mode`, `Theme`, `AltScreen`, `Mouse`, `LogCapacity`, `Inspector`, etc.).

### `Host` & `HostDeps`

Lifecycle-managed TUI host (`Prepare`, `Init`, `Run`, `Wait`, `Send`, `Quit`, `Close`, `Shutdown`).

- `func NewHost(deps HostDeps) *Host`
- `func NewHostWithOptions(deps HostDeps, opts ...Option) *Host`
- `func (h *Host) Config() Section`
- `func (h *Host) Mode() string`
- `func (h *Host) ThemeManager() *theme.ThemeManager`
- `func (h *Host) LogBuffer() *LogBuffer`
- `func (h *Host) App() *goatui.App`
- `func (h *Host) Router() *router.Router`
- `func (h *Host) WindowManager() *window.WindowManager`
- `func (h *Host) Program() *tea.Program`
- `func (h *Host) Done() <-chan struct{}`

### `Option`

- `func WithProgramOptions(opts ...tea.ProgramOption) Option`
- `func WithAppSetup(fn func(*goatui.App)) Option`
- `func WithRouterSetup(fn func(*router.Router, *window.WindowManager)) Option`
- `func WithModel(m tea.Model) Option`
- `func WithOnExit(fn func(error)) Option`

### `RunOption`

- `func WithRunContext(ctx context.Context) RunOption`
- `func WithShutdownTimeout(d time.Duration) RunOption`

### `LogBuffer`, `LogRecord`, `LogAppendedMsg`

Ring-buffer `slog.Handler` for displaying application logs inside the TUI:

- `func NewLogBuffer(capacity int) *LogBuffer`
- `func (b *LogBuffer) SetMinLevel(level slog.Level)`
- `func (b *LogBuffer) SetCapacity(capacity int)`
- `func (b *LogBuffer) SetOutputSuppressed(v bool)`
- `func (b *LogBuffer) IsOutputSuppressed() bool`
- `func (b *LogBuffer) SetOnAppend(fn func(seq uint64))`
- `func (b *LogBuffer) Record(rec LogRecord) uint64`
- `func (b *LogBuffer) Seq() uint64`
- `func (b *LogBuffer) Len() int`
- `func (b *LogBuffer) Snapshot() []LogRecord`
- `func (b *LogBuffer) Clear()`
- `func (b *LogBuffer) Handler() slog.Handler`
- `func (b *LogBuffer) Enabled(ctx context.Context, level slog.Level) bool`
- `func (b *LogBuffer) Handle(ctx context.Context, r slog.Record) error`
- `func (b *LogBuffer) WithAttrs(attrs []slog.Attr) slog.Handler`
- `func (b *LogBuffer) WithGroup(name string) slog.Handler`
- `func (r LogRecord) Format() string`

### `Inspector`, `InspectorScreen`, `InspectorDeps`, `InspectorSnapshot`, `InspectorOption`

Built-in TUI screen for inspecting health checks, metrics (with optional time-series charts), and live logs:

- `func NewInspector(deps InspectorDeps, opts ...InspectorOption) *Inspector`
- `func (i *Inspector) Screen() *InspectorScreen`
- `func NewInspectorScreen(deps InspectorDeps, opts inspectorOptions, mode string) *InspectorScreen`
- `InspectorScreen` implements `window.Screen` (`Init`, `OnMount`, `OnResume`, `Update`, `View`).
- `func WithInspectorRoute(route string) InspectorOption`
- `func WithInspectorTab(id, title string) InspectorOption`
- `func WithInspectorInterval(d time.Duration) InspectorOption`
- `func WithInspectorChart(enabled bool) InspectorOption`
- `func WithInspectorChartCapacity(capacity int) InspectorOption`
- `func WithInspectorChartMetrics(names ...string) InspectorOption`

## Functions

- `func Module(opts ...Option) flecta.Component` — returns the `goatui` `flecta.Component`.
- `func Enable(opts ...Option)` — idempotently registers `Module()`.
- `func InspectorModule(opts ...InspectorOption) flecta.Component` — returns the `Inspector` `flecta.Component`.
- `func EnableInspector(opts ...InspectorOption)` — idempotently registers `InspectorModule()`.
- `func NewThemeManager(cfg *Section) (*theme.ThemeManager, error)` — creates a `*theme.ThemeManager` from `Section`.
- `func Run(app *flecta.App, opts ...RunOption) error` — builds and runs a `flecta.App` with `goatui` TUI lifecycle.
- `func Bridge[E any](bus *events.Bus, target Sender, mapper func(E) tea.Msg, opts ...events.SubOption) (*events.Subscription, error)` — forwards typed `events.Bus` events to a `Sender` as `tea.Msg`.
