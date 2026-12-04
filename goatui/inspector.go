package goatui

import (
	"context"
	"fmt"
	"log/slog"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/di"
	"github.com/baibeicha/flecta/web/health"
	"github.com/baibeicha/flecta/web/metrics"
	"github.com/baibeicha/goatui"
	"github.com/baibeicha/goatui/pkg/core/buffer"
	"github.com/baibeicha/goatui/pkg/core/cell"
	"github.com/baibeicha/goatui/pkg/driver/input"
	"github.com/baibeicha/goatui/pkg/layout"
	"github.com/baibeicha/goatui/pkg/router"
	"github.com/baibeicha/goatui/pkg/style"
	"github.com/baibeicha/goatui/pkg/tea"
	"github.com/baibeicha/goatui/pkg/theme"
	"github.com/baibeicha/goatui/pkg/widgets"
	"github.com/baibeicha/goatui/pkg/window"
)

// Значения по умолчанию для встроенного инспектора flecta.
const (
	DefaultInspectorRoute    = "/flecta/inspector"
	DefaultInspectorTabID    = "flecta-inspector"
	DefaultInspectorTabTitle = "Inspector"
	DefaultInspectorInterval = time.Second
)

type inspectorOptions struct {
	route         string
	tabID         string
	tabTitle      string
	interval      time.Duration
	chartVisible  bool
	chartCapacity int
	chartMetrics  []string
}

func defaultInspectorOptions() inspectorOptions {
	return inspectorOptions{
		route:         DefaultInspectorRoute,
		tabID:         DefaultInspectorTabID,
		tabTitle:      DefaultInspectorTabTitle,
		interval:      DefaultInspectorInterval,
		chartVisible:  true,
		chartCapacity: DefaultInspectorChartCapacity,
	}
}

// InspectorOption настраивает встроенный инспектор flecta.
type InspectorOption func(*inspectorOptions)

// WithInspectorRoute задаёт URL-маршрут инспектора в режиме ModeWindow.
func WithInspectorRoute(route string) InspectorOption {
	return func(o *inspectorOptions) {
		if r := strings.TrimSpace(route); r != "" {
			o.route = r
		}
	}
}

// WithInspectorTab задаёт id и заголовок вкладки инспектора в режиме ModeApp.
func WithInspectorTab(id, title string) InspectorOption {
	return func(o *inspectorOptions) {
		if id = strings.TrimSpace(id); id != "" {
			o.tabID = id
		}
		if title = strings.TrimSpace(title); title != "" {
			o.tabTitle = title
		}
	}
}

// WithInspectorInterval задаёт период автообновления проверок health и метрик.
// Передайте 0 или отрицательное значение, чтобы обновлять только вручную ('r').
func WithInspectorInterval(d time.Duration) InspectorOption {
	return func(o *inspectorOptions) { o.interval = d }
}

// WithInspectorChart включает или скрывает блок единственного live-графика метрик
// по умолчанию (пользователь всегда может переключить видимость клавишей 'v' или кликом).
func WithInspectorChart(enabled bool) InspectorOption {
	return func(o *inspectorOptions) { o.chartVisible = enabled }
}

// WithInspectorChartCapacity задаёт размер кольцевого буфера (в точках) на одну
// активно собираемую метрику. Отключённые метрики буфер не выделяют.
func WithInspectorChartCapacity(capacity int) InspectorOption {
	return func(o *inspectorOptions) {
		if capacity > 0 {
			o.chartCapacity = capacity
		}
	}
}

// WithInspectorChartMetrics предварительно включает сбор и отображение на графике
// только для указанных серий (по имени или "name{label=val}").
func WithInspectorChartMetrics(names ...string) InspectorOption {
	copied := append([]string(nil), names...)
	return func(o *inspectorOptions) {
		o.chartMetrics = append([]string(nil), copied...)
	}
}

// InspectorSnapshot содержит удалённые метрики и runtime-метрики инстанса
// для отображения в InspectorScreen вместо локального процесса TUI.
type InspectorSnapshot struct {
	Samples    []metrics.Sample `json:"samples,omitempty"`
	Goroutines int              `json:"goroutines"`
	AllocBytes uint64           `json:"alloc_bytes"`
}

// InspectorProvider поставляет метрики и runtime-статистику в InspectorScreen
// из внешнего источника (например, по Control API в режиме TUI-клиента).
type InspectorProvider interface {
	InspectorSnapshot(ctx context.Context) (InspectorSnapshot, error)
}

// InspectorDeps — зависимости панели инспектора из DI.
type InspectorDeps struct {
	di.In

	Logs     *LogBuffer          `optional:"true"`
	Health   *health.Registry    `optional:"true"`
	Metrics  *metrics.Registry   `optional:"true"`
	Provider InspectorProvider   `optional:"true"`
	Themes   *theme.ThemeManager `optional:"true"`
	Config   *Section            `optional:"true"`
}

// Inspector подключает встроенную панель логов, здоровья и метрик flecta.
type Inspector struct {
	deps InspectorDeps
	opts inspectorOptions

	mu     sync.Mutex
	scr    *InspectorScreen
	inMode string
}

// NewInspector создаёт экземпляр инспектора.
func NewInspector(deps InspectorDeps, opts ...InspectorOption) *Inspector {
	o := defaultInspectorOptions()
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	return &Inspector{
		deps: deps,
		opts: o,
	}
}

type inspectorKey struct{}

// InspectorModule возвращает opt-in модуль инспектора flecta (*Inspector),
// добавляющий вкладку и маршрут /flecta/inspector с живыми логами, проверками
// health.Registry и метриками.
//
// Требует подключённого Module() / Enable().
func InspectorModule(opts ...InspectorOption) flecta.Component {
	copied := append([]InspectorOption(nil), opts...)
	ctor := func(deps InspectorDeps) *Inspector {
		return NewInspector(deps, copied...)
	}
	return flecta.Module(
		flecta.Of(ctor),
	)
}

// EnableInspector регистрирует встроенный инспектор flecta отдельно от
// базового модуля goatui. Идемпотентен до вызова flecta.ResetRegistry.
func EnableInspector(opts ...InspectorOption) {
	flecta.UseOnce(inspectorKey{}, InspectorModule(opts...))
}

