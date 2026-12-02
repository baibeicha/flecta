package goatui

import (
	"fmt"
	"math"
	"strings"
	"time"
	"unsafe"

	"github.com/baibeicha/flecta/web/metrics"
	"github.com/baibeicha/goatui/pkg/core/buffer"
	"github.com/baibeicha/goatui/pkg/core/cell"
	"github.com/baibeicha/goatui/pkg/driver/input"
	"github.com/baibeicha/goatui/pkg/style"
	"github.com/baibeicha/goatui/pkg/tea"
	"github.com/baibeicha/goatui/pkg/theme"
)

const (
	// DefaultInspectorChartCapacity задаёт вместимость кольцевого буфера на одну
	// включённую метрику (при отключённом сборе буфер не выделяется вообще).
	DefaultInspectorChartCapacity = 120

	minInspectorChartCapacity = 8
	maxPlottedChartColors     = 8
)

var (
	// Точечные биты Braille (2 колонки x 4 строки), совпадающие с widgets.BrailleCanvas.
	chartBrailleBits = [4][2]uint8{
		{0x01, 0x08},
		{0x02, 0x10},
		{0x04, 0x20},
		{0x40, 0x80},
	}

	chartFallbackHex = []string{
		"#38BDF8", // sky cyan
		"#4ADE80", // emerald green
		"#FBBF24", // amber gold
		"#FB7185", // rose coral
		"#C084FC", // violet
		"#2DD4BF", // teal
		"#FB923C", // orange
		"#E879F9", // fuchsia
	}
)

type metricSamplePoint struct {
	value float64
	dtSec float32
}

// metricRingBuffer хранит ограниченное число последних сэмплов метрики без
// дальнейших аллокаций после включения сбора.
type metricRingBuffer struct {
	pts      []metricSamplePoint
	head     int
	count    int
	colorIdx int // -1 если не выведена на график
	mType    string
	hasPrev  bool
	prevRaw  float64
	prevAt   time.Time
}

func newMetricRingBuffer(capacity int, mType string) *metricRingBuffer {
	if capacity < minInspectorChartCapacity {
		capacity = minInspectorChartCapacity
	}
	return &metricRingBuffer{
		pts:      make([]metricSamplePoint, capacity),
		colorIdx: -1,
		mType:    mType,
	}
}

func (rb *metricRingBuffer) bytesAllocated() int {
	if rb == nil || len(rb.pts) == 0 {
		return 0
	}
	return cap(rb.pts) * int(unsafe.Sizeof(metricSamplePoint{}))
}

func (rb *metricRingBuffer) push(val float64, at time.Time) {
	if rb == nil || len(rb.pts) == 0 || math.IsNaN(val) || math.IsInf(val, 0) {
		return
	}
	var dt float32
	if rb.hasPrev && !at.IsZero() && !rb.prevAt.IsZero() {
		sec := at.Sub(rb.prevAt).Seconds()
		if sec > 0 {
			dt = float32(sec)
		}
	}
	rb.pts[rb.head] = metricSamplePoint{value: val, dtSec: dt}
	rb.head = (rb.head + 1) % len(rb.pts)
	if rb.count < len(rb.pts) {
		rb.count++
	}
	rb.prevRaw = val
	rb.prevAt = at
	rb.hasPrev = true
}

func (rb *metricRingBuffer) clear() {
	if rb == nil {
		return
	}
	rb.head = 0
	rb.count = 0
	rb.hasPrev = false
	rb.prevRaw = 0
	rb.prevAt = time.Time{}
}

// extractValues записывает хронологические значения серии в dst[:0].
// В режиме rateMode для counter отрицательные скачки (reset) сглаживаются в 0.
func (rb *metricRingBuffer) extractValues(rateMode bool, dst []float64) (vals []float64, minV, maxV, latest float64) {
	vals = dst[:0]
	if rb == nil || rb.count == 0 || len(rb.pts) == 0 {
		return vals, 0, 0, 0
	}
	n := len(rb.pts)
	start := (rb.head - rb.count + n) % n
	for i := 0; i < rb.count; i++ {
		idx := (start + i) % n
		cur := rb.pts[idx]
		v := cur.value
		if rateMode {
			if i == 0 || cur.dtSec <= 0 {
				continue
			}
			prevIdx := (start + i - 1) % n
			delta := cur.value - rb.pts[prevIdx].value
			if rb.mType == "counter" && delta < 0 {
				delta = 0
			}
			v = delta / float64(cur.dtSec)
		}
		if len(vals) == 0 || v < minV {
			minV = v
		}
		if len(vals) == 0 || v > maxV {
			maxV = v
		}
		vals = append(vals, v)
		latest = v
	}
	return vals, minV, maxV, latest
}

