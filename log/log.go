// Package log — цвета, шаблон вывода и уровни по модулям поверх log/slog.
//
// Пакет не тянет внешних зависимостей: цветной текст, ротация файлов и
// шаблонизация реализованы локально.
package log

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// LogSection — секция конфига flecta.log.
type LogSection struct {
	Level      string            `json:"level" default:"info" validate:"oneof=debug info warn error"`
	Format     string            `json:"format" default:"text" validate:"oneof=text json"`
	TimeFormat string            `json:"time_format" default:"15:04:05.000"`
	Template   string            `json:"template"`
	Color      *bool             `json:"color"`
	Source     bool              `json:"source" default:"false"`
	Stdout     bool              `json:"stdout" default:"true"`
	Modules    map[string]string `json:"modules"`
	File       *FileSection      `json:"file"`
}

// FileSection — файловый вывод с ротацией.
//
// Файл лога создаётся с правами 0600, каталог — 0700, gzip-бэкапы — 0600:
// логи содержат токены и PII, поэтому не должны быть доступны другим
// локальным пользователям. Уже существующий файл с более широкими правами
// подтягивается к 0600 при открытии.
type FileSection struct {
	Path       string `json:"path"`
	MaxSizeMB  int    `json:"max_size_mb" default:"100"`
	MaxBackups int    `json:"max_backups" default:"5"`
	Compress   bool   `json:"compress" default:"true"`
}

// Default возвращает конфигурацию по умолчанию.
func Default() LogSection {
	return LogSection{
		Level:      "info",
		Format:     "text",
		TimeFormat: "15:04:05.000",
		Template:   DefaultTemplate,
		Stdout:     true,
	}
}

// DefaultTemplate — шаблон вывода по умолчанию.
const DefaultTemplate = "{time} {level} {module}{msg}{attrs}"

var (
	// requestIDKey — ключ контекста для request_id.
	requestIDKey = struct{}{}
)

// WithID кладёт идентификатор запроса в контекст.
func WithID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, requestIDKey, id)
}

// ID достаёт идентификатор запроса из контекста.
func ID(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	id, _ := ctx.Value(requestIDKey).(string)
	return id
}

// Module возвращает логгер с атрибутом module — по нему работают уровни.
func Module(l *slog.Logger, name string) *slog.Logger {
	if l == nil {
		l = slog.Default()
	}
	return l.With(slog.String("module", name))
}

// New собирает логгер из конфигурации и выставляет его глобальным.
func New(cfg LogSection) (*slog.Logger, io.Closer, error) {
	level, mods, err := configLevels(cfg)
	if err != nil {
		return nil, nil, err
	}

	w, closers, err := openWriters(cfg)
	if err != nil {
		return nil, nil, err
	}
	l, err := newLogger(w, cfg, level, mods)
	if err != nil {
		return nil, closeAll(closers), err
	}
	slog.SetDefault(l)
	return l, closeAll(closers), nil
}

// NewWithWriter собирает логгер с явным writer (тесты, встраивание).
func NewWithWriter(w io.Writer, cfg LogSection) (*slog.Logger, error) {
	level, mods, err := configLevels(cfg)
	if err != nil {
		return nil, err
	}
	return newLogger(w, cfg, level, mods)
}

func openWriters(cfg LogSection) (io.Writer, []io.Closer, error) {
	var (
		closers []io.Closer
		writers []io.Writer
	)
	if cfg.Stdout {
		writers = append(writers, os.Stdout)
	}
	if cfg.File != nil && cfg.File.Path != "" {
		rot, err := newRotator(cfg.File.Path, cfg.File.MaxSizeMB, cfg.File.MaxBackups, cfg.File.Compress)
		if err != nil {
			return nil, nil, err
		}
		closers = append(closers, rot)
		writers = append(writers, rot)
	}
	if len(writers) == 0 {
		writers = append(writers, io.Discard)
	}
	return io.MultiWriter(writers...), closers, nil
}

func configLevels(cfg LogSection) (slog.Level, map[string]slog.Level, error) {
	level, err := parseLevel(cfg.Level)
	if err != nil {
		return 0, nil, err
	}
	mods := make(map[string]slog.Level, len(cfg.Modules))
	for name, raw := range cfg.Modules {
		lv, err := parseLevel(raw)
		if err != nil {
			return 0, nil, fmt.Errorf("log.%s: %w", name, err)
		}
		mods[name] = lv
	}
	return level, mods, nil
}