// Screen возвращает экран инспектора (создаётся лениво и потокобезопасно).
func (i *Inspector) Screen() *InspectorScreen {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.scr == nil {
		mode := i.inMode
		if mode == "" && i.deps.Config != nil {
			mode = normalizeSection(i.deps.Config).Mode
		}
		i.scr = NewInspectorScreen(i.deps, i.opts, mode)
	}
	return i.scr
}

func (i *Inspector) attachApp(app *goatui.App, host *Host) {
	scr := i.Screen()
	scr.setHost(host, false)
	app.AddTab(i.opts.tabID, i.opts.tabTitle, scr.renderArea)
	app.SetTabOnKey(i.opts.tabID, scr.handleKey)
	app.SetTabOnMouse(i.opts.tabID, scr.handleMouse)
}

func (i *Inspector) attachRouter(r *router.Router, host *Host) {
	scr := i.Screen()
	scr.setHost(host, true)
	r.Handle(i.opts.route, func(_ *router.RouteContext) any {
		return scr
	})
}

func (i *Inspector) screen() window.Screen { return i.Screen() }

func (i *Inspector) inspectorRoute() string { return i.opts.route }

type inspectorTickMsg struct{}

type inspectorSnapshotMsg struct {
	seq        uint64
	health     []health.CheckResult
	samples    []metrics.Sample
	goroutines int
	allocBytes uint64
	capturedAt time.Time
}

type logsFocusable struct {
	focused bool
}

func (f *logsFocusable) Focus()        { f.focused = true }
func (f *logsFocusable) Blur()         { f.focused = false }
func (f *logsFocusable) Focused() bool { return f.focused }

// InspectorScreen реализует window.Screen и отображает живые slog-логи,
// статусы health.Registry и сэмплы metrics.Registry.
type InspectorScreen struct {
	window.BaseScreen

	logs     *LogBuffer
	health   *health.Registry
	metrics  *metrics.Registry
	provider InspectorProvider
	themes   *theme.ThemeManager
	interval time.Duration
	mode     string

	host       *Host
	inWindow   bool
	refreshSeq atomic.Uint64
	refreshing atomic.Bool

	// Состояние UI (изменяется в цикле tea.Program).
	focus            *tea.FocusManager
	logsFocus        *logsFocusable
	list             *widgets.VirtualList
	gauge            *widgets.Gauge
	healthTable      *widgets.VirtualTable
	metricsTable     *widgets.VirtualTable
	lastLogsArea     buffer.Rect
	lastHealthArea   buffer.Rect
	lastHealthTable  buffer.Rect
	lastMetricsArea  buffer.Rect
	lastMetricsInner buffer.Rect
	lastMetricsTable buffer.Rect
	lastSeq          uint64
	lastFilterSeq    uint64
	minFilter        slog.Level
	follow           bool
	healthFailFirst  bool
	metricsSortAsc   bool
	filtered         []LogRecord
	results          []health.CheckResult
	healthView       []health.CheckResult
	samples          []metrics.Sample
	metricsView      []metrics.Sample
	chart            *metricsChartStore
	goroutines       int
	allocBytes       uint64
	lastRefresh      time.Time

	leftWidthPct    int
	healthPct       int
	stackedPct      int
	lastBodyArea    buffer.Rect
	lastStatusArea  buffer.Rect
	lastLRDivX      int
	lastHMDivY      int
	lastStackDivY   int
	draggingDivider string
}

// NewInspectorScreen создаёт экран инспектора с переданными зависимостями.
func NewInspectorScreen(deps InspectorDeps, opts inspectorOptions, mode string) *InspectorScreen {
	if mode == "" {
		mode = ModeAuto
	}
	s := &InspectorScreen{
		logs:           deps.Logs,
		health:         deps.Health,
		metrics:        deps.Metrics,
		provider:       deps.Provider,
		themes:         deps.Themes,
		interval:       opts.interval,
		mode:           mode,
		minFilter:      slog.LevelDebug,
		follow:         true,
		metricsSortAsc: true,
		logsFocus:      &logsFocusable{},
		gauge:          widgets.NewGauge(),
		leftWidthPct:   40,
		healthPct:      52,
		stackedPct:     42,
		lastLRDivX:     -1,
		lastHMDivY:     -1,
		lastStackDivY:  -1,
		chart:          newMetricsChartStore(opts),
	}
	s.list = widgets.NewVirtualList(0, s.renderLogRow)
	s.healthTable = widgets.NewTable([]widgets.TableColumn{
		{Title: "St", Width: 8, Align: widgets.AlignCenter},
		{Title: "Check", Flex: 1, MinWidth: 6},
		{Title: "Detail", Flex: 2, MinWidth: 8},
	}).SetBorder(widgets.TableBorderClean).SetSelectionPrefix("").SetCellRenderer(s.renderHealthCell)

	s.metricsTable = widgets.NewTable([]widgets.TableColumn{
		{Title: "Rec", Width: 5, Align: widgets.AlignCenter},
		{Title: "Metric", Flex: 2, MinWidth: 10},
		{Title: "Type", Width: 7, Align: widgets.AlignCenter},
		{Title: "Value", Width: 9, Align: widgets.AlignRight, HeaderAlign: widgets.AlignRight},
	}).SetBorder(widgets.TableBorderClean).SetSelectionPrefix("").SetHeaderAlign(3, widgets.AlignRight).SetZebra(true).SetCellRenderer(s.renderMetricsCell)

	focusables := []tea.Focusable{s.logsFocus, s.healthTable}
	if s.metrics != nil {
		focusables = append(focusables, s.metricsTable)
	}
	s.focus = tea.NewFocusManager(focusables...)

	s.syncLogs()
	return s
}

func (s *InspectorScreen) setHost(h *Host, inWindow bool) {
	s.host = h
	s.inWindow = inWindow
	if h != nil {
		if m := h.Mode(); m != "" {
			s.mode = m
		}
	}
}

// Init реализует window.Screen.
func (s *InspectorScreen) Init() tea.Cmd {
	cmds := []tea.Cmd{s.collectSnapshotCmd()}
	if s.interval > 0 {
		cmds = append(cmds, s.nextTickCmd())
	}
	return batchCmds(cmds)
}