type chartActionHit struct {
	rect   buffer.Rect
	action string
	target string
}

type preparedChartSeries struct {
	key      string
	colorIdx int
	color    cell.Color
	vals     []float64
	minV     float64
	maxV     float64
	latest   float64
}

// metricsChartStore управляет единственным графиком в панели метрик и
// ленивыми кольцевыми буферами: метрики с отключённым сбором не занимают
// ни одного байта в буфере.
type metricsChartStore struct {
	capacity  int
	visible   bool
	normalize bool
	rateMode  bool
	paused    bool
	chartPct  int

	// series содержит буферы ТОЛЬКО для метрик с включённым сбором.
	series  map[string]*metricRingBuffer
	plotted []string

	// Переиспользуемые буферы отрисовки (без аллокаций на каждом кадре).
	brailleMasks  []uint8
	brailleColors []int8
	valScratch    []float64
	prepared      []preparedChartSeries

	// Координаты кликабельных элементов последнего кадра.
	hits        []chartActionHit
	lastDivY    int
	lastArea    buffer.Rect
	lastBarArea buffer.Rect
}

func newMetricsChartStore(opts inspectorOptions) *metricsChartStore {
	capN := opts.chartCapacity
	if capN <= 0 {
		capN = DefaultInspectorChartCapacity
	} else if capN < minInspectorChartCapacity {
		capN = minInspectorChartCapacity
	}
	st := &metricsChartStore{
		capacity:  capN,
		visible:   opts.chartVisible,
		normalize: true,
		chartPct:  46,
		lastDivY:  -1,
	}
	now := time.Now()
	for _, key := range opts.chartMetrics {
		key = strings.TrimSpace(key)
		if key != "" {
			st.SetPlotted(key, "", true, nil, now)
		}
	}
	return st
}

// Capacity возвращает размер кольцевого буфера (в точках) на одну активную метрику.
func (s *metricsChartStore) Capacity() int { return s.capacity }

// Visible показывает, открыта ли область единственного графика.
func (s *metricsChartStore) Visible() bool { return s.visible }

// IsCollecting возвращает true, если для метрики выделен кольцевой буфер.
func (s *metricsChartStore) IsCollecting(key string) bool {
	if s == nil || len(s.series) == 0 {
		return false
	}
	_, ok := s.series[key]
	return ok
}

// IsPlotted возвращает цветовой слот метрики и признак её отображения на графике.
func (s *metricsChartStore) IsPlotted(key string) (int, bool) {
	if s == nil || len(s.series) == 0 {
		return -1, false
	}
	rb := s.series[key]
	if rb == nil || rb.colorIdx < 0 {
		return -1, false
	}
	return rb.colorIdx, true
}

// ActiveStats возвращает число собираемых и отображаемых серий, а также суммарно
// зарезервированную под кольцевые буферы память в байтах (0 при полном отключении).
func (s *metricsChartStore) ActiveStats() (collecting, plotted, bytes int) {
	if s == nil {
		return 0, 0, 0
	}
	for _, rb := range s.series {
		collecting++
		bytes += rb.bytesAllocated()
	}
	return collecting, len(s.plotted), bytes
}

// SetCollecting включает или отключает сбор истории для метрики.
// При disabled == true (enabled == false) буфер немедленно освобождается и удаляется.
func (s *metricsChartStore) SetCollecting(key, mType string, enabled bool, seed *float64, at time.Time) {
	if s == nil || key == "" {
		return
	}
	if !enabled {
		s.removeFromPlotted(key)
		if rb, ok := s.series[key]; ok {
			rb.pts = nil
			delete(s.series, key)
		}
		if len(s.series) == 0 {
			s.series = nil
			s.plotted = nil
		}
		return
	}
	if s.series == nil {
		s.series = make(map[string]*metricRingBuffer, 4)
	}
	rb, ok := s.series[key]
	if !ok {
		rb = newMetricRingBuffer(s.capacity, mType)
		s.series[key] = rb
		if seed != nil {
			rb.push(*seed, at)
		}
	} else if mType != "" && rb.mType == "" {
		rb.mType = mType
	}
}

