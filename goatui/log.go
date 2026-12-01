package goatui

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// LogRecord — одна запись лога в кольцевом буфере для инспектора GoatUI.
type LogRecord struct {
	Seq     uint64
	Time    time.Time
	Level   slog.Level
	Module  string
	Message string
	Attrs   []slog.Attr
}

// Format форматирует запись в компактную строку для отображения в TUI.
func (r LogRecord) Format() string {
	var b strings.Builder
	ts := r.Time
	if ts.IsZero() {
		ts = time.Now()
	}
	b.WriteString(ts.Format("15:04:05.000"))
	b.WriteByte(' ')
	b.WriteString(shortLevel(r.Level))
	if r.Module != "" {
		b.WriteString(" [")
		b.WriteString(r.Module)
		b.WriteByte(']')
	}
	if r.Message != "" {
		b.WriteByte(' ')
		b.WriteString(r.Message)
	}
	for _, a := range r.Attrs {
		if a.Key == "" {
			continue
		}
		b.WriteByte(' ')
		b.WriteString(a.Key)
		b.WriteByte('=')
		b.WriteString(a.Value.String())
	}
	return b.String()
}

func shortLevel(l slog.Level) string {
	switch {
	case l < slog.LevelInfo:
		return "DBG"
	case l < slog.LevelWarn:
		return "INF"
	case l < slog.LevelError:
		return "WRN"
	default:
		return "ERR"
	}
}

// LogAppendedMsg отправляется в GoatUI при поступлении новых записей в LogBuffer.
type LogAppendedMsg struct {
	Seq uint64
}

// LogBuffer — потокобезопасный кольцевой буфер записей slog.
//
// Реализует slog.Handler (через обёртку без копирования мьютекса в WithAttrs/
// WithGroup), не блокирует вызывающие горутины и подавляет вывод предыдущего
// stdout-хендлера, пока терминал занят программой GoatUI.
type LogBuffer struct {
	mu       sync.RWMutex
	records  []LogRecord
	head     int
	count    int
	capacity int
	seq      uint64
	minLevel atomic.Int64
	suppress atomic.Bool
	onAppend func(seq uint64)
}

// NewLogBuffer создаёт кольцевой буфер с заданной ёмкостью.
func NewLogBuffer(capacity int) *LogBuffer {
	if capacity <= 0 {
		capacity = DefaultLogCapacity
	}
	b := &LogBuffer{
		records:  make([]LogRecord, capacity),
		capacity: capacity,
	}
	b.minLevel.Store(int64(slog.LevelDebug))
	return b
}

func newLogBufferFromSection(cfg *Section) *LogBuffer {
	s := normalizeSection(cfg)
	return NewLogBuffer(s.LogCapacity)
}

// SetMinLevel задаёт минимальный уровень, принимаемый буфером.
func (b *LogBuffer) SetMinLevel(level slog.Level) {
	if b == nil {
		return
	}
	b.minLevel.Store(int64(level))
}

// SetCapacity изменяет ёмкость кольцевого буфера, сохраняя последние записи.
func (b *LogBuffer) SetCapacity(capacity int) {
	if b == nil || capacity <= 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if capacity == b.capacity {
		return
	}
	keep := min(b.count, capacity)
	next := make([]LogRecord, capacity)
	start := b.count - keep
	for i := 0; i < keep; i++ {
		next[i] = b.records[(b.head+start+i)%b.capacity]
	}
	b.records = next
	b.capacity = capacity
	b.head = 0
	b.count = keep
}

// SetOutputSuppressed управляет подавлением вывода во внешний stdout-хендлер,
// когда LogBuffer работает в паре с декоратором логгера.
func (b *LogBuffer) SetOutputSuppressed(v bool) {
	if b == nil {
		return
	}
	b.suppress.Store(v)
}

// IsOutputSuppressed сообщает, подавляется ли внешний вывод в stdout.
func (b *LogBuffer) IsOutputSuppressed() bool {
	if b == nil {
		return false
	}
	return b.suppress.Load()
}

