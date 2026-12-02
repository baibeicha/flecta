package goatui

import (
	"strings"
	"testing"
	"time"

	"github.com/baibeicha/flecta/web/metrics"
	"github.com/baibeicha/goatui/pkg/core/buffer"
	"github.com/baibeicha/goatui/pkg/driver/input"
	"github.com/baibeicha/goatui/pkg/tea"
	"github.com/baibeicha/goatui/pkg/theme"
)

func TestMetricRingBufferWraparoundAndExtract(t *testing.T) {
	rb := newMetricRingBuffer(8, "counter")
	t0 := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

	// Записываем больше вместимости, чтобы проверить кольцевую перезапись.
	for i := 1; i <= 12; i++ {
		rb.push(float64(i*10), t0.Add(time.Duration(i)*time.Second))
	}
	if rb.count != 8 {
		t.Fatalf("count = %d, want 8", rb.count)
	}

	vals, minV, maxV, latest := rb.extractValues(false, nil)
	want := []float64{50, 60, 70, 80, 90, 100, 110, 120}
	if len(vals) != len(want) {
		t.Fatalf("len(vals) = %d, want %d", len(vals), len(want))
	}
	for i := range want {
		if vals[i] != want[i] {
			t.Fatalf("vals[%d] = %v, want %v", i, vals[i], want[i])
		}
	}
	if minV != 50 || maxV != 120 || latest != 120 {
		t.Fatalf("got range [%v..%v] latest=%v, want [50..120] latest=120", minV, maxV, latest)
	}

	// В режиме rateMode counter даёт +10/с, а первый элемент пропускается, не занижая min.
	rVals, rMin, rMax, rLatest := rb.extractValues(true, nil)
	if len(rVals) != 7 {
		t.Fatalf("rate len = %d, want 7", len(rVals))
	}
	if rMin != 10 || rMax != 10 || rLatest != 10 {
		t.Fatalf("rate stats = [%v..%v] latest=%v, want all 10", rMin, rMax, rLatest)
	}

	// Сброс counter в 0 не уводит Δ/s в минус.
	rb.push(0, t0.Add(13*time.Second))
	rVals, _, _, rLatest = rb.extractValues(true, nil)
	if len(rVals) != 7 || rLatest != 0 {
		t.Fatalf("after counter reset latest rate = %v, want 0", rLatest)
	}
}

func TestMetricsChartStoreLazyAllocationAndZeroReserve(t *testing.T) {
	opts := defaultInspectorOptions()
	store := newMetricsChartStore(opts)

	if store.series != nil {
		t.Fatalf("expected nil series map initially, got %v", store.series)
	}
	rec, plt, bytes := store.ActiveStats()
	if rec != 0 || plt != 0 || bytes != 0 {
		t.Fatalf("initial ActiveStats = (%d,%d,%d), want (0,0,0)", rec, plt, bytes)
	}

	t0 := time.Now()
	samples := []metrics.Sample{
		{Name: "cpu_pct", Type: "gauge", Value: 25},
		{Name: "mem_bytes", Type: "gauge", Value: 1024},
	}
	// Когда сбор выключен, Record не должен выделять буферы.
	store.Record(samples, t0)
	if store.series != nil {
		t.Fatalf("Record with disabled collection allocated series: %v", store.series)
	}
	_, _, bytes = store.ActiveStats()
	if bytes != 0 {
		t.Fatalf("bytes after disabled Record = %d, want 0", bytes)
	}

	// Включаем сбор только для cpu_pct; mem_bytes остаётся без буфера.
	seed := 25.0
	store.SetCollecting("cpu_pct", "gauge", true, &seed, t0)
	rec, plt, b1 := store.ActiveStats()
	if rec != 1 || plt != 0 || b1 <= 0 {
		t.Fatalf("after 1 collect ActiveStats = (%d,%d,%d), want rec=1 plt=0 bytes>0", rec, plt, b1)
	}
	if store.IsCollecting("mem_bytes") {
		t.Fatal("mem_bytes must not have collection enabled")
	}

	// Наносим 2 метрики на один график -> у каждой свой уникальный цветовой слот.
	store.SetPlotted("cpu_pct", "gauge", true, nil, t0)
	store.SetPlotted("mem_bytes", "gauge", true, nil, t0)
	c1, ok1 := store.IsPlotted("cpu_pct")
	c2, ok2 := store.IsPlotted("mem_bytes")
	if !ok1 || !ok2 || c1 == c2 {
		t.Fatalf("expected 2 distinct plotted colors, got (%d,%v) and (%d,%v)", c1, ok1, c2, ok2)
	}
	rec, plt, b2 := store.ActiveStats()
	if rec != 2 || plt != 2 || b2 != 2*b1 {
		t.Fatalf("after 2 plotted ActiveStats = (%d,%d,%d), want (2,2,%d)", rec, plt, b2, 2*b1)
	}

	// При отключении одной метрики её буфер сразу освобождается.
	store.SetCollecting("cpu_pct", "gauge", false, nil, t0)
	if store.IsCollecting("cpu_pct") {
		t.Fatal("cpu_pct collection should be disabled")
	}
	if _, ok := store.IsPlotted("cpu_pct"); ok {
		t.Fatal("cpu_pct should be removed from plot when collection disabled")
	}
	rec, plt, bytes = store.ActiveStats()
	if rec != 1 || plt != 1 || bytes != b1 {
		t.Fatalf("after removing cpu_pct ActiveStats = (%d,%d,%d), want (1,1,%d)", rec, plt, bytes, b1)
	}

	// При отключении всех метрик карта и слайсы полностью освобождаются.
	store.SetCollecting("mem_bytes", "gauge", false, nil, t0)
	if store.series != nil || store.plotted != nil {
		t.Fatalf("expected nil series/plotted when all disabled")
	}
	rec, plt, bytes = store.ActiveStats()
	if rec != 0 || plt != 0 || bytes != 0 {
		t.Fatalf("after all disabled ActiveStats = (%d,%d,%d), want (0,0,0)", rec, plt, bytes)
	}
}