// ToggleCollect переключает сбор метрики и возвращает новое состояние.
func (s *metricsChartStore) ToggleCollect(key, mType string, seed *float64, at time.Time) bool {
	next := !s.IsCollecting(key)
	s.SetCollecting(key, mType, next, seed, at)
	return next
}

// SetPlotted включает или выключает кривую на графике; при включении автоматически
// активирует кольцевой буфер для метрики.
func (s *metricsChartStore) SetPlotted(key, mType string, plot bool, seed *float64, at time.Time) {
	if s == nil || key == "" {
		return
	}
	if !plot {
		s.removeFromPlotted(key)
		return
	}
	if !s.IsCollecting(key) {
		s.SetCollecting(key, mType, true, seed, at)
	}
	rb := s.series[key]
	if rb == nil {
		return
	}
	if rb.colorIdx >= 0 {
		return
	}
	rb.colorIdx = s.nextColorSlot()
	s.plotted = append(s.plotted, key)
}

// TogglePlot переключает отображение метрики на графике.
func (s *metricsChartStore) TogglePlot(key, mType string, seed *float64, at time.Time) bool {
	_, plotted := s.IsPlotted(key)
	s.SetPlotted(key, mType, !plotted, seed, at)
	return !plotted
}

func (s *metricsChartStore) removeFromPlotted(key string) {
	if rb, ok := s.series[key]; ok {
		rb.colorIdx = -1
	}
	for i, k := range s.plotted {
		if k == key {
			s.plotted = append(s.plotted[:i], s.plotted[i+1:]...)
			break
		}
	}
}

func (s *metricsChartStore) nextColorSlot() int {
	used := make([]bool, maxPlottedChartColors)
	for _, k := range s.plotted {
		if rb := s.series[k]; rb != nil && rb.colorIdx >= 0 && rb.colorIdx < len(used) {
			used[rb.colorIdx] = true
		}
	}
	for i, u := range used {
		if !u {
			return i
		}
	}
	return len(s.plotted) % maxPlottedChartColors
}

// Record добавляет новые значения ТОЛЬКО в уже включённые кольцевые буферы.
// Если ни одна метрика не собирается, завершается за O(1) без аллокаций.
func (s *metricsChartStore) Record(samples []metrics.Sample, at time.Time) {
	if s == nil || s.paused || len(s.series) == 0 || len(samples) == 0 {
		return
	}
	if at.IsZero() {
		at = time.Now()
	}
	for _, sample := range samples {
		key := metricSeriesKey(sample)
		rb, ok := s.series[key]
		if !ok {
			continue
		}
		if rb.mType == "" && sample.Type != "" {
			rb.mType = sample.Type
		}
		rb.push(sample.Value, at)
	}
}

// ClearSamples сбрасывает накопленные точки в активных буферах, сохраняя подписки.
func (s *metricsChartStore) ClearSamples() {
	if s == nil {
		return
	}
	for _, rb := range s.series {
		rb.clear()
	}
}

// DisableAll отключает сбор и график для всех метрик и освобождает всю память буферов.
func (s *metricsChartStore) DisableAll() {
	if s == nil {
		return
	}
	for k, rb := range s.series {
		rb.pts = nil
		delete(s.series, k)
	}
	s.series = nil
	s.plotted = nil
	s.brailleMasks = nil
	s.brailleColors = nil
	s.valScratch = nil
	s.prepared = nil
}

func (s *metricsChartStore) resetHitRegions() {
	s.hits = s.hits[:0]
	s.lastDivY = -1
	s.lastArea = buffer.Rect{}
	s.lastBarArea = buffer.Rect{}
}

func (s *metricsChartStore) addHit(rect buffer.Rect, action, target string) {
	if !rect.IsEmpty() {
		s.hits = append(s.hits, chartActionHit{rect: rect, action: action, target: target})
	}
}

