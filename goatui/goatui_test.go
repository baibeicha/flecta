package goatui_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/di"
	"github.com/baibeicha/flecta/events"
	fgui "github.com/baibeicha/flecta/goatui"
	flog "github.com/baibeicha/flecta/log"
	"github.com/baibeicha/flecta/web/health"
	"github.com/baibeicha/flecta/web/metrics"
	"github.com/baibeicha/goatui"
	"github.com/baibeicha/goatui/pkg/core/buffer"
	"github.com/baibeicha/goatui/pkg/core/cell"
	"github.com/baibeicha/goatui/pkg/driver/input"
	"github.com/baibeicha/goatui/pkg/router"
	"github.com/baibeicha/goatui/pkg/tea"
	"github.com/baibeicha/goatui/pkg/testkit"
	"github.com/baibeicha/goatui/pkg/window"
)

type screenWatcher struct {
	mock    *testkit.MockDriver
	harness *testkit.ScreenHarness
	offset  int
}

func newScreenWatcher(w, h int) (*testkit.MockDriver, *screenWatcher) {
	mock := testkit.NewMockDriver(w, h)
	return mock, &screenWatcher{
		mock:    mock,
		harness: testkit.NewScreenHarness(w, h),
	}
}

func (w *screenWatcher) feed() {
	if b := w.mock.OutBytes(); len(b) > w.offset {
		w.harness.Feed(b[w.offset:])
		w.offset = len(b)
	}
}

func (w *screenWatcher) eventually(t *testing.T, errCh <-chan error, pred func(*testkit.ScreenHarness) bool, desc string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-errCh:
			t.Fatalf("unexpected background Run termination: %v", err)
		default:
		}
		w.feed()
		if pred(w.harness) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	w.feed()
	t.Fatalf("screen condition (%s) not met within 2s;\nscreen:\n%s", desc, w.harness.String())
}

func (w *screenWatcher) waitText(t *testing.T, errCh <-chan error, substr string) {
	t.Helper()
	w.eventually(t, errCh, func(h *testkit.ScreenHarness) bool {
		return h.Contains(substr)
	}, fmt.Sprintf("contains %q", substr))
}

func eventually(t *testing.T, timeout time.Duration, pred func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if pred() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("condition not met within %s", timeout)
}

type orderCreated struct {
	ID string
}

type orderMsg struct {
	ID string
}

type ordersScreen struct {
	window.BaseScreen
	mu        sync.Mutex
	initCount atomic.Int32
	orders    []string
}

func (s *ordersScreen) Init() tea.Cmd {
	s.initCount.Add(1)
	return nil
}

func (s *ordersScreen) Update(msg tea.Msg) (window.Screen, tea.Cmd) {
	if om, ok := msg.(orderMsg); ok {
		s.mu.Lock()
		s.orders = append(s.orders, om.ID)
		s.mu.Unlock()
	}
	return s, nil
}

func (s *ordersScreen) View(f *tea.Frame) {
	s.mu.Lock()
	line := "orders:" + strings.Join(s.orders, ",")
	inits := s.initCount.Load()
	s.mu.Unlock()
	f.Buffer.SetString(2, 4, fmt.Sprintf("%s [init=%d]", line, inits), cell.DefaultColor(), cell.DefaultColor(), cell.AttrNone)
}

type interactiveInputScreen struct {
	window.BaseScreen
	mu   sync.Mutex
	text string
}

func (s *interactiveInputScreen) ConsumesKey(k input.Key) bool {
	return k.Type == input.KeyRune && !k.HasCtrl() && !k.HasAlt() && k.Rune >= '0' && k.Rune <= '9'
}

func (s *interactiveInputScreen) Update(msg tea.Msg) (window.Screen, tea.Cmd) {
	if km, ok := msg.(tea.KeyMsg); ok && !km.Key.IsRelease() && km.Key.Type == input.KeyRune && !km.Key.HasCtrl() && !km.Key.HasAlt() {
		s.mu.Lock()
		s.text += string(km.Key.Rune)
		s.mu.Unlock()
	}
	return s, nil
}