func newLogger(w io.Writer, cfg LogSection, level slog.Level, mods map[string]slog.Level) (*slog.Logger, error) {
	if w == nil {
		w = io.Discard
	}
	if cfg.Format == "json" {
		h := slog.NewJSONHandler(w, &slog.HandlerOptions{Level: slog.LevelDebug, AddSource: cfg.Source})
		// Секретные значения редактируются по имени ключа и в JSON.
		fh := &filterHandler{next: &redactHandler{next: h}, level: level, mods: mods, min: minLevel(level, mods)}
		return slog.New(&ctxHandler{next: fh}), nil
	}
	h, err := NewHandler(w, cfg, level, mods)
	if err != nil {
		return nil, err
	}
	return slog.New(&ctxHandler{next: h}), nil
}

// NewHandler создаёт текстовый handler.
func NewHandler(w io.Writer, cfg LogSection, level slog.Level, mods map[string]slog.Level) (*Handler, error) {
	if w == nil {
		w = io.Discard
	}
	if cfg.TimeFormat == "" {
		cfg.TimeFormat = Default().TimeFormat
	}
	tmpl := cfg.Template
	if tmpl == "" {
		tmpl = DefaultTemplate
	}
	segs := parseTemplate(tmpl)
	color := autoColor(cfg.Color, cfg.Stdout)

	return &Handler{
		mu:         &sync.Mutex{},
		w:          w,
		tmpl:       segs,
		timeFormat: cfg.TimeFormat,
		color:      color,
		source:     cfg.Source,
		level:      level,
		mods:       mods,
		min:        minLevel(level, mods),
	}, nil
}

func closeAll(cs []io.Closer) io.Closer {
	if len(cs) == 0 {
		return nil
	}
	return closerFunc(func() error {
		var err error
		for _, c := range cs {
			if e := c.Close(); e != nil && err == nil {
				err = e
			}
		}
		return err
	})
}

type closerFunc func() error

func (f closerFunc) Close() error { return f() }

func parseLevel(s string) (slog.Level, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "info":
		return slog.LevelInfo, nil
	case "debug", "dbg":
		return slog.LevelDebug, nil
	case "warn", "warning", "wrn":
		return slog.LevelWarn, nil
	case "error", "err":
		return slog.LevelError, nil
	}
	return 0, fmt.Errorf("unknown level %q", s)
}

func minLevel(def slog.Level, mods map[string]slog.Level) slog.Level {
	min := def
	for _, l := range mods {
		if l < min {
			min = l
		}
	}
	return min
}

func autoColor(explicit *bool, stdout bool) bool {
	if explicit != nil {
		return *explicit
	}
	if !stdout || os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb" {
		return false
	}
	fi, err := os.Stdout.Stat()
	if err != nil {
		return false
	}
	return fi.Mode()&os.ModeCharDevice != 0
}

// ─── шаблон ────────────────────────────────────────────────────────────────

type tokenKind int

const (
	tokLit tokenKind = iota
	tokTime
	tokLevel
	tokModule
	tokMsg
	tokAttrs
	tokSource
	tokID
)

type segment struct {
	kind tokenKind
	lit  string
}

var tokenNames = map[string]tokenKind{
	"time":   tokTime,
	"level":  tokLevel,
	"module": tokModule,
	"msg":    tokMsg,
	"attrs":  tokAttrs,
	"source": tokSource,
	"id":     tokID,
}

func parseTemplate(s string) []segment {
	var (
		segs []segment
		lit  strings.Builder
	)
	flush := func() {
		if lit.Len() > 0 {
			segs = append(segs, segment{kind: tokLit, lit: lit.String()})
			lit.Reset()
		}
	}
	for i := 0; i < len(s); i++ {
		if s[i] != '{' {
			lit.WriteByte(s[i])
			continue
		}
		if i+1 < len(s) && s[i+1] == '{' {
			lit.WriteByte('{')
			i++
			continue
		}
		end := strings.IndexByte(s[i:], '}')
		if end < 0 {
			lit.WriteByte(s[i])
			continue
		}
		name := strings.TrimSpace(s[i+1 : i+end])
		kind, ok := tokenNames[name]
		if !ok {
			lit.WriteString(s[i : i+end+1])
			i += end
			continue
		}
		flush()
		segs = append(segs, segment{kind: kind})
		i += end
	}
	flush()
	return segs
}