// HandleMouse обрабатывает клики по панели графика и легенде.
// Возвращает action ("select_metric", "handled", или ""), target (ключ метрики при "select_metric").
func (s *metricsChartStore) HandleMouse(mm tea.MouseMsg) (handled bool, selectedMetric string) {
	if s == nil || mm.Action != input.MousePress || mm.Button != input.MouseLeft {
		return false, ""
	}
	for _, h := range s.hits {
		if !h.rect.Contains(mm.X, mm.Y) {
			continue
		}
		switch h.action {
		case "toggle_visible":
			s.visible = !s.visible
			return true, ""
		case "toggle_scale":
			s.normalize = !s.normalize
			return true, ""
		case "toggle_mode":
			s.rateMode = !s.rateMode
			return true, ""
		case "toggle_pause":
			s.paused = !s.paused
			return true, ""
		case "clear_samples":
			s.ClearSamples()
			return true, ""
		case "select_metric":
			return true, h.target
		}
	}
	return false, ""
}

// RenderCollapsedBar рисует компактную 1-строчную панель, когда график скрыт.
func (s *metricsChartStore) RenderCollapsedBar(buf *buffer.Buffer, area buffer.Rect, colors theme.ColorPalette) {
	if s == nil || area.IsEmpty() {
		return
	}
	s.lastBarArea = area
	recCount, plotCount, bytes := s.ActiveStats()
	y := area.Y
	for x := area.X; x < area.Right(); x++ {
		buf.SetRune(x, y, ' ', colors.Muted, cell.DefaultColor(), cell.AttrNone)
	}
	btnLabel := "[v:+Chart]"
	btnW := min(len(btnLabel), area.Width)
	btnRect := buffer.NewRect(area.X, y, btnW, 1)
	buf.SetString(area.X, y, btnLabel[:btnW], colors.Primary, cell.DefaultColor(), cell.AttrBold)
	s.addHit(btnRect, "toggle_visible", "")

	x := area.X + btnW
	info := fmt.Sprintf("  Rec:%d Plot:%d Buf:%s", recCount, plotCount, formatByteSize(bytes))
	if x < area.Right() {
		buf.SetString(x, y, clipRunes(info, area.Right()-x), colors.Muted, cell.DefaultColor(), cell.AttrNone)
	}
}

// Render отрисовывает блок единственного мульти-метрического графика с кольцевыми буферами.
func (s *metricsChartStore) Render(buf *buffer.Buffer, area buffer.Rect, colors theme.ColorPalette, focused bool) {
	if s == nil || area.Height < 3 || area.Width < 12 {
		return
	}
	s.lastArea = area
	s.lastDivY = area.Y

	// 1. Верхняя строка: горизонтальный разделитель + панель кнопок управления.
	s.renderToolbar(buf, buffer.NewRect(area.X, area.Y, area.Width, 1), colors, focused)

	if area.Height == 3 && len(s.plotted) > 0 {
		// Мини-режим: панель, 1 строка полотна, легенда.
	}
	plotTop := area.Y + 1
	legendY := area.Bottom() - 1
	plotH := legendY - plotTop

	palette := buildCurvePalette(colors)
	if len(s.plotted) == 0 {
		s.renderEmptyState(buf, buffer.NewRect(area.X, plotTop, area.Width, area.Height-1), colors)
		return
	}

	if plotH >= 1 {
		s.renderPlot(buf, buffer.NewRect(area.X, plotTop, area.Width, plotH), colors, palette)
	}
	s.renderLegend(buf, buffer.NewRect(area.X, legendY, area.Width, 1), colors, palette)
}