// SetOnAppend задаёт лёгкий неблокирующий callback при добавлении записи.
func (b *LogBuffer) SetOnAppend(fn func(seq uint64)) {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.onAppend = fn
	b.mu.Unlock()
}

// Record добавляет запись в кольцевой буфер и возвращает её монотонный номер.
func (b *LogBuffer) Record(rec LogRecord) uint64 {
	if b == nil {
		return 0
	}
	if rec.Time.IsZero() {
		rec.Time = time.Now()
	}

	b.mu.Lock()
	b.seq++
	rec.Seq = b.seq
	if len(rec.Attrs) > 0 {
		rec.Attrs = append([]slog.Attr(nil), rec.Attrs...)
	}
	idx := (b.head + b.count) % b.capacity
	if b.count < b.capacity {
		b.records[idx] = rec
		b.count++
	} else {
		b.records[b.head] = rec
		b.head = (b.head + 1) % b.capacity
	}
	fn := b.onAppend
	seq := b.seq
	b.mu.Unlock()

	if fn != nil {
		fn(seq)
	}
	return seq
}

// Seq возвращает порядковый номер последней добавленной записи.
func (b *LogBuffer) Seq() uint64 {
	if b == nil {
		return 0
	}
	b.mu.RLock()
	seq := b.seq
	b.mu.RUnlock()
	return seq
}

// Len возвращает текущее число записей в буфере.
func (b *LogBuffer) Len() int {
	if b == nil {
		return 0
	}
	b.mu.RLock()
	n := b.count
	b.mu.RUnlock()
	return n
}

// Snapshot возвращает копию всех записей в хронологическом порядке (от старых к новым).
func (b *LogBuffer) Snapshot() []LogRecord {
	if b == nil {
		return nil
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.count == 0 {
		return nil
	}
	out := make([]LogRecord, b.count)
	for i := 0; i < b.count; i++ {
		out[i] = b.records[(b.head+i)%b.capacity]
	}
	return out
}

// Clear очищает буфер.
func (b *LogBuffer) Clear() {
	if b == nil {
		return
	}
	b.mu.Lock()
	clear(b.records)
	b.head = 0
	b.count = 0
	b.seq++
	fn := b.onAppend
	seq := b.seq
	b.mu.Unlock()

	if fn != nil {
		fn(seq)
	}
}

// Handler возвращает slog.Handler, записывающий логи в буфер.
func (b *LogBuffer) Handler() slog.Handler {
	return &bufferHandler{buf: b}
}

// Enabled реализует slog.Handler.
func (b *LogBuffer) Enabled(ctx context.Context, level slog.Level) bool {
	return b.Handler().Enabled(ctx, level)
}

// Handle реализует slog.Handler.
func (b *LogBuffer) Handle(ctx context.Context, r slog.Record) error {
	return b.Handler().Handle(ctx, r)
}

// WithAttrs реализует slog.Handler.
func (b *LogBuffer) WithAttrs(attrs []slog.Attr) slog.Handler {
	return b.Handler().WithAttrs(attrs)
}

// WithGroup реализует slog.Handler.
func (b *LogBuffer) WithGroup(name string) slog.Handler {
	return b.Handler().WithGroup(name)
}

type bufferHandler struct {
	buf    *LogBuffer
	module string
	group  string
	attrs  []slog.Attr
}

func (h *bufferHandler) Enabled(_ context.Context, level slog.Level) bool {
	if h.buf == nil {
		return false
	}
	return level >= slog.Level(h.buf.minLevel.Load())
}

func (h *bufferHandler) Handle(_ context.Context, r slog.Record) error {
	if h.buf == nil {
		return nil
	}
	mod := h.module
	attrs := make([]slog.Attr, 0, len(h.attrs)+r.NumAttrs())
	attrs = append(attrs, h.attrs...)
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "" && a.Value.Kind() != slog.KindGroup {
			return true
		}
		if a.Key == "module" && mod == "" && h.group == "" {
			mod = a.Value.String()
			return true
		}
		if h.group != "" {
			a.Key = h.group + "." + a.Key
		}
		attrs = append(attrs, flattenAttr(a)...)
		return true
	})

	h.buf.Record(LogRecord{
		Time:    r.Time,
		Level:   r.Level,
		Module:  mod,
		Message: r.Message,
		Attrs:   attrs,
	})
	return nil
}