func TestMetricsChartRenderMultiColorBrailleAndModes(t *testing.T) {
	opts := defaultInspectorOptions()
	opts.chartCapacity = 32
	store := newMetricsChartStore(opts)
	t0 := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

	store.SetPlotted("series_a", "gauge", true, nil, t0)
	store.SetPlotted("series_b", "gauge", true, nil, t0)

	for i := 0; i < 16; i++ {
		store.Record([]metrics.Sample{
			{Name: "series_a", Type: "gauge", Value: float64(i * 10)},
			{Name: "series_b", Type: "gauge", Value: float64(200 - i*10)},
		}, t0.Add(time.Duration(i)*time.Second))
	}

	tm := theme.NewThemeManager()
	dracula, _ := tm.SetTheme("dracula")
	colors := dracula.Colors

	buf := buffer.NewBuffer(52, 10)
	store.resetHitRegions()
	store.Render(buf, buffer.NewRect(0, 0, 52, 10), colors, true)

	// Проверяем наличие Braille-символов и минимум двух разных цветов кривых в зоне полотна.
	brailleCols := make(map[uint32]bool)
	brailleCount := 0
	for y := 1; y < 9; y++ {
		for x := 7; x < 52; x++ {
			c := buf.Cell(x, y)
			if c != nil && c.Rune >= 0x2801 && c.Rune <= 0x28FF {
				brailleCount++
				brailleCols[c.Fg] = true
			}
		}
	}
	if brailleCount == 0 {
		t.Fatal("expected Braille curve runes in chart plot area")
	}
	if len(brailleCols) < 2 {
		t.Fatalf("expected at least 2 distinct curve colors on single chart, got %d", len(brailleCols))
	}

	// Сверяем Y-подписи в Norm vs Raw.
	normRow := rowText(buf, 1, 7)
	if !strings.Contains(normRow, "100%") {
		t.Fatalf("expected Norm top Y-label '100%%', got %q", normRow)
	}

	store.normalize = false
	buf2 := buffer.NewBuffer(52, 10)
	store.resetHitRegions()
	store.Render(buf2, buffer.NewRect(0, 0, 52, 10), colors, true)
	rawRow := rowText(buf2, 1, 7)
	if !strings.Contains(rawRow, "200") {
		t.Fatalf("expected Raw top Y-label '200', got %q", rawRow)
	}

	// Проверяем клик по кнопке скрытия [v:Hide] и последующее восстановление через CollapsedBar.
	var hideHit *chartActionHit
	for i := range store.hits {
		if store.hits[i].action == "toggle_visible" {
			hideHit = &store.hits[i]
			break
		}
	}
	if hideHit == nil {
		t.Fatal("expected toggle_visible hit rect in chart toolbar")
	}
	handled, _ := store.HandleMouse(tea.MouseMsg{
		X:      hideHit.rect.X,
		Y:      hideHit.rect.Y,
		Button: input.MouseLeft,
		Action: input.MousePress,
	})
	if !handled || store.visible {
		t.Fatal("clicking [v:Hide] must hide the chart")
	}

	barBuf := buffer.NewBuffer(52, 2)
	store.resetHitRegions()
	store.RenderCollapsedBar(barBuf, buffer.NewRect(0, 0, 52, 1), colors)
	if !strings.Contains(rowText(barBuf, 0, 52), "[v:+Chart]") {
		t.Fatalf("expected collapsed restore pill, got %q", rowText(barBuf, 0, 52))
	}

	// Краевые маленькие размеры не должны паниковать.
	tiny := buffer.NewBuffer(4, 2)
	store.Render(tiny, buffer.NewRect(0, 0, 4, 2), colors, false)
	store.Render(tiny, buffer.NewRect(0, 0, 0, 0), colors, false)
}

func rowText(buf *buffer.Buffer, y, w int) string {
	var b strings.Builder
	for x := 0; x < w; x++ {
		c := buf.Cell(x, y)
		if c == nil || c.Rune == 0 {
			b.WriteByte(' ')
		} else {
			b.WriteRune(c.Rune)
		}
	}
	return b.String()
}