func (s *metricsChartStore) renderToolbar(buf *buffer.Buffer, bar buffer.Rect, colors theme.ColorPalette, focused bool) {
	recCount, _, bytes := s.ActiveStats()
	y := bar.Y

	ruleCol := colors.Muted
	if focused {
		ruleCol = colors.Primary
	}
	for x := bar.X; x < bar.Right(); x++ {
		buf.SetRune(x, y, '─', ruleCol, cell.DefaultColor(), cell.AttrNone)
	}

	bufStr := formatByteSize(bytes)
	var title string
	if bar.Width >= 54 {
		title = fmt.Sprintf(" Chart (%drec %s) ", recCount, bufStr)
	} else {
		title = fmt.Sprintf(" %s ", bufStr)
	}

	normLbl := "[n:Norm]"
	if !s.normalize {
		normLbl = "[n:Raw]"
	}
	modeLbl := "[d:Val]"
	if s.rateMode {
		modeLbl = "[d:Δ/s]"
	}
	pauseLbl := "[z:Run]"
	if s.paused {
		pauseLbl = "[z:Pause]"
	}
	visLbl := "[v:Hide]"
	clrLbl := "[x:Clr]"
	if bar.Width < 48 {
		normLbl = "[n]"
		if !s.normalize {
			normLbl = "[nR]"
		}
		modeLbl = "[d]"
		if s.rateMode {
			modeLbl = "[dΔ]"
		}
		pauseLbl = "[z]"
		if s.paused {
			pauseLbl = "[||]"
		}
		visLbl = "[v]"
		clrLbl = "[x]"
	}

	type btnSpec struct {
		label  string
		action string
		fg     cell.Color
		bold   bool
	}
	pauseCol := colors.Success
	if s.paused {
		pauseCol = colors.Warning
	}
	buttons := []btnSpec{
		{label: visLbl, action: "toggle_visible", fg: colors.Primary, bold: false},
		{label: normLbl, action: "toggle_scale", fg: colors.Info, bold: s.normalize},
		{label: modeLbl, action: "toggle_mode", fg: colors.Accent, bold: s.rateMode},
		{label: pauseLbl, action: "toggle_pause", fg: pauseCol, bold: s.paused},
		{label: clrLbl, action: "clear_samples", fg: colors.Muted, bold: false},
	}

	buttonsW := 0
	for i, b := range buttons {
		if i > 0 {
			buttonsW++
		}
		buttonsW += len([]rune(b.label))
	}

	x := bar.X
	if bar.Width-buttonsW > 4 {
		clippedTitle := clipRunes(title, bar.Width-buttonsW-1)
		titleCol := colors.Secondary
		if focused {
			titleCol = colors.Primary
		}
		x = buf.SetString(bar.X, y, clippedTitle, titleCol, cell.DefaultColor(), cell.AttrBold)
	}

	btnStart := bar.Right() - buttonsW
	if btnStart < x {
		btnStart = x
	}
	curX := btnStart
	for _, b := range buttons {
		bw := len([]rune(b.label))
		if curX >= bar.Right() {
			break
		}
		if curX+bw > bar.Right() {
			break
		}
		mod := cell.AttrNone
		if b.bold {
			mod = cell.AttrBold
		}
		buf.SetString(curX, y, b.label, b.fg, cell.DefaultColor(), mod)
		s.addHit(buffer.NewRect(curX, y, bw, 1), b.action, "")
		curX += bw + 1
	}
}

func (s *metricsChartStore) renderEmptyState(buf *buffer.Buffer, area buffer.Rect, colors theme.ColorPalette) {
	recCount, _, bytes := s.ActiveStats()
	if area.Height <= 0 || area.Width <= 0 {
		return
	}
	msg := fmt.Sprintf("No plotted series (%d rec, %s buf)", recCount, formatByteSize(bytes))
	hint := "Space: record ring-buf  Enter: plot curve  v: hide chart"
	if area.Width < 50 {
		hint = "Space:rec  Enter:plot  v:hide"
	}
	if area.Height == 1 {
		buf.SetString(area.X, area.Y, clipRunes(msg+" | "+hint, area.Width), colors.Muted, cell.DefaultColor(), cell.AttrDim)
		return
	}
	midY := area.Y + area.Height/2 - 1
	if midY < area.Y {
		midY = area.Y
	}
	msg = clipRunes(msg, area.Width)
	hint = clipRunes(hint, area.Width)
	msgX := area.X + max(0, (area.Width-len([]rune(msg)))/2)
	hintX := area.X + max(0, (area.Width-len([]rune(hint)))/2)
	style.NewStyle().Foreground(colors.Muted).Draw(buf, buffer.NewRect(msgX, midY, area.Right()-msgX, 1), msg)
	if midY+1 < area.Bottom() {
		style.NewStyle().Foreground(colors.Muted).Dim(true).Draw(buf, buffer.NewRect(hintX, midY+1, area.Right()-hintX, 1), hint)
	}
}