func (h *bufferHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if len(attrs) == 0 {
		return h
	}
	next := &bufferHandler{
		buf:    h.buf,
		module: h.module,
		group:  h.group,
		attrs:  append([]slog.Attr(nil), h.attrs...),
	}
	for _, a := range attrs {
		if a.Key == "module" && next.module == "" && h.group == "" {
			next.module = a.Value.String()
			continue
		}
		if h.group != "" && a.Key != "" {
			a.Key = h.group + "." + a.Key
		}
		next.attrs = append(next.attrs, flattenAttr(a)...)
	}
	return next
}

func (h *bufferHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	g := name
	if h.group != "" {
		g = h.group + "." + name
	}
	return &bufferHandler{
		buf:    h.buf,
		module: h.module,
		group:  g,
		attrs:  append([]slog.Attr(nil), h.attrs...),
	}
}

func flattenAttr(a slog.Attr) []slog.Attr {
	a.Value = a.Value.Resolve()
	if a.Value.Kind() != slog.KindGroup {
		return []slog.Attr{a}
	}
	group := a.Value.Group()
	out := make([]slog.Attr, 0, len(group))
	for _, sub := range group {
		if a.Key != "" && sub.Key != "" {
			sub.Key = a.Key + "." + sub.Key
		}
		out = append(out, flattenAttr(sub)...)
	}
	return out
}

// teeHandler перенаправляет записи одновременно в LogBuffer и в исходный
// slog.Handler (когда терминальный UI не подавляет вывод в stdout).
type teeHandler struct {
	buf  *LogBuffer
	own  slog.Handler
	next slog.Handler
}

func wrapLogger(prev *slog.Logger, buf *LogBuffer) *slog.Logger {
	var next slog.Handler
	if prev != nil {
		next = prev.Handler()
	}
	return slog.New(&teeHandler{
		buf:  buf,
		own:  buf.Handler(),
		next: next,
	})
}

func (h *teeHandler) Enabled(ctx context.Context, level slog.Level) bool {
	if h.next != nil {
		return h.next.Enabled(ctx, level)
	}
	return h.own.Enabled(ctx, level)
}

func (h *teeHandler) Handle(ctx context.Context, r slog.Record) error {
	_ = h.own.Handle(ctx, r)
	if h.next != nil && !h.buf.IsOutputSuppressed() && h.next.Enabled(ctx, r.Level) {
		return h.next.Handle(ctx, r)
	}
	return nil
}

func (h *teeHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	var next slog.Handler
	if h.next != nil {
		next = h.next.WithAttrs(attrs)
	}
	return &teeHandler{
		buf:  h.buf,
		own:  h.own.WithAttrs(attrs),
		next: next,
	}
}

func (h *teeHandler) WithGroup(name string) slog.Handler {
	var next slog.Handler
	if h.next != nil {
		next = h.next.WithGroup(name)
	}
	return &teeHandler{
		buf:  h.buf,
		own:  h.own.WithGroup(name),
		next: next,
	}
}

// Unwrap возвращает нижележащий slog.Handler (для обхода цепочки декораторов).
func (h *teeHandler) Unwrap() slog.Handler { return h.next }

func bufferFromLogger(l *slog.Logger) *LogBuffer {
	if l == nil {
		return nil
	}
	type unwrapper interface {
		Unwrap() slog.Handler
	}
	for h := l.Handler(); h != nil; {
		if th, ok := h.(*teeHandler); ok {
			return th.buf
		}
		u, ok := h.(unwrapper)
		if !ok {
			break
		}
		h = u.Unwrap()
	}
	return nil
}

func formatMetricValue(v float64) string {
	if v == float64(int64(v)) {
		return strconv.FormatInt(int64(v), 10)
	}
	return fmt.Sprintf("%.2f", v)
}