func (s *interactiveInputScreen) View(f *tea.Frame) {
	s.mu.Lock()
	val := s.text
	s.mu.Unlock()
	f.Buffer.SetString(2, 4, "input-buf:"+val, cell.DefaultColor(), cell.DefaultColor(), cell.AttrNone)
}

type sampleTabs struct {
	sender fgui.Sender
	bus    *events.Bus
	orders *ordersScreen
	editor *interactiveInputScreen
	sub    *events.Subscription
}

func newSampleTabs(sender fgui.Sender, bus *events.Bus) (*sampleTabs, error) {
	sub, err := fgui.Bridge(bus, sender, func(ev *orderCreated) tea.Msg {
		return orderMsg{ID: ev.ID}
	})
	if err != nil {
		return nil, err
	}
	return &sampleTabs{
		sender: sender,
		bus:    bus,
		orders: &ordersScreen{},
		editor: &interactiveInputScreen{},
		sub:    sub,
	}, nil
}

func (t *sampleTabs) RegisterTabs(app *goatui.App) {
	app.AddTab("home", "Home", func(f *tea.Frame, area buffer.Rect) {
		f.Buffer.SetString(area.X+1, area.Y+1, "home-tab-body", cell.DefaultColor(), cell.DefaultColor(), cell.AttrNone)
	})
	app.AddTabScreen("orders", "Orders", t.orders)
	app.AddTabScreen("editor", "Editor", t.editor)
}

func (t *sampleTabs) Shutdown(context.Context) error {
	if t.sub != nil {
		return t.sub.Close()
	}
	return nil
}

func TestModeAppTabsBridgeAndConsumesKey(t *testing.T) {
	flecta.ResetRegistry()
	defer flecta.ResetRegistry()

	mock, sw := newScreenWatcher(100, 30)
	app := flecta.New(
		fgui.Module(fgui.WithProgramOptions(tea.WithDriver(mock))),
		flecta.Set("flecta.goatui.title", "Demo"),
		flecta.Of(newSampleTabs),
	)

	errCh := make(chan error, 1)
	go func() {
		errCh <- fgui.Run(app)
	}()

	sw.waitText(t, errCh, "home-tab-body")

	host, err := di.Resolve[*fgui.Host](app.Container())
	if err != nil {
		t.Fatalf("resolve Host: %v", err)
	}
	if host.Mode() != fgui.ModeApp {
		t.Fatalf("mode = %q, want %q", host.Mode(), fgui.ModeApp)
	}
	if host.App().Tab(fgui.DefaultInspectorTabID) != nil {
		t.Fatal("inspector tab must not be registered without InspectorModule")
	}

	// Переключаемся на Orders ('2'), шлём событие через Bridge и убеждаемся в однократном Init/Update.
	mock.SendRune('2')
	sw.waitText(t, errCh, "[init=1]")

	bus, err := di.Resolve[*events.Bus](app.Container())
	if err != nil {
		t.Fatalf("resolve Bus: %v", err)
	}
	if err := bus.Publish(context.Background(), &orderCreated{ID: "order-42"}); err != nil {
		t.Fatalf("publish orderCreated: %v", err)
	}
	sw.waitText(t, errCh, "orders:order-42 [init=1]")

	tabs, _ := di.Resolve[*sampleTabs](app.Container())
	if got := tabs.orders.initCount.Load(); got != 1 {
		t.Fatalf("ordersScreen Init() count = %d, want 1 (no duplicate lifecycle)", got)
	}

	// Переключаемся на Editor ('3') и проверяем ConsumesKey: цифра '1' остаётся внутри экрана.
	mock.SendRune('3')
	sw.waitText(t, errCh, "input-buf:")
	mock.SendRune('1')
	sw.waitText(t, errCh, "input-buf:1")

	mock.SendKey(input.KeyRune, 'q', input.ModCtrl)
	if err := <-errCh; err != nil {
		t.Fatalf("Run error: %v", err)
	}
}

type textScreen struct {
	window.BaseScreen
	text string
}