func (s *metricsChartStore) renderPlot(buf *buffer.Buffer, area buffer.Rect, colors theme.ColorPalette, palette []cell.Color) {
	if area.IsEmpty() {
		return
	}

	// Собираем данные всех нанесённых на график метрик.
	s.prepared = s.prepared[:0]
	var globalMin, globalMax float64
	hasGlobal := false

	for _, key := range s.plotted {
		rb := s.series[key]
		if rb == nil {
			continue
		}
		cIdx := rb.colorIdx
		if cIdx < 0 {
			cIdx = 0
		}
		vals, minV, maxV, latest := rb.extractValues(s.rateMode, s.valScratch)
		copied := make([]float64, len(vals))
		copy(copied, vals)
		if len(copied) > 0 {
			if !hasGlobal {
				globalMin, globalMax = minV, maxV
				hasGlobal = true
			} else {
				if minV < globalMin {
					globalMin = minV
				}
				if maxV > globalMax {
					globalMax = maxV
				}
			}
		}
		s.prepared = append(s.prepared, preparedChartSeries{
			key:      key,
			colorIdx: cIdx,
			color:    palette[cIdx%len(palette)],
			vals:     copied,
			minV:     minV,
			maxV:     maxV,
			latest:   latest,
		})
	}

	yAxisW := 0
	if area.Width >= 24 {
		yAxisW = 7
	}
	plotRect := buffer.NewRect(area.X+yAxisW, area.Y, area.Width-yAxisW, area.Height)
	if plotRect.IsEmpty() {
		return
	}

	// Отрисовка шкалы оси Y.
	if yAxisW > 0 {
		topLabel := "100%"
		botLabel := "0%"
		if !s.normalize {
			if hasGlobal {
				topLabel = formatCompactChartVal(globalMax)
				botLabel = formatCompactChartVal(globalMin)
			} else {
				topLabel = "0"
				botLabel = "0"
			}
		}
		labelW := yAxisW - 1
		for row := 0; row < area.Height; row++ {
			y := area.Y + row
			var txt string
			if row == 0 {
				txt = topLabel
			} else if row == area.Height-1 {
				txt = botLabel
			} else if area.Height >= 3 && row == area.Height/2 {
				if s.normalize {
					txt = "50%"
				} else if hasGlobal {
					txt = formatCompactChartVal((globalMin + globalMax) / 2)
				}
			}
			padded := padLeftRunes(clipRunes(txt, labelW), labelW)
			buf.SetString(area.X, y, padded, colors.Muted, cell.DefaultColor(), cell.AttrNone)
			buf.SetRune(area.X+labelW, y, '│', colors.Muted, cell.DefaultColor(), cell.AttrNone)
		}
	}

	totalCells := plotRect.Width * plotRect.Height
	if cap(s.brailleMasks) < totalCells {
		s.brailleMasks = make([]uint8, totalCells)
		s.brailleColors = make([]int8, totalCells)
	} else {
		s.brailleMasks = s.brailleMasks[:totalCells]
		s.brailleColors = s.brailleColors[:totalCells]
		clear(s.brailleMasks)
	}
	for i := range s.brailleColors {
		s.brailleColors[i] = -1
	}

	// Опорная горизонтальная серединная линия (ненавязчивые точки в пустых ячейках).
	subW := plotRect.Width * 2
	subH := plotRect.Height * 4
	if area.Height >= 2 {
		midY := plotRect.Y + plotRect.Height/2
		for cx := 0; cx < plotRect.Width; cx += 4 {
			buf.SetRune(plotRect.X+cx, midY, '·', colors.Muted, cell.DefaultColor(), cell.AttrDim)
		}
	}

	// Рисуем каждую кривую в свой цветовой слот без потери точек при пересечении.
	for i := range s.prepared {
		ps := &s.prepared[i]
		n := len(ps.vals)
		if n == 0 {
			continue
		}
		lo, hi := ps.minV, ps.maxV
		if !s.normalize {
			lo, hi = globalMin, globalMax
		}
		colorSlot := int8(ps.colorIdx % len(palette))

		yForVal := func(v float64) int {
			if hi <= lo {
				return (subH - 1) / 2
			}
			norm := (v - lo) / (hi - lo)
			if norm < 0 {
				norm = 0
			} else if norm > 1 {
				norm = 1
			}
			sy := subH - 1 - int(math.Round(norm*float64(subH-1)))
			if sy < 0 {
				sy = 0
			} else if sy >= subH {
				sy = subH - 1
			}
			return sy
		}

		if n == 1 {
			sy := yForVal(ps.vals[0])
			sx := subW - 1
			s.setSubPixel(plotRect.Width, plotRect.Height, sx, sy, colorSlot)
			if sx > 0 {
				s.setSubPixel(plotRect.Width, plotRect.Height, sx-1, sy, colorSlot)
			}
			continue
		}

		prevX := 0
		prevY := yForVal(ps.vals[0])
		for idx := 1; idx < n; idx++ {
			curX := (idx * (subW - 1)) / (n - 1)
			curY := yForVal(ps.vals[idx])
			s.drawSubLine(plotRect.Width, plotRect.Height, prevX, prevY, curX, curY, colorSlot)
			prevX, prevY = curX, curY
		}
	}

	// Переносим композит точек Braille в буфер экрана с индивидуальными цветами кривых.
	for cy := 0; cy < plotRect.Height; cy++ {
		for cx := 0; cx < plotRect.Width; cx++ {
			cellIdx := cy*plotRect.Width + cx
			mask := s.brailleMasks[cellIdx]
			if mask == 0 {
				continue
			}
			colIdx := int(s.brailleColors[cellIdx])
			fg := colors.Primary
			if colIdx >= 0 && colIdx < len(palette) {
				fg = palette[colIdx]
			}
			buf.SetRune(plotRect.X+cx, plotRect.Y+cy, rune(0x2800)+rune(mask), fg, cell.DefaultColor(), cell.AttrNone)
		}
	}
}

