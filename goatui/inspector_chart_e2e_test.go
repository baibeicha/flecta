package goatui_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/di"
	fgui "github.com/baibeicha/flecta/goatui"
	"github.com/baibeicha/flecta/web/health"
	"github.com/baibeicha/flecta/web/metrics"
	"github.com/baibeicha/goatui/pkg/driver/input"
	"github.com/baibeicha/goatui/pkg/tea"
	"github.com/baibeicha/goatui/pkg/testkit"
)

func TestInspectorMetricsChartInteractiveFlow(t *testing.T) {
	flecta.ResetRegistry()
	defer flecta.ResetRegistry()

	mock, sw := newScreenWatcher(126, 36)
	app := flecta.New(
		fgui.Module(fgui.WithProgramOptions(tea.WithDriver(mock))),
		fgui.InspectorModule(
			fgui.WithInspectorInterval(30*time.Millisecond),
			fgui.WithInspectorChartCapacity(24),
		),
		flecta.Of(health.NewRegistry),
		flecta.Of(metrics.NewRegistry),
	)
	if err := app.Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}

	hReg, _ := di.Resolve[*health.Registry](app.Container())
	hReg.Add("db", func(context.Context) error { return nil })

	mReg, _ := di.Resolve[*metrics.Registry](app.Container())
	mReg.Set("alpha_queue", "Queue depth", nil, 15)
	mReg.Inc("beta_jobs_total", "Jobs done", nil)

	host, _ := di.Resolve[*fgui.Host](app.Container())
	errCh := make(chan error, 1)
	go func() {
		errCh <- host.Run(context.Background())
	}()

	// По умолчанию ни одна метрика не собирается и не резервирует память буферов (0B buf).
	sw.eventually(t, errCh, func(h *testkit.ScreenHarness) bool {
		return h.Contains("alpha_queue") &&
			h.Contains("beta_jobs_total") &&
			h.Contains("0 rec, 0B buf")
	}, "initial zero-buffer chart empty state")

	// Фокусируем таблицу метрик: Logs -> Health ('p') -> Metrics ('p').
	mock.SendRune('p')
	mock.SendRune('p')

	// Наносим первую метрику (Enter), спускаемся вниз и наносим вторую (Enter).
	mock.SendKey(input.KeyEnter, 0, 0)
	mock.SendKey(input.KeyDown, 0, 0)
	mock.SendKey(input.KeyEnter, 0, 0)

	// Обновляем метрики, чтобы на графике появились точки минимум двух кривых.
	mReg.Set("alpha_queue", "Queue depth", nil, 42)
	mReg.Inc("beta_jobs_total", "Jobs done", nil)
	sw.eventually(t, errCh, func(h *testkit.ScreenHarness) bool {
		return h.Contains("2rec/2plt") &&
			h.Contains("[n:Norm]") &&
			h.Contains("[●]") &&
			hasBrailleRunes(h)
	}, "two curves plotted on single chart")

	// Переключаем режимы масштаба ('n'), rate ('d'), паузу ('z') и скрытие/возврат ('v').
	mock.SendRune('n')
	mock.SendRune('d')
	mock.SendRune('z')
	sw.eventually(t, errCh, func(h *testkit.ScreenHarness) bool {
		return h.Contains("[n:Raw]") && h.Contains("[d:Δ/s]") && h.Contains("[z:Pause]")
	}, "chart mode toggles")

	mock.SendRune('v')
	sw.eventually(t, errCh, func(h *testkit.ScreenHarness) bool {
		return h.Contains("[v:+Chart]") && !h.Contains("[n:Raw]")
	}, "chart hidden to collapsed bar")

	// Восстанавливаем кликом мыши по [v:+Chart] прямо в экранном буфере!
	if x, y, ok := findTextCoords(sw.harness, "[v:+Chart]"); ok {
		mock.SendMouse(x, y, input.MouseLeft, input.MousePress, 0)
	} else {
		mock.SendRune('v')
	}
	sw.eventually(t, errCh, func(h *testkit.ScreenHarness) bool {
		return h.Contains("[v:Hide]") && h.Contains("[n:Raw]")
	}, "chart restored")

	// Space отключает буфер для текущей метрики, Shift+X освобождает все буферы до 0B.
	mock.SendKey(input.KeySpace, 0, 0)
	sw.eventually(t, errCh, func(h *testkit.ScreenHarness) bool {
		return h.Contains("1rec/1plt")
	}, "space disabled single metric buffer")

	mock.SendRune('X')
	sw.eventually(t, errCh, func(h *testkit.ScreenHarness) bool {
		return h.Contains("0 rec, 0B buf") && !hasBrailleRunes(h)
	}, "Shift+X released all ring buffers")

	host.Quit()
	if err := <-errCh; err != nil {
		t.Fatalf("Run: %v", err)
	}
}

func TestInspectorChartPreconfiguredMetricsOption(t *testing.T) {
	flecta.ResetRegistry()
	defer flecta.ResetRegistry()

	mock, sw := newScreenWatcher(124, 34)
	app := flecta.New(
		fgui.Module(fgui.WithProgramOptions(tea.WithDriver(mock))),
		fgui.InspectorModule(
			fgui.WithInspectorInterval(30*time.Millisecond),
			fgui.WithInspectorChart(true),
			fgui.WithInspectorChartCapacity(16),
			fgui.WithInspectorChartMetrics("go_goroutines"),
		),
		flecta.Of(health.NewRegistry),
		flecta.Of(metrics.NewRegistry),
	)
	if err := app.Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	host, _ := di.Resolve[*fgui.Host](app.Container())
	errCh := make(chan error, 1)
	go func() {
		errCh <- host.Run(context.Background())
	}()

	sw.eventually(t, errCh, func(h *testkit.ScreenHarness) bool {
		return h.Contains("1rec/1plt") && h.Contains("go_goroutine") && hasBrailleRunes(h)
	}, "preconfigured metric auto-plotted")

	host.Quit()
	if err := <-errCh; err != nil {
		t.Fatalf("Run: %v", err)
	}
}

func hasBrailleRunes(h *testkit.ScreenHarness) bool {
	for _, r := range h.String() {
		if r >= 0x2801 && r <= 0x28FF {
			return true
		}
	}
	return false
}

func findTextCoords(h *testkit.ScreenHarness, needle string) (int, int, bool) {
	lines := strings.Split(h.String(), "\n")
	for y, line := range lines {
		if idx := strings.Index(line, needle); idx >= 0 {
			col := len([]rune(line[:idx]))
			return col, y, true
		}
	}
	return 0, 0, false
}