func (s *textScreen) View(f *tea.Frame) {
	f.Buffer.SetString(1, 1, s.text, cell.DefaultColor(), cell.DefaultColor(), cell.AttrNone)
}

type sampleRoutes struct{}

func (sampleRoutes) Routes(r *router.Router) {
	r.Handle("/", func(*router.RouteContext) any {
		return &textScreen{text: "screen:home"}
	})
	r.Handle("/status", func(*router.RouteContext) any {
		return &textScreen{text: "screen:status"}
	})
}

func TestModeWindowRoutingAndNoInspectorByDefault(t *testing.T) {
	flecta.ResetRegistry()
	defer flecta.ResetRegistry()

	mock, sw := newScreenWatcher(90, 24)
	app := flecta.New(
		fgui.Module(fgui.WithProgramOptions(tea.WithDriver(mock))),
		flecta.Of(func() sampleRoutes { return sampleRoutes{} }),
	)

	errCh := make(chan error, 1)
	go func() {
		errCh <- fgui.Run(app)
	}()

	sw.waitText(t, errCh, "screen:home")

	host, err := di.Resolve[*fgui.Host](app.Container())
	if err != nil {
		t.Fatalf("resolve Host: %v", err)
	}
	if host.Mode() != fgui.ModeWindow {
		t.Fatalf("mode = %q, want %q", host.Mode(), fgui.ModeWindow)
	}
	if _, _, ok := host.Router().Match(fgui.DefaultInspectorRoute); ok {
		t.Fatal("inspector route must not be registered without InspectorModule")
	}

	host.Send(window.NavigateMsg{URL: "/status"})
	sw.waitText(t, errCh, "screen:status")

	host.Quit()
	if err := <-errCh; err != nil {
		t.Fatalf("Run error: %v", err)
	}
}