func (s *metricsChartStore) setSubPixel(cellW, cellH, sx, sy int, colorSlot int8) {
	if sx < 0 || sy < 0 || sx >= cellW*2 || sy >= cellH*4 {
		return
	}
	cx := sx >> 1
	cy := sy >> 2
	idx := cy*cellW + cx
	if idx < 0 || idx >= len(s.brailleMasks) {
		return
	}
	s.brailleMasks[idx] |= chartBrailleBits[sy&3][sx&1]
	s.brailleColors[idx] = colorSlot
}

func (s *metricsChartStore) drawSubLine(cellW, cellH, x0, y0, x1, y1 int, colorSlot int8) {
	dx := x1 - x0
	if dx < 0 {
		dx = -dx
	}
	dy := y1 - y0
	if dy < 0 {
		dy = -dy
	}
	sx := -1
	if x0 < x1 {
		sx = 1
	}
	sy := -1
	if y0 < y1 {
		sy = 1
	}
	err := dx - dy
	for {
		s.setSubPixel(cellW, cellH, x0, y0, colorSlot)
		if x0 == x1 && y0 == y1 {
			break
		}
		e2 := 2 * err
		if e2 > -dy {
			err -= dy
			x0 += sx
		}
		if e2 < dx {
			err += dx
			y0 += sy
		}
	}
}