// OnMount синхронизирует буфер логов при монтировании экрана в WindowManager.
func (s *InspectorScreen) OnMount(_ *router.RouteContext) {
	s.syncLogs()
}

// OnResume запускает внеочередное обновление при переключении обратно на экран.
func (s *InspectorScreen) OnResume() {
	s.syncLogs()
	s.triggerRefreshAsync()
}

// Update реализует window.Screen.
func (s *InspectorScreen) Update(msg tea.Msg) (window.Screen, tea.Cmd) {
	switch msg := msg.(type) {
	case LogAppendedMsg:
		s.syncLogs()
		return s, nil

	case inspectorTickMsg:
		var cmds []tea.Cmd
		if !s.refreshing.Swap(true) {
			cmds = append(cmds, s.collectSnapshotCmd())
		}
		if s.interval > 0 {
			cmds = append(cmds, s.nextTickCmd())
		}
		return s, batchCmds(cmds)

	case inspectorSnapshotMsg:
		s.refreshing.Store(false)
		s.results = msg.health
		s.samples = msg.samples
		s.goroutines = msg.goroutines
		s.allocBytes = msg.allocBytes
		s.lastRefresh = msg.capturedAt
		s.chart.Record(s.samples, msg.capturedAt)
		s.rebuildHealthTable()
		s.rebuildMetricsTable()
		s.syncLogs()
		return s, nil

	case tea.KeyMsg:
		if s.inWindow && !msg.Key.IsRelease() && msg.Key.Type == input.KeyEsc {
			return s, func() tea.Msg { return window.PopMsg{} }
		}
		if msg.Key.IsRelease() {
			return s, nil
		}
		if s.inWindow && (msg.Key.Type == input.KeyTab || msg.Key.Type == input.KeyBacktab) {
			if msg.Key.Type == input.KeyBacktab || msg.Key.HasShift() {
				s.focus.Prev()
			} else {
				s.focus.Next()
			}
			return s, nil
		}
		if msg.Key.Type == input.KeyRune && !msg.Key.HasCtrl() && !msg.Key.HasAlt() && msg.Key.Rune == 'r' {
			if !s.refreshing.Swap(true) {
				return s, s.collectSnapshotCmd()
			}
			return s, nil
		}
		s.handleKey(msg.Key)
		return s, nil

	case tea.MouseMsg:
		s.handleMouse(msg)
		return s, nil
	}
	return s, nil
}

// View реализует window.Screen (рендер на весь Frame).
func (s *InspectorScreen) View(f *tea.Frame) {
	s.renderArea(f, f.Area())
}

func (s *InspectorScreen) nextTickCmd() tea.Cmd {
	d := s.interval
	return tea.Tick(d, func(time.Time) tea.Msg {
		return inspectorTickMsg{}
	})
}

func (s *InspectorScreen) collectSnapshotCmd() tea.Cmd {
	seq := s.refreshSeq.Add(1)
	reg := s.health
	mreg := s.metrics
	prov := s.provider
	return func() tea.Msg {
		return collectInspectorSnapshot(seq, reg, mreg, prov)
	}
}

func (s *InspectorScreen) triggerRefreshAsync() {
	if s.host == nil || s.refreshing.Swap(true) {
		return
	}
	seq := s.refreshSeq.Add(1)
	reg := s.health
	mreg := s.metrics
	prov := s.provider
	host := s.host
	go func() {
		snap := collectInspectorSnapshot(seq, reg, mreg, prov)
		host.Send(snap)
	}()
}

func collectInspectorSnapshot(seq uint64, reg *health.Registry, mreg *metrics.Registry, prov InspectorProvider) inspectorSnapshotMsg {
	var results []health.CheckResult
	if reg != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		results = reg.Results(ctx)
		cancel()
	}
	if prov != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		remoteSnap, err := prov.InspectorSnapshot(ctx)
		cancel()
		if err == nil {
			return inspectorSnapshotMsg{
				seq:        seq,
				health:     results,
				samples:    sortSamplesForDisplay(remoteSnap.Samples),
				goroutines: remoteSnap.Goroutines,
				allocBytes: remoteSnap.AllocBytes,
				capturedAt: time.Now(),
			}
		}
		return inspectorSnapshotMsg{
			seq:        seq,
			health:     results,
			capturedAt: time.Now(),
		}
	}
	var samples []metrics.Sample
	if mreg != nil {
		samples = sortSamplesForDisplay(mreg.Snapshot())
	}
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return inspectorSnapshotMsg{
		seq:        seq,
		health:     results,
		samples:    samples,
		goroutines: runtime.NumGoroutine(),
		allocBytes: ms.Alloc,
		capturedAt: time.Now(),
	}
}

func sortSamplesForDisplay(in []metrics.Sample) []metrics.Sample {
	if len(in) == 0 {
		return nil
	}
	out := append([]metrics.Sample(nil), in...)
	sort.SliceStable(out, func(i, j int) bool {
		gi := strings.HasPrefix(out[i].Name, "go_")
		gj := strings.HasPrefix(out[j].Name, "go_")
		if gi != gj {
			return !gi
		}
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return formatLabels(out[i].Labels) < formatLabels(out[j].Labels)
	})
	return out
}