func TestInspectorModuleInAppAndWindowModes(t *testing.T) {
	t.Run("app", func(t *testing.T) {
		flecta.ResetRegistry()
		defer flecta.ResetRegistry()

		mock, sw := newScreenWatcher(120, 32)
		app := flecta.New(
			fgui.Module(fgui.WithProgramOptions(tea.WithDriver(mock))),
			fgui.InspectorModule(fgui.WithInspectorInterval(25*time.Millisecond)),
			flecta.Of(health.NewRegistry),
			flecta.Of(metrics.NewRegistry),
		)

		if err := app.Build(context.Background()); err != nil {
			t.Fatalf("Build: %v", err)
		}

		hReg, _ := di.Resolve[*health.Registry](app.Container())
		hReg.Add("auth", func(context.Context) error { return nil })
		hReg.Add("cache", func(context.Context) error { return errors.New("timeout") })
		hReg.Add("db", func(context.Context) error { return nil })

		mReg, _ := di.Resolve[*metrics.Registry](app.Container())
		mReg.Inc("jobs_total", "Jobs processed", nil)
		mReg.Inc("jobs_total", "Jobs processed", nil)
		mReg.Inc("jobs_total", "Jobs processed", nil)

		logger, _ := di.Resolve[*slog.Logger](app.Container())
		flog.Module(logger, "worker").Warn("disk usage high", "pct", 91)

		host, _ := di.Resolve[*fgui.Host](app.Container())
		errCh := make(chan error, 1)
		go func() {
			errCh <- host.Run(context.Background())
		}()

		sw.eventually(t, errCh, func(h *testkit.ScreenHarness) bool {
			return h.Contains("Inspector") &&
				h.Contains("HEALTH: 2/3 DEGRADED") &&
				h.Contains("[OK]") &&
				h.Contains("auth") &&
				h.Contains("db") &&
				h.Contains("[FAIL]") &&
				h.Contains("cache") &&
				h.Contains("timeout") &&
				h.Contains("jobs_total") &&
				h.Contains("cnt") &&
				h.Contains("3") &&
				h.Contains("disk usage high") &&
				h.Contains("[worker]") &&
				h.Contains("pct=91")
		}, "inspector initial health/metrics/logs")

		// Переключаем фильтр на ERROR: WARN исчезает со строгой проверкой [min:ERR].
		mock.SendRune('l') // INF
		mock.SendRune('l') // WRN
		mock.SendRune('l') // ERR
		sw.eventually(t, errCh, func(h *testkit.ScreenHarness) bool {
			return h.Contains("[min:ERR]") &&
				h.Contains("waiting for slog records...") &&
				!h.Contains("disk usage high")
		}, "filter logs to ERR")

		// Возвращаем DBG и переключаем фокус на Health ('p'), затем сортируем ('s': failing first).
		mock.SendRune('l') // DBG
		sw.waitText(t, errCh, "disk usage high")

		// До сортировки алфавитный порядок ставит [OK] auth выше [FAIL] cache.
		sBefore := sw.harness.String()
		if strings.Index(sBefore, "[OK]") > strings.Index(sBefore, "[FAIL]") {
			t.Fatalf("expected alphabetical [OK] auth before [FAIL] cache initially;\n%s", sBefore)
		}

		mock.SendRune('p') // focus healthTable
		mock.SendRune('s') // sort failing first -> [FAIL] cache выше [OK] auth
		sw.eventually(t, errCh, func(h *testkit.ScreenHarness) bool {
			s := h.String()
			failIdx := strings.Index(s, "[FAIL]")
			okIdx := strings.Index(s, "[OK]")
			return failIdx >= 0 && okIdx >= 0 && failIdx < okIdx
		}, "health failing-first sort")

		// Возвращаем фокус на Logs ('p' x2) и очищаем буфер ('c').
		mock.SendRune('p') // metricsTable
		mock.SendRune('p') // logs
		mock.SendRune('c')
		eventually(t, 2*time.Second, func() bool {
			return host.LogBuffer().Len() == 0
		})

		host.Quit()
		if err := <-errCh; err != nil {
			t.Fatalf("Run: %v", err)
		}
		if err := app.Close(context.Background()); err != nil {
			t.Fatalf("Close: %v", err)
		}
	})

	t.Run("window", func(t *testing.T) {
		flecta.ResetRegistry()
		defer flecta.ResetRegistry()

		mock, sw := newScreenWatcher(110, 30)
		app := flecta.New(
			fgui.Module(fgui.WithProgramOptions(tea.WithDriver(mock))),
			fgui.InspectorModule(fgui.WithInspectorRoute("/debug"), fgui.WithInspectorInterval(25*time.Millisecond)),
			flecta.Set("flecta.goatui.mode", fgui.ModeWindow),
			flecta.Set("flecta.goatui.initial_route", "/debug"),
			flecta.Of(health.NewRegistry),
			flecta.Of(func() sampleRoutes { return sampleRoutes{} }),
		)

		if err := app.Build(context.Background()); err != nil {
			t.Fatalf("Build: %v", err)
		}
		hReg, _ := di.Resolve[*health.Registry](app.Container())
		hReg.Add("api", func(context.Context) error { return nil })

		logger, _ := di.Resolve[*slog.Logger](app.Container())
		logger.Info("window-inspector-ready")

		host, _ := di.Resolve[*fgui.Host](app.Container())
		errCh := make(chan error, 1)
		go func() {
			errCh <- host.Run(context.Background())
		}()

		sw.eventually(t, errCh, func(h *testkit.ScreenHarness) bool {
			return h.Contains("HEALTH: 1/1 OK") &&
				h.Contains("[OK]") &&
				h.Contains("api") &&
				h.Contains("window-inspector-ready")
		}, "window inspector view")

		// В ModeWindow Tab переключает фокус на таблицу Health.
		mock.SendKey(input.KeyTab, 0, cell.AttrNone)
		mock.SendKey(input.KeyDown, 0, cell.AttrNone)

		host.Quit()
		if err := <-errCh; err != nil {
			t.Fatalf("Run: %v", err)
		}
		if err := app.Close(context.Background()); err != nil {
			t.Fatalf("Close: %v", err)
		}
	})
}