// ─── handler ───────────────────────────────────────────────────────────────

// Handler — текстовый slog.Handler с шаблоном, цветами и уровнями по модулям.
type Handler struct {
	mu   *sync.Mutex
	w    io.Writer
	tmpl []segment

	timeFormat string
	color      bool
	source     bool

	level slog.Level
	mods  map[string]slog.Level
	min   slog.Level

	attrs  []slog.Attr
	groups []string
}

// Enabled реализует slog.Handler.
func (h *Handler) Enabled(_ context.Context, l slog.Level) bool {
	return l >= h.min
}

// Handle реализует slog.Handler.
func (h *Handler) Handle(ctx context.Context, r slog.Record) error {
	module := moduleFrom(h.attrs, r)
	if r.Level < h.levelFor(module) {
		return nil
	}

	attrs := make([]slog.Attr, 0, len(h.attrs)+r.NumAttrs()+1)
	attrs = append(attrs, h.attrs...)
	r.Attrs(func(a slog.Attr) bool {
		attrs = append(attrs, a)
		return true
	})
	if id := ID(ctx); id != "" {
		attrs = append(attrs, slog.String("request_id", id))
	}

	var buf bytes.Buffer
	for _, seg := range h.tmpl {
		switch seg.kind {
		case tokLit:
			buf.WriteString(seg.lit)
		case tokTime:
			buf.WriteString(h.dim(r.Time.Format(h.timeFormat)))
		case tokLevel:
			buf.WriteString(h.levelText(r.Level))
		case tokModule:
			if module != "" {
				buf.WriteString(h.moduleText(module))
			}
		case tokMsg:
			buf.WriteString(r.Message)
		case tokAttrs:
			h.writeAttrs(&buf, attrs)
		case tokSource:
			if file, line, ok := sourceOf(r); ok {
				buf.WriteString(h.dim(" " + file + ":" + strconv.Itoa(line)))
			}
		case tokID:
			if id := ID(ctx); id != "" {
				buf.WriteString(id)
			}
		}
	}
	buf.WriteByte('\n')

	h.mu.Lock()
	defer h.mu.Unlock()
	_, err := h.w.Write(buf.Bytes())
	return err
}

// WithAttrs реализует slog.Handler.
func (h *Handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if len(attrs) == 0 {
		return h
	}
	c := *h
	c.attrs = append(append([]slog.Attr(nil), h.attrs...), attrs...)
	return &c
}

// WithGroup реализует slog.Handler.
func (h *Handler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	c := *h
	c.groups = append(append([]string(nil), h.groups...), name)
	return &c
}

func (h *Handler) levelFor(module string) slog.Level {
	if l, ok := h.mods[module]; ok {
		return l
	}
	return h.level
}

func (h *Handler) writeAttrs(buf *bytes.Buffer, attrs []slog.Attr) {
	for _, a := range attrs {
		if a.Key == "module" {
			continue
		}
		buf.WriteByte(' ')
		buf.WriteString(h.dim(h.attrKey(a.Key)))
		buf.WriteByte('=')
		buf.WriteString(redactTextAttr(a.Key, a.Value))
	}
}

func (h *Handler) attrKey(key string) string {
	if len(h.groups) == 0 {
		return key
	}
	return strings.Join(append(append([]string(nil), h.groups...), key), ".")
}

func (h *Handler) levelText(l slog.Level) string {
	var (
		text string
		code int
	)
	switch {
	case l < slog.LevelInfo:
		text, code = "DEBUG", 90
	case l < slog.LevelWarn:
		text, code = "INFO", 36
	case l < slog.LevelError:
		text, code = "WARN", 33
	default:
		text, code = "ERROR", 31
	}
	return h.paint(code, fmt.Sprintf("%-5s", text))
}

func (h *Handler) moduleText(module string) string {
	if h.color {
		return "\x1b[35m" + module + "\x1b[0m" + ": "
	}
	return module + ": "
}