func (s *InspectorScreen) handleKey(k input.Key) bool {
	if k.IsRelease() {
		return false
	}

	switch s.focus.Focused() {
	case s.healthTable:
		if s.healthTable.HandleKey(k, max(1, s.lastHealthTable.Height-2)) {
			return true
		}
	case s.metricsTable:
		if s.metricsTable.HandleKey(k, max(1, s.lastMetricsTable.Height-2)) {
			return true
		}
		switch {
		case k.Type == input.KeyEnter:
			s.toggleMetricPlotAt(s.metricsTable.Selected())
			s.rebuildMetricsTable()
			return true
		case k.Type == input.KeySpace || (k.Type == input.KeyRune && !k.HasCtrl() && !k.HasAlt() && k.Rune == ' '):
			s.toggleMetricCollectAt(s.metricsTable.Selected())
			s.rebuildMetricsTable()
			return true
		case k.Type == input.KeyRune && !k.HasCtrl() && !k.HasAlt():
			switch k.Rune {
			case 'n':
				s.chart.normalize = !s.chart.normalize
				return true
			case 'd':
				s.chart.rateMode = !s.chart.rateMode
				return true
			case 'z':
				s.chart.paused = !s.chart.paused
				return true
			case 'x':
				s.chart.ClearSamples()
				return true
			case 'X':
				s.chart.DisableAll()
				s.rebuildMetricsTable()
				return true
			case '+', '=':
				s.chart.chartPct = clampPct(s.chart.chartPct+6, 25, 70)
				return true
			case '-', '_':
				s.chart.chartPct = clampPct(s.chart.chartPct-6, 25, 70)
				return true
			}
		}
	default:
		pageSize := max(1, s.lastLogsArea.Height)
		if s.list.HandleKey(k, pageSize) {
			switch {
			case k.Type == input.KeyEnd || (k.Type == input.KeyRune && !k.HasCtrl() && !k.HasAlt() && k.Rune == 'G'):
				s.follow = true
			default:
				if k.Type == input.KeyUp || k.Type == input.KeyPgUp || k.Type == input.KeyHome ||
					(k.Type == input.KeyRune && !k.HasCtrl() && !k.HasAlt() && (k.Rune == 'k' || k.Rune == 'g')) {
					s.follow = false
				}
			}
			return true
		}
	}

	if k.Type == input.KeyRune && !k.HasCtrl() && !k.HasAlt() {
		switch k.Rune {
		case 'p':
			s.focus.Next()
			return true
		case 's':
			if s.focus.Focused() == s.healthTable {
				s.healthFailFirst = !s.healthFailFirst
				s.rebuildHealthTable()
			} else if s.focus.Focused() == s.metricsTable {
				s.metricsSortAsc = !s.metricsSortAsc
				s.rebuildMetricsTable()
			}
			return true
		case 'v', 'V':
			if s.metrics != nil {
				s.chart.visible = !s.chart.visible
				return true
			}
		case 'f':
			s.follow = !s.follow
			if s.follow && len(s.filtered) > 0 {
				s.list.ScrollToBottom()
			}
			return true
		case 'l':
			s.cycleFilter()
			return true
		case 'c':
			if s.logs != nil {
				s.logs.Clear()
				s.syncLogs()
			}
			return true
		case 'r':
			s.triggerRefreshAsync()
			return true
		case '[':
			s.leftWidthPct = clampPct(s.leftWidthPct-3, 20, 75)
			return true
		case ']':
			s.leftWidthPct = clampPct(s.leftWidthPct+3, 20, 75)
			return true
		case '{':
			s.healthPct = clampPct(s.healthPct-4, 20, 80)
			s.stackedPct = clampPct(s.stackedPct-4, 20, 80)
			return true
		case '}':
			s.healthPct = clampPct(s.healthPct+4, 20, 80)
			s.stackedPct = clampPct(s.stackedPct+4, 20, 80)
			return true
		case '0':
			s.leftWidthPct = 40
			s.healthPct = 52
			s.stackedPct = 42
			s.chart.chartPct = 46
			return true
		}
	}
	return false
}