func TestEnableIdempotencyAndResetRegistry(t *testing.T) {
	flecta.ResetRegistry()
	defer flecta.ResetRegistry()

	for i := range 2 {
		mock, sw := newScreenWatcher(80, 24)
		fgui.Enable(fgui.WithProgramOptions(tea.WithDriver(mock)))
		fgui.Enable(fgui.WithProgramOptions(tea.WithDriver(mock)))
		fgui.EnableInspector()
		fgui.EnableInspector()

		app := flecta.New()
		errCh := make(chan error, 1)
		go func() {
			errCh <- fgui.Run(app)
		}()

		sw.waitText(t, errCh, "Inspector")
		mock.SendKey(input.KeyRune, 'q', input.ModCtrl)
		if err := <-errCh; err != nil {
			t.Fatalf("iteration %d Run: %v", i, err)
		}
		flecta.ResetRegistry()
	}
}

func TestBackgroundModeAndLogSuppressionLifecycle(t *testing.T) {
	flecta.ResetRegistry()
	defer flecta.ResetRegistry()

	var rawOut bytes.Buffer
	rawMu := &sync.Mutex{}
	testLogger := slog.New(slog.NewTextHandler(&lockedWriter{mu: rawMu, buf: &rawOut}, nil))

	mock := testkit.NewMockDriver(100, 26)
	var exited atomic.Bool

	app := flecta.New(
		fgui.Module(
			fgui.WithProgramOptions(tea.WithDriver(mock)),
			fgui.WithOnExit(func(error) { exited.Store(true) }),
		),
		fgui.InspectorModule(fgui.WithInspectorInterval(0)),
		flecta.Set("flecta.goatui.background", true),
		flecta.Set("flecta.goatui.suppress_stdout", true),
		flecta.Set("flecta.goatui.title", "BgDemo"),
	)

	ctx := context.Background()
	if err := app.Build(ctx); err != nil {
		t.Fatalf("Build: %v", err)
	}
	if err := app.Close(ctx); err != nil {
		t.Fatalf("Close initial: %v", err)
	}
	if !exited.Load() {
		t.Fatal("expected WithOnExit to fire on Close")
	}

	mock2, sw2 := newScreenWatcher(100, 26)
	app2 := flecta.New(
		fgui.Module(fgui.WithProgramOptions(tea.WithDriver(mock2))),
		fgui.InspectorModule(fgui.WithInspectorInterval(0)),
		flecta.Set("flecta.goatui.background", true),
		flecta.Set("flecta.goatui.suppress_stdout", true),
		flecta.WithLogger(testLogger),
	)

	if err := app2.Build(ctx); err != nil {
		t.Fatalf("Build app2: %v", err)
	}
	host, err := di.Resolve[*fgui.Host](app2.Container())
	if err != nil {
		t.Fatalf("resolve host: %v", err)
	}
	logger, err := di.Resolve[*slog.Logger](app2.Container())
	if err != nil {
		t.Fatalf("resolve logger: %v", err)
	}

	eventually(t, 2*time.Second, func() bool {
		return host.LogBuffer().IsOutputSuppressed()
	})

	logger.Info("secret-during-tui")
	errCh := make(chan error, 1)
	sw2.waitText(t, errCh, "secret-during-tui")

	rawMu.Lock()
	duringText := rawOut.String()
	rawMu.Unlock()
	if strings.Contains(duringText, "secret-during-tui") {
		t.Fatalf("expected stdout logger suppressed during active TUI, got %q", duringText)
	}

	if err := app2.Close(ctx); err != nil {
		t.Fatalf("Close app2: %v", err)
	}
	select {
	case <-host.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("host.Done not closed after app.Close")
	}

	if host.LogBuffer().IsOutputSuppressed() {
		t.Fatal("expected output suppression disabled after Shutdown")
	}

	logger.Info("visible-after-close")
	rawMu.Lock()
	afterText := rawOut.String()
	rawMu.Unlock()
	if !strings.Contains(afterText, "visible-after-close") {
		t.Fatalf("expected logger forwarded after Close, got %q", afterText)
	}
}

