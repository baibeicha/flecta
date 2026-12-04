# Пакет `goatui`

Путь импорта: `github.com/baibeicha/flecta/goatui`

Интеграция терминального интерфейса (TUI) для приложений `flecta` на базе `goatui` / Bubble Tea: управляемый жизненным циклом `Host`, менеджер тем, кольцевой буфер логов `LogBuffer` для `slog`, экран `Inspector` для health/метрик/логов и мост `Bridge` для `events.Bus`.

## Интерфейсы

- `TabProvider` — задаёт заголовок вкладки (`TabTitle() string`) в режиме `app` у `Host`.
- `Routable` — задаёт путь маршрута (`Route() string`) в режиме `router` у `Host`.
- `Sender` — абстракция `Send(msg tea.Msg)` для отправки сообщений Bubble Tea.
- `InspectorProvider` — пользовательский провайдер снимков (`Snapshot(ctx context.Context) InspectorSnapshot`) для `Inspector`.

## Типы

### `Section`

Секция конфигурации по пути `flecta.goatui` (`Enabled`, `Mode`, `Theme`, `AltScreen`, `Mouse`, `LogCapacity`, `Inspector` и др.).

### `Host` и `HostDeps`

Управляемый TUI-хост (`Prepare`, `Init`, `Run`, `Wait`, `Send`, `Quit`, `Close`, `Shutdown`).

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

Кольцевой буфер `slog.Handler` для отображения логов приложения в TUI:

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

Встроенный TUI-экран для просмотра health-проверок, метрик (с опциональными графиками) и живых логов:

- `func NewInspector(deps InspectorDeps, opts ...InspectorOption) *Inspector`
- `func (i *Inspector) Screen() *InspectorScreen`
- `func NewInspectorScreen(deps InspectorDeps, opts inspectorOptions, mode string) *InspectorScreen`
- `InspectorScreen` реализует `window.Screen` (`Init`, `OnMount`, `OnResume`, `Update`, `View`).
- `func WithInspectorRoute(route string) InspectorOption`
- `func WithInspectorTab(id, title string) InspectorOption`
- `func WithInspectorInterval(d time.Duration) InspectorOption`
- `func WithInspectorChart(enabled bool) InspectorOption`
- `func WithInspectorChartCapacity(capacity int) InspectorOption`
- `func WithInspectorChartMetrics(names ...string) InspectorOption`

## Функции

- `func Module(opts ...Option) flecta.Component` — возвращает `flecta.Component` для `goatui`.
- `func Enable(opts ...Option)` — идемпотентно регистрирует `Module()`.
- `func InspectorModule(opts ...InspectorOption) flecta.Component` — возвращает `flecta.Component` для `Inspector`.
- `func EnableInspector(opts ...InspectorOption)` — идемпотентно регистрирует `InspectorModule()`.
- `func NewThemeManager(cfg *Section) (*theme.ThemeManager, error)` — создаёт `*theme.ThemeManager` из `Section`.
- `func Run(app *flecta.App, opts ...RunOption) error` — собирает и запускает `flecta.App` с жизненным циклом `goatui`.
- `func Bridge[E any](bus *events.Bus, target Sender, mapper func(E) tea.Msg, opts ...events.SubOption) (*events.Subscription, error)` — пересылает типизированные события `events.Bus` в `Sender` как `tea.Msg`.