func clampPct(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func (s *InspectorScreen) handleMouse(mm tea.MouseMsg) bool {
	if s.draggingDivider != "" {
		switch mm.Action {
		case input.MouseRelease:
			s.draggingDivider = ""
			return true
		case input.MouseDrag, input.MouseMotion:
			switch s.draggingDivider {
			case "lr":
				if s.lastBodyArea.Width > 0 {
					s.leftWidthPct = clampPct((mm.X-s.lastBodyArea.X)*100/s.lastBodyArea.Width, 20, 75)
				}
			case "hm":
				if s.lastStatusArea.Height > 0 {
					s.healthPct = clampPct((mm.Y-s.lastStatusArea.Y)*100/s.lastStatusArea.Height, 20, 80)
				}
			case "stack":
				if s.lastBodyArea.Height > 0 {
					s.stackedPct = clampPct((mm.Y-s.lastBodyArea.Y)*100/s.lastBodyArea.Height, 20, 80)
				}
			case "mc":
				if s.lastMetricsInner.Height > 0 {
					chartH := s.lastMetricsInner.Bottom() - mm.Y
					s.chart.chartPct = clampPct(chartH*100/s.lastMetricsInner.Height, 25, 70)
				}
			}
			return true
		}
	}

	if mm.Action == input.MousePress && mm.Button == input.MouseLeft {
		if s.metrics != nil {
			if handled, target := s.chart.HandleMouse(mm); handled {
				s.focus.FocusIndex(2)
				if target != "" {
					s.selectMetricByKey(target)
				}
				return true
			}
			if s.chart.visible && s.chart.lastDivY >= 0 && !s.lastMetricsInner.IsEmpty() &&
				mm.Y == s.chart.lastDivY && s.lastMetricsInner.Contains(mm.X, mm.Y) {
				s.focus.FocusIndex(2)
				s.draggingDivider = "mc"
				return true
			}
		}
		if s.lastLRDivX >= 0 && !s.lastBodyArea.IsEmpty() &&
			mm.X >= s.lastLRDivX-1 && mm.X <= s.lastLRDivX+1 &&
			mm.Y >= s.lastBodyArea.Y && mm.Y < s.lastBodyArea.Bottom() {
			s.draggingDivider = "lr"
			return true
		}
		if s.lastHMDivY >= 0 && !s.lastStatusArea.IsEmpty() &&
			(mm.Y == s.lastHMDivY || mm.Y == s.lastHMDivY-1) &&
			mm.X >= s.lastStatusArea.X && mm.X < s.lastStatusArea.Right() {
			s.draggingDivider = "hm"
			return true
		}
		if s.lastStackDivY >= 0 && !s.lastBodyArea.IsEmpty() &&
			(mm.Y == s.lastStackDivY || mm.Y == s.lastStackDivY-1) &&
			mm.X >= s.lastBodyArea.X && mm.X < s.lastBodyArea.Right() {
			s.draggingDivider = "stack"
			return true
		}
		switch {
		case !s.lastLogsArea.IsEmpty() && s.lastLogsArea.Contains(mm.X, mm.Y):
			s.focus.FocusIndex(0)
		case !s.lastHealthArea.IsEmpty() && s.lastHealthArea.Contains(mm.X, mm.Y):
			s.focus.FocusIndex(1)
		case s.metrics != nil && !s.lastMetricsArea.IsEmpty() && s.lastMetricsArea.Contains(mm.X, mm.Y):
			s.focus.FocusIndex(2)
		}
	}
	if !s.lastHealthTable.IsEmpty() && s.healthTable.HandleMouse(mm, s.lastHealthTable) {
		return true
	}
	if s.metrics != nil && !s.lastMetricsTable.IsEmpty() {
		if mm.Action == input.MousePress && (mm.Button == input.MouseLeft || mm.Button == input.MouseRight) &&
			s.lastMetricsTable.Contains(mm.X, mm.Y) {
			if row := s.metricsTable.RowAt(s.lastMetricsTable, mm.Y); row >= 0 {
				s.focus.FocusIndex(2)
				s.metricsTable.Select(row)
				if mm.Button == input.MouseRight {
					s.toggleMetricCollectAt(row)
					s.rebuildMetricsTable()
					return true
				}
				if mm.X < s.lastMetricsTable.X+5 {
					s.toggleMetricPlotAt(row)
					s.rebuildMetricsTable()
					return true
				}
			}
		}
		if s.metricsTable.HandleMouse(mm, s.lastMetricsTable) {
			return true
		}
	}
	if !s.lastLogsArea.IsEmpty() {
		handled := s.list.HandleMouse(mm, s.lastLogsArea)
		if handled && mm.Button == input.MouseWheelUp {
			s.follow = false
		}
		return handled
	}
	return false
}

func (s *InspectorScreen) cycleFilter() {
	switch s.minFilter {
	case slog.LevelDebug:
		s.minFilter = slog.LevelInfo
	case slog.LevelInfo:
		s.minFilter = slog.LevelWarn
	case slog.LevelWarn:
		s.minFilter = slog.LevelError
	default:
		s.minFilter = slog.LevelDebug
	}
	s.lastFilterSeq = ^uint64(0)
	s.syncLogs()
}

func (s *InspectorScreen) syncLogs() {
	if s.logs == nil {
		s.filtered = nil
		s.list.SetTotalItems(0)
		return
	}
	seq := s.logs.Seq()
	if seq == s.lastSeq && s.lastFilterSeq == uint64(s.minFilter) {
		return
	}
	all := s.logs.Snapshot()
	filtered := make([]LogRecord, 0, len(all))
	for _, rec := range all {
		if rec.Level >= s.minFilter {
			filtered = append(filtered, rec)
		}
	}
	s.filtered = filtered
	s.lastSeq = seq
	s.lastFilterSeq = uint64(s.minFilter)
	s.list.SetTotalItems(len(filtered))
	if s.follow && len(filtered) > 0 {
		s.list.ScrollToBottom()
	}
}

func (s *InspectorScreen) colors() theme.ColorPalette {
	if s.themes != nil {
		return s.themes.Current().Colors
	}
	return theme.Current().Colors
}

func (s *InspectorScreen) themeName() string {
	if s.themes != nil {
		return s.themes.Current().Name
	}
	return theme.Current().Name
}

func (s *InspectorScreen) renderArea(f *tea.Frame, area buffer.Rect) {
	if f == nil || f.Buffer == nil || area.IsEmpty() {
		return
	}
	s.syncLogs()
	buf := f.Buffer
	colors := s.colors()

	if s.inWindow && !colors.Background.IsDefault() {
		buf.Fill(area, cell.Cell{
			Rune:   ' ',
			Width:  1,
			FgType: colors.Foreground.Type,
			BgType: colors.Background.Type,
			Fg:     colors.Foreground.Value,
			Bg:     colors.Background.Value,
		})
	}

	rows := layout.SplitVertical(area, layout.Fixed(1), layout.Flex(1))
	headerArea, bodyArea := rows[0], rows[1]
	s.renderSummary(buf, headerArea, colors)

	if bodyArea.IsEmpty() {
		s.lastLogsArea = buffer.Rect{}
		s.lastHealthArea = buffer.Rect{}
		s.lastHealthTable = buffer.Rect{}
		s.lastMetricsArea = buffer.Rect{}
		s.lastMetricsTable = buffer.Rect{}
		return
	}

	s.lastBodyArea = bodyArea
	s.lastLRDivX = -1
	s.lastHMDivY = -1
	s.lastStackDivY = -1

	if bodyArea.Width >= 100 && bodyArea.Height >= 8 {
		cols := layout.SplitHorizontal(bodyArea, layout.Percent(s.leftWidthPct), layout.FlexMin(44))
		s.lastLRDivX = cols[1].X
		s.renderStatusColumn(buf, cols[0], colors)
		s.renderLogsPane(buf, cols[1], colors)
		if s.draggingDivider == "lr" {
			for y := bodyArea.Y; y < bodyArea.Bottom(); y++ {
				buf.SetRune(s.lastLRDivX, y, '┃', colors.Primary, cell.DefaultColor(), cell.AttrBold)
			}
		}
		return
	}

	if bodyArea.Height >= 12 {
		parts := layout.SplitVertical(bodyArea, layout.Percent(s.stackedPct), layout.Flex(1))
		s.lastStackDivY = parts[1].Y
		s.renderStatusColumn(buf, parts[0], colors)
		s.renderLogsPane(buf, parts[1], colors)
		if s.draggingDivider == "stack" {
			for x := bodyArea.X; x < bodyArea.Right(); x++ {
				buf.SetRune(x, s.lastStackDivY, '━', colors.Primary, cell.DefaultColor(), cell.AttrBold)
			}
		}
		return
	}

	s.lastHealthArea = buffer.Rect{}
	s.lastHealthTable = buffer.Rect{}
	s.lastMetricsArea = buffer.Rect{}
	s.lastMetricsInner = buffer.Rect{}
	s.lastMetricsTable = buffer.Rect{}
	s.chart.resetHitRegions()
	s.renderLogsPane(buf, bodyArea, colors)
}

func (s *InspectorScreen) renderSummary(buf *buffer.Buffer, area buffer.Rect, colors theme.ColorPalette) {
	if area.IsEmpty() {
		return
	}
	mode := s.mode
	if s.host != nil {
		if hm := s.host.Mode(); hm != "" {
			mode = hm
		}
	}
	allocMiB := float64(s.allocBytes) / (1024 * 1024)
	healthBadge := "HEALTH: n/a"
	healthColor := colors.Muted
	if len(s.results) > 0 {
		okCount := countHealthy(s.results)
		if okCount == len(s.results) {
			healthBadge = fmt.Sprintf("HEALTH: %d/%d OK", okCount, len(s.results))
			healthColor = colors.Success
		} else {
			healthBadge = fmt.Sprintf("HEALTH: %d/%d DEGRADED", okCount, len(s.results))
			healthColor = colors.Danger
		}
	}

	x := buf.SetString(area.X+1, area.Y, "flecta", colors.Primary, cell.DefaultColor(), cell.AttrBold)
	info := fmt.Sprintf(" | mode:%s | theme:%s | goroutines:%d | mem:%.1fMiB | ",
		mode, s.themeName(), s.goroutines, allocMiB)
	x = buf.SetString(x, area.Y, info, colors.Muted, cell.DefaultColor(), cell.AttrNone)
	x = buf.SetString(x, area.Y, healthBadge, healthColor, cell.DefaultColor(), cell.AttrBold)
	hints := " [p:pane s:sort j/k f:follow l:lvl r:sync c:clr v:chart]"
	buf.SetString(x, area.Y, hints, colors.Muted, cell.DefaultColor(), cell.AttrDim)
}

func (s *InspectorScreen) renderStatusColumn(buf *buffer.Buffer, area buffer.Rect, colors theme.ColorPalette) {
	if area.IsEmpty() {
		s.lastStatusArea = buffer.Rect{}
		return
	}
	s.lastStatusArea = area
	if s.metrics != nil && area.Height >= 10 {
		parts := layout.SplitVertical(area, layout.Percent(s.healthPct), layout.Flex(1))
		s.lastHMDivY = parts[1].Y
		s.renderHealthPane(buf, parts[0], colors)
		s.renderMetricsPane(buf, parts[1], colors)
		if s.draggingDivider == "hm" {
			for x := area.X; x < area.Right(); x++ {
				buf.SetRune(x, s.lastHMDivY, '━', colors.Primary, cell.DefaultColor(), cell.AttrBold)
			}
		}
		return
	}
	s.lastMetricsArea = buffer.Rect{}
	s.lastMetricsInner = buffer.Rect{}
	s.lastMetricsTable = buffer.Rect{}
	s.chart.resetHitRegions()
	s.renderHealthPane(buf, area, colors)
}

func (s *InspectorScreen) renderHealthPane(buf *buffer.Buffer, area buffer.Rect, colors theme.ColorPalette) {
	if area.Width < 4 || area.Height < 3 {
		s.lastHealthArea = buffer.Rect{}
		s.lastHealthTable = buffer.Rect{}
		return
	}
	s.lastHealthArea = area
	okCount := countHealthy(s.results)
	total := len(s.results)
	borderCol := colors.Success
	if total == 0 {
		borderCol = colors.Muted
	} else if okCount < total {
		borderCol = colors.Danger
	}
	if s.healthTable.Focused() {
		borderCol = colors.Primary
	}
	title := fmt.Sprintf(" Health (%d/%d) ", okCount, total)
	style.NewStyle().
		Border(style.BorderRounded).
		BorderForeground(borderCol).
		Title(title).
		Draw(buf, area, "")

	inner := area.Inset(1, 1)
	if inner.IsEmpty() {
		s.lastHealthTable = buffer.Rect{}
		return
	}

	if total == 0 {
		s.gauge.SetPercent(1).SetFg(colors.Muted).SetBg(colors.Background).SetLabel("no checks")
	} else {
		pct := float64(okCount) / float64(total)
		fg := colors.Success
		if okCount < total {
			fg = colors.Danger
		}
		s.gauge.SetPercent(pct).SetFg(fg).SetBg(colors.Background).SetLabel(fmt.Sprintf("%d/%d ok", okCount, total))
	}
	s.gauge.Draw(buf, buffer.NewRect(inner.X, inner.Y, inner.Width, 1))

	if inner.Height < 2 {
		s.lastHealthTable = buffer.Rect{}
		return
	}
	rest := buffer.NewRect(inner.X, inner.Y+1, inner.Width, inner.Height-1)
	if s.health == nil {
		s.lastHealthTable = buffer.Rect{}
		style.NewStyle().Foreground(colors.Muted).Dim(true).WordWrap(true).Draw(buf, rest, "health.Registry not provided")
		return
	}
	if total == 0 {
		s.lastHealthTable = buffer.Rect{}
		style.NewStyle().Foreground(colors.Muted).Dim(true).WordWrap(true).Draw(buf, rest, "registry has no registered checks")
		return
	}

	if rest.Height >= 3 {
		s.lastHealthTable = rest
		styleInspectorTable(s.healthTable, colors, s.healthTable.Focused())
		s.healthTable.Draw(buf, rest)
		return
	}

	s.lastHealthTable = buffer.Rect{}
	for i, res := range s.healthView {
		y := rest.Y + i
		if y >= rest.Bottom() {
			break
		}
		if res.Err == nil {
			buf.SetString(rest.X, y, fmt.Sprintf("[OK]   %s", res.Name), colors.Success, cell.DefaultColor(), cell.AttrNone)
			continue
		}
		buf.SetString(rest.X, y, fmt.Sprintf("[FAIL] %s: %v", res.Name, res.Err), colors.Danger, cell.DefaultColor(), cell.AttrBold)
	}
}

func (s *InspectorScreen) renderMetricsPane(buf *buffer.Buffer, area buffer.Rect, colors theme.ColorPalette) {
	s.chart.resetHitRegions()
	if area.Width < 4 || area.Height < 3 {
		s.lastMetricsArea = buffer.Rect{}
		s.lastMetricsInner = buffer.Rect{}
		s.lastMetricsTable = buffer.Rect{}
		return
	}
	s.lastMetricsArea = area
	borderCol := colors.Muted
	if s.metricsTable.Focused() {
		borderCol = colors.Primary
	}
	recCount, plotCount, bufBytes := s.chart.ActiveStats()
	title := fmt.Sprintf(" Metrics (%d) ", len(s.samples))
	if recCount > 0 {
		title = fmt.Sprintf(" Metrics (%d · %drec/%dplt %s) ", len(s.samples), recCount, plotCount, formatByteSize(bufBytes))
	}
	style.NewStyle().
		Border(style.BorderRounded).
		BorderForeground(borderCol).
		Title(title).
		Draw(buf, area, "")

	inner := area.Inset(1, 1)
	if inner.IsEmpty() {
		s.lastMetricsInner = buffer.Rect{}
		s.lastMetricsTable = buffer.Rect{}
		return
	}
	s.lastMetricsInner = inner
	if len(s.samples) == 0 {
		s.lastMetricsTable = buffer.Rect{}
		style.NewStyle().Foreground(colors.Muted).Dim(true).WordWrap(true).Draw(buf, inner, "no samples collected yet")
		return
	}

	styleInspectorTable(s.metricsTable, colors, s.metricsTable.Focused())
	if s.chart.visible && inner.Height >= 10 {
		maxChartH := max(5, inner.Height-5)
		chartH := clampPct(inner.Height*s.chart.chartPct/100, 5, maxChartH)
		tableH := inner.Height - chartH
		tableArea := buffer.NewRect(inner.X, inner.Y, inner.Width, tableH)
		chartArea := buffer.NewRect(inner.X, inner.Y+tableH, inner.Width, chartH)
		s.lastMetricsTable = tableArea
		s.metricsTable.Draw(buf, tableArea)
		s.chart.Render(buf, chartArea, colors, s.metricsTable.Focused())
		return
	}

	if !s.chart.visible && inner.Height >= 6 {
		tableArea := buffer.NewRect(inner.X, inner.Y, inner.Width, inner.Height-1)
		barArea := buffer.NewRect(inner.X, inner.Bottom()-1, inner.Width, 1)
		s.lastMetricsTable = tableArea
		s.metricsTable.Draw(buf, tableArea)
		s.chart.RenderCollapsedBar(buf, barArea, colors)
		return
	}

	s.lastMetricsTable = inner
	s.metricsTable.Draw(buf, inner)
}

func (s *InspectorScreen) renderLogsPane(buf *buffer.Buffer, area buffer.Rect, colors theme.ColorPalette) {
	if area.Width < 4 || area.Height < 3 {
		s.lastLogsArea = buffer.Rect{}
		return
	}
	capN := 0
	if s.logs != nil {
		capN = s.logs.capacity
	}
	borderCol := colors.Secondary
	if s.logsFocus.Focused() {
		borderCol = colors.Primary
	}
	title := fmt.Sprintf(" Logs (%d/%d) [min:%s] [follow:%s] ",
		len(s.filtered), capN, shortLevel(s.minFilter), onOff(s.follow))
	style.NewStyle().
		Border(style.BorderRounded).
		BorderForeground(borderCol).
		Title(title).
		Draw(buf, area, "")

	inner := area.Inset(1, 1)
	s.lastLogsArea = inner
	if inner.IsEmpty() {
		return
	}
	if len(s.filtered) == 0 {
		style.NewStyle().Foreground(colors.Muted).Dim(true).WordWrap(true).Draw(buf, inner, "waiting for slog records...")
		return
	}
	s.list.Draw(buf, inner)
}

func (s *InspectorScreen) rebuildHealthTable() {
	if len(s.results) == 0 {
		s.healthView = nil
		s.healthTable.SetRows(nil)
		return
	}
	view := append([]health.CheckResult(nil), s.results...)
	if s.healthFailFirst {
		sort.SliceStable(view, func(i, j int) bool {
			fi := view[i].Err != nil
			fj := view[j].Err != nil
			if fi != fj {
				return fi
			}
			return view[i].Name < view[j].Name
		})
	} else {
		sort.SliceStable(view, func(i, j int) bool {
			return view[i].Name < view[j].Name
		})
	}
	rows := make([][]string, len(view))
	for i, res := range view {
		st := "[OK]"
		detail := ""
		if res.Err != nil {
			st = "[FAIL]"
			detail = res.Err.Error()
		}
		rows[i] = []string{st, res.Name, detail}
	}
	s.healthView = view
	s.healthTable.SetRows(rows)
}

func (s *InspectorScreen) rebuildMetricsTable() {
	if len(s.samples) == 0 {
		s.metricsView = nil
		s.metricsTable.SetRows(nil)
		return
	}

	var prevKey string
	if cur := s.metricsTable.Selected(); cur >= 0 && cur < len(s.metricsView) {
		prevKey = metricSeriesKey(s.metricsView[cur])
	}

	view := append([]metrics.Sample(nil), s.samples...)
	sort.SliceStable(view, func(i, j int) bool {
		ka := strings.ToLower(metricSeriesKey(view[i]))
		kb := strings.ToLower(metricSeriesKey(view[j]))
		if s.metricsSortAsc {
			return ka < kb
		}
		return ka > kb
	})
	s.metricsView = view

	rows := make([][]string, len(view))
	selIdx := -1
	for i, sample := range view {
		key := metricSeriesKey(sample)
		if prevKey != "" && key == prevKey {
			selIdx = i
		}
		badge := "[ ]"
		if _, plotted := s.chart.IsPlotted(key); plotted {
			badge = "[●]"
		} else if s.chart.IsCollecting(key) {
			badge = "[R]"
		}
		rows[i] = []string{
			badge,
			key,
			shortMetricType(sample.Type),
			formatMetricValue(sample.Value),
		}
	}
	s.metricsTable.SetRows(rows)
	if selIdx >= 0 {
		s.metricsTable.Select(selIdx)
	}
}

func (s *InspectorScreen) toggleMetricCollectAt(rowIdx int) {
	if rowIdx < 0 || rowIdx >= len(s.metricsView) {
		return
	}
	sample := s.metricsView[rowIdx]
	val := sample.Value
	s.chart.ToggleCollect(metricSeriesKey(sample), sample.Type, &val, s.lastRefresh)
}

func (s *InspectorScreen) toggleMetricPlotAt(rowIdx int) {
	if rowIdx < 0 || rowIdx >= len(s.metricsView) {
		return
	}
	sample := s.metricsView[rowIdx]
	val := sample.Value
	s.chart.TogglePlot(metricSeriesKey(sample), sample.Type, &val, s.lastRefresh)
}

func (s *InspectorScreen) selectMetricByKey(key string) {
	for i, sample := range s.metricsView {
		if metricSeriesKey(sample) == key {
			s.metricsTable.Select(i)
			return
		}
	}
}

func (s *InspectorScreen) renderMetricsCell(buf *buffer.Buffer, col widgets.TableColumn, cellRect buffer.Rect, rowIdx, colIdx int, selected bool) bool {
	if selected || colIdx != 0 || rowIdx < 0 || rowIdx >= len(s.metricsView) {
		return false
	}
	colors := s.colors()
	key := metricSeriesKey(s.metricsView[rowIdx])
	if colorIdx, plotted := s.chart.IsPlotted(key); plotted {
		palette := buildCurvePalette(colors)
		fg := palette[colorIdx%len(palette)]
		widgets.RenderCellText(buf, cellRect, "[●]", col.Align, 1, fg, cell.DefaultColor(), cell.AttrBold)
		return true
	}
	if s.chart.IsCollecting(key) {
		widgets.RenderCellText(buf, cellRect, "[R]", col.Align, 1, colors.Primary, cell.DefaultColor(), cell.AttrNone)
		return true
	}
	widgets.RenderCellText(buf, cellRect, " · ", col.Align, 1, colors.Muted, cell.DefaultColor(), cell.AttrDim)
	return true
}

func (s *InspectorScreen) renderHealthCell(buf *buffer.Buffer, col widgets.TableColumn, cellRect buffer.Rect, rowIdx, colIdx int, selected bool) bool {
	if selected || colIdx != 0 || rowIdx < 0 || rowIdx >= len(s.healthView) {
		return false
	}
	colors := s.colors()
	res := s.healthView[rowIdx]
	txt := "[OK]"
	fg := colors.Success
	mod := cell.AttrNone
	if res.Err != nil {
		txt = "[FAIL]"
		fg = colors.Danger
		mod = cell.AttrBold
	}
	widgets.RenderCellText(buf, cellRect, txt, col.Align, 1, fg, cell.DefaultColor(), mod)
	return true
}

func styleInspectorTable(tbl *widgets.VirtualTable, colors theme.ColorPalette, focused bool) {
	selFg, selBg := selectedColors(colors)
	if !focused {
		selFg = colors.Foreground
		selBg = cell.DefaultColor()
	}
	tbl.SetPadding(1).
		SetHeaderStyle(style.NewStyle().Foreground(colors.Secondary).Bold(true)).
		SetHeaderBorderStyle(style.NewStyle().Foreground(colors.Muted)).
		SetRowStyle(style.NewStyle().Foreground(colors.Foreground)).
		SetSelectedStyle(style.NewStyle().Foreground(selFg).Background(selBg).Bold(focused))
}

func selectedColors(colors theme.ColorPalette) (fg, bg cell.Color) {
	fg = colors.Background
	if fg.IsDefault() {
		fg = cell.Color256(16)
	}
	bg = colors.Primary
	if bg.IsDefault() {
		bg = cell.Color256(250)
	}
	return fg, bg
}

func shortMetricType(t string) string {
	switch t {
	case "counter":
		return "cnt"
	case "gauge":
		return "gauge"
	case "histogram":
		return "hist"
	default:
		return t
	}
}

func (s *InspectorScreen) renderLogRow(buf *buffer.Buffer, area buffer.Rect, index int, selected bool) {
	if index < 0 || index >= len(s.filtered) || area.IsEmpty() {
		return
	}
	rec := s.filtered[index]
	colors := s.colors()
	fg := colors.Foreground
	bg := cell.DefaultColor()
	mod := cell.AttrNone
	lvlColor := levelColor(rec.Level, colors)

	if selected {
		mod = cell.AttrBold
		fg, bg = selectedColors(colors)
		lvlColor = fg
		buf.Fill(area, cell.Cell{
			Rune:     ' ',
			Width:    1,
			FgType:   fg.Type,
			BgType:   bg.Type,
			Fg:       fg.Value,
			Bg:       bg.Value,
			Modifier: mod,
		})
	}

	ts := rec.Time.Format("15:04:05")
	x := buf.SetString(area.X, area.Y, ts+" ", colors.Muted, bg, mod)
	if selected {
		x = buf.SetString(area.X, area.Y, ts+" ", fg, bg, mod)
	}
	x = buf.SetString(x, area.Y, shortLevel(rec.Level), lvlColor, bg, mod|cell.AttrBold)
	if rec.Module != "" {
		modCol := colors.Accent
		if selected {
			modCol = fg
		}
		x = buf.SetString(x, area.Y, " ["+rec.Module+"]", modCol, bg, mod)
	}
	if rec.Message != "" {
		x = buf.SetString(x, area.Y, " "+rec.Message, fg, bg, mod)
	}
	if len(rec.Attrs) > 0 && x < area.Right() {
		var ab strings.Builder
		for _, a := range rec.Attrs {
			if a.Key == "" {
				continue
			}
			ab.WriteByte(' ')
			ab.WriteString(a.Key)
			ab.WriteByte('=')
			ab.WriteString(a.Value.String())
		}
		attrCol := colors.Muted
		if selected {
			attrCol = fg
		}
		buf.SetString(x, area.Y, ab.String(), attrCol, bg, mod)
	}
}

func levelColor(l slog.Level, colors theme.ColorPalette) cell.Color {
	switch {
	case l < slog.LevelInfo:
		return colors.Muted
	case l < slog.LevelWarn:
		return colors.Info
	case l < slog.LevelError:
		return colors.Warning
	default:
		return colors.Danger
	}
}

func countHealthy(results []health.CheckResult) int {
	n := 0
	for _, r := range results {
		if r.Err == nil {
			n++
		}
	}
	return n
}

func formatLabels(labels map[string]string) string {
	if len(labels) == 0 {
		return ""
	}
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(labels[k])
	}
	b.WriteByte('}')
	return b.String()
}

func onOff(v bool) string {
	if v {
		return "on"
	}
	return "off"
}