func TestConfigValidationAndThemesAndFPS(t *testing.T) {
	flecta.ResetRegistry()
	defer flecta.ResetRegistry()

	t.Run("invalid mode", func(t *testing.T) {
		app := flecta.New(
			fgui.Module(),
			flecta.Set("flecta.goatui.mode", "broken"),
		)
		if err := app.Build(context.Background()); err == nil {
			t.Fatal("expected validation error for invalid mode")
		}
		h := fgui.NewHost(fgui.HostDeps{Config: &fgui.Section{Mode: "broken"}})
		if err := h.Prepare(context.Background()); !errors.Is(err, fgui.ErrInvalidConfig) {
			t.Fatalf("want ErrInvalidConfig, got %v", err)
		}
	})

	t.Run("invalid fps", func(t *testing.T) {
		h := fgui.NewHost(fgui.HostDeps{Config: &fgui.Section{FPS: -5}})
		if err := h.Prepare(context.Background()); !errors.Is(err, fgui.ErrInvalidConfig) {
			t.Fatalf("want ErrInvalidConfig, got %v", err)
		}
	})

	t.Run("unknown theme", func(t *testing.T) {
		app := flecta.New(
			fgui.Module(),
			flecta.Set("flecta.goatui.theme", "no-such-theme-xyz"),
		)
		err := app.Build(context.Background())
		if !errors.Is(err, fgui.ErrInvalidConfig) {
			t.Fatalf("want ErrInvalidConfig, got %v", err)
		}
	})

	t.Run("valid theme and fps", func(t *testing.T) {
		mock, sw := newScreenWatcher(60, 12)
		app := flecta.New(
			fgui.Module(
				fgui.WithModel(&customModel{}),
				fgui.WithProgramOptions(tea.WithDriver(mock)),
			),
			flecta.Set("flecta.goatui.theme", "nord"),
			flecta.Set("flecta.goatui.fps", 60),
		)
		errCh := make(chan error, 1)
		go func() {
			errCh <- fgui.Run(app)
		}()

		sw.waitText(t, errCh, "custom-model:0")

		host, err := di.Resolve[*fgui.Host](app.Container())
		if err != nil {
			t.Fatalf("resolve Host: %v", err)
		}
		if got := host.ThemeManager().Current().Name; got != "Nord" {
			t.Fatalf("theme = %q, want Nord", got)
		}
		if got := host.Config().FPS; got != 60 {
			t.Fatalf("FPS = %d, want 60", got)
		}

		host.Quit()
		if err := <-errCh; err != nil {
			t.Fatalf("Run: %v", err)
		}
	})
}

func TestCustomModelMode(t *testing.T) {
	flecta.ResetRegistry()
	defer flecta.ResetRegistry()

	mock, sw := newScreenWatcher(60, 12)
	m := &customModel{}
	app := flecta.New(
		fgui.Module(
			fgui.WithModel(m),
			fgui.WithProgramOptions(tea.WithDriver(mock)),
		),
	)

	errCh := make(chan error, 1)
	go func() {
		errCh <- fgui.Run(app)
	}()

	sw.waitText(t, errCh, "custom-model:0")

	host, _ := di.Resolve[*fgui.Host](app.Container())
	host.Send(incMsg{})
	sw.waitText(t, errCh, "custom-model:1")

	host.Quit()
	if err := <-errCh; err != nil {
		t.Fatalf("Run: %v", err)
	}
}

type incMsg struct{}

type customModel struct {
	count int
}

func (m *customModel) Init() tea.Cmd { return nil }

func (m *customModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if _, ok := msg.(incMsg); ok {
		m.count++
	}
	return m, nil
}

func (m *customModel) View(f *tea.Frame) {
	f.Buffer.SetString(0, 0, fmt.Sprintf("custom-model:%d", m.count), cell.DefaultColor(), cell.DefaultColor(), cell.AttrNone)
}

type lockedWriter struct {
	mu  *sync.Mutex
	buf *bytes.Buffer
}

func (w *lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}