func (h *Handler) dim(s string) string {
	if !h.color || s == "" {
		return s
	}
	return "\x1b[2m" + s + "\x1b[0m"
}

func (h *Handler) paint(code int, s string) string {
	if !h.color {
		return s
	}
	return "\x1b[" + strconv.Itoa(code) + "m" + s + "\x1b[0m"
}

func formatValue(v slog.Value) string {
	v = v.Resolve()
	switch v.Kind() {
	case slog.KindString:
		return v.String()
	case slog.KindInt64:
		return strconv.FormatInt(v.Int64(), 10)
	case slog.KindUint64:
		return strconv.FormatUint(v.Uint64(), 10)
	case slog.KindFloat64:
		return strconv.FormatFloat(v.Float64(), 'g', -1, 64)
	case slog.KindBool:
		return strconv.FormatBool(v.Bool())
	case slog.KindDuration:
		return v.Duration().String()
	case slog.KindTime:
		return v.Time().Format(time.RFC3339)
	case slog.KindGroup:
		parts := make([]string, 0, len(v.Group()))
		for _, a := range v.Group() {
			parts = append(parts, a.Key+"="+redactTextAttr(a.Key, a.Value))
		}
		return strings.Join(parts, ",")
	}
	return fmt.Sprint(v.Any())
}

func moduleFrom(attrs []slog.Attr, r slog.Record) string {
	for _, a := range attrs {
		if a.Key == "module" && a.Value.Kind() == slog.KindString {
			return a.Value.String()
		}
	}
	return moduleOf(r)
}

func moduleOf(r slog.Record) string {
	var module string
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "module" && a.Value.Kind() == slog.KindString {
			module = a.Value.String()
			return false
		}
		return true
	})
	if module != "" {
		return module
	}
	if fn := runtime.FuncForPC(r.PC); fn != nil {
		name := fn.Name()
		if i := strings.LastIndex(name, "/"); i >= 0 {
			name = name[i+1:]
		}
		if i := strings.IndexByte(name, '.'); i > 0 {
			return name[:i]
		}
	}
	return ""
}

func sourceOf(r slog.Record) (string, int, bool) {
	fn := runtime.FuncForPC(r.PC)
	if fn == nil {
		return "", 0, false
	}
	file, line := fn.FileLine(r.PC)
	if i := strings.LastIndexAny(file, `/\`); i >= 0 {
		file = file[i+1:]
	}
	return file, line, true
}

// ─── обёртки для JSON и фильтрации ─────────────────────────────────────────

type filterHandler struct {
	next   slog.Handler
	level  slog.Level
	mods   map[string]slog.Level
	min    slog.Level
	module string
}

func (f *filterHandler) Enabled(_ context.Context, l slog.Level) bool { return l >= f.min }

func (f *filterHandler) Handle(ctx context.Context, r slog.Record) error {
	module := f.module
	if module == "" {
		module = moduleOf(r)
	}
	if l, ok := f.mods[module]; ok {
		if r.Level < l {
			return nil
		}
	} else if r.Level < f.level {
		return nil
	}
	return f.next.Handle(ctx, r)
}

func (f *filterHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	next := *f
	next.next = f.next.WithAttrs(attrs)
	for _, a := range attrs {
		if a.Key == "module" && a.Value.Kind() == slog.KindString {
			next.module = a.Value.String()
		}
	}
	return &next
}

func (f *filterHandler) WithGroup(name string) slog.Handler {
	next := *f
	next.next = f.next.WithGroup(name)
	return &next
}

type ctxHandler struct {
	next slog.Handler
}

func (c *ctxHandler) Enabled(ctx context.Context, l slog.Level) bool {
	return c.next.Enabled(ctx, l)
}

func (c *ctxHandler) Handle(ctx context.Context, r slog.Record) error {
	if id := ID(ctx); id != "" {
		r.AddAttrs(slog.String("request_id", id))
	}
	return c.next.Handle(ctx, r)
}

func (c *ctxHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &ctxHandler{next: c.next.WithAttrs(attrs)}
}

func (c *ctxHandler) WithGroup(name string) slog.Handler {
	return &ctxHandler{next: c.next.WithGroup(name)}
}