func (s *metricsChartStore) renderLegend(buf *buffer.Buffer, area buffer.Rect, colors theme.ColorPalette, palette []cell.Color) {
	if area.IsEmpty() || len(s.prepared) == 0 {
		return
	}
	for x := area.X; x < area.Right(); x++ {
		buf.SetRune(x, area.Y, ' ', colors.Foreground, cell.DefaultColor(), cell.AttrNone)
	}

	x := area.X
	showBounds := len(s.prepared) == 1 && area.Width >= 34
	for i := range s.prepared {
		if x >= area.Right()-3 {
			break
		}
		ps := &s.prepared[i]
		if i > 0 {
			buf.SetRune(x, area.Y, ' ', colors.Foreground, cell.DefaultColor(), cell.AttrNone)
			x++
		}
		valStr := formatCompactChartVal(ps.latest)
		if s.rateMode {
			valStr += "/s"
		}
		if len(ps.vals) == 0 {
			valStr = "--"
		}
		namePart := shortLegendMetricName(ps.key, area.Width, len(s.prepared))
		chipBody := namePart + ":" + valStr
		if showBounds && len(ps.vals) >= 2 {
			chipBody += fmt.Sprintf(" [%s..%s]", formatCompactChartVal(ps.minV), formatCompactChartVal(ps.maxV))
		}
		avail := area.Right() - x
		if avail < 4 {
			break
		}
		chipStart := x
		buf.SetRune(x, area.Y, '●', ps.color, cell.DefaultColor(), cell.AttrBold)
		x++
		clipped := clipRunes(chipBody, area.Right()-x)
		x = buf.SetString(x, area.Y, clipped, colors.Foreground, cell.DefaultColor(), cell.AttrNone)
		s.addHit(buffer.NewRect(chipStart, area.Y, x-chipStart, 1), "select_metric", ps.key)
	}
}

func shortLegendMetricName(key string, totalW, count int) string {
	maxLen := max(8, (totalW-count*9)/max(1, count))
	runes := []rune(key)
	if len(runes) <= maxLen {
		return key
	}
	if maxLen <= 1 {
		return "…"
	}
	return string(runes[:maxLen-1]) + "…"
}

func buildCurvePalette(colors theme.ColorPalette) []cell.Color {
	candidates := []cell.Color{
		colors.Info,
		colors.Success,
		colors.Warning,
		colors.Danger,
		colors.Accent,
		colors.Primary,
		colors.Secondary,
	}
	for _, h := range chartFallbackHex {
		candidates = append(candidates, cell.ColorHex(h))
	}

	out := make([]cell.Color, 0, maxPlottedChartColors)
	for _, c := range candidates {
		if c.IsDefault() || colorsEqual(c, colors.Background) || colorsEqual(c, colors.Muted) {
			continue
		}
		dup := false
		for _, prev := range out {
			if colorsEqual(c, prev) {
				dup = true
				break
			}
		}
		if dup {
			continue
		}
		out = append(out, c)
		if len(out) == maxPlottedChartColors {
			break
		}
	}
	for len(out) < maxPlottedChartColors {
		out = append(out, cell.ColorHex(chartFallbackHex[len(out)%len(chartFallbackHex)]))
	}
	return out
}

func colorsEqual(a, b cell.Color) bool {
	return a.Type == b.Type && a.Value == b.Value
}

func metricSeriesKey(sample metrics.Sample) string {
	return sample.Name + formatLabels(sample.Labels)
}

func formatCompactChartVal(v float64) string {
	abs := math.Abs(v)
	switch {
	case abs >= 1e9:
		return fmt.Sprintf("%.1fG", v/1e9)
	case abs >= 1e6:
		return fmt.Sprintf("%.1fM", v/1e6)
	case abs >= 1e3:
		return fmt.Sprintf("%.1fK", v/1e3)
	case abs == 0:
		return "0"
	case abs < 1:
		return fmt.Sprintf("%.2f", v)
	case math.Abs(v-math.Round(v)) < 1e-6:
		return fmt.Sprintf("%.0f", v)
	default:
		return fmt.Sprintf("%.1f", v)
	}
}

func formatByteSize(b int) string {
	switch {
	case b <= 0:
		return "0B"
	case b < 1024:
		return fmt.Sprintf("%dB", b)
	case b < 1024*1024:
		return fmt.Sprintf("%.1fK", float64(b)/1024)
	default:
		return fmt.Sprintf("%.1fM", float64(b)/(1024*1024))
	}
}

func clipRunes(s string, maxW int) string {
	if maxW <= 0 || s == "" {
		return ""
	}
	r := []rune(s)
	if len(r) <= maxW {
		return s
	}
	if maxW == 1 {
		return string(r[:1])
	}
	return string(r[:maxW-1]) + "…"
}

func padLeftRunes(s string, width int) string {
	n := len([]rune(s))
	if n >= width {
		return s
	}
	return strings.Repeat(" ", width-n) + s
}
