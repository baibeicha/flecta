package config

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	jsonv2 "encoding/json/v2"
)

// Section — объявление секции конфига.
type Section struct {
	Path    string
	Type    reflect.Type
	Private bool
	File    string
	Line    int
}

// Option — настройка загрузчика.
type Option func(*Loader)

// WithFile добавляет файл конфига (перекрывает авто-дискавери).
func WithFile(path string) Option { return func(l *Loader) { l.files = append(l.files, path) } }

// WithProfile добавляет профиль: config.<profile>.json поверх базового файла.
func WithProfile(names ...string) Option {
	return func(l *Loader) { l.profiles = append(l.profiles, names...) }
}

// Set задаёт программный оверрайд — последний слой конфига.
func Set(path string, v any) Option { return func(l *Loader) { l.overrides[path] = v } }

// Lenient отключает strict-режим.
func Lenient() Option { return func(l *Loader) { l.lenient = true } }

// WithLogger задаёт логгер загрузчика. Load пишет в него итоговый список
// прочитанных файлов конфига (базовый файл и профили): по логу видно, какой
// именно конфиг применился.
func WithLogger(logger *slog.Logger) Option { return func(l *Loader) { l.log = logger } }

// WithDecoder регистрирует декодер формата (json встроен).
func WithDecoder(ext string, d Decoder) Option {
	return func(l *Loader) { l.decoders[strings.TrimPrefix(strings.ToLower(ext), ".")] = d }
}

// Loader — слоистая загрузка и декодирование секций.
type Loader struct {
	files     []string
	profiles  []string
	overrides map[string]any
	lenient   bool
	decoders  map[string]Decoder
	log       *slog.Logger

	sections []Section
	byPath   map[string]Section
	byType   map[reflect.Type]Section

	raw       map[string]any
	effective map[string]any
	values    map[reflect.Type]any
	secrets   map[string]bool
	props     *Props
	res       *resolver
	loaded    bool
}

// Decoder — формат конфига; Decode возвращает generic-дерево.
var (
	decoderMu sync.RWMutex
	decoders  = map[string]Decoder{"json": JSON()}
)

// RegisterDecoder регистрирует формат глобально — для драйверов YAML/TOML,
// подключаемых side-effect импортом.
func RegisterDecoder(ext string, d Decoder) {
	decoderMu.Lock()
	defer decoderMu.Unlock()
	decoders[strings.TrimPrefix(strings.ToLower(ext), ".")] = d
}

// DecoderFor возвращает зарегистрированный декодер по расширению.
func DecoderFor(ext string) (Decoder, bool) {
	decoderMu.RLock()
	defer decoderMu.RUnlock()
	d, ok := decoders[strings.TrimPrefix(strings.ToLower(ext), ".")]
	return d, ok
}

func defaultDecoders() map[string]Decoder {
	decoderMu.RLock()
	defer decoderMu.RUnlock()
	out := make(map[string]Decoder, len(decoders))
	for k, v := range decoders {
		out[k] = v
	}
	return out
}

// New создаёт загрузчик.
func New(opts ...Option) *Loader {
	l := &Loader{
		overrides: map[string]any{},
		decoders:  defaultDecoders(),
		byPath:    map[string]Section{},
		byType:    map[reflect.Type]Section{},
		values:    map[reflect.Type]any{},
		secrets:   map[string]bool{},
	}
	for _, o := range opts {
		o(l)
	}
	return l
}

// Register добавляет секцию; дубли по пути или типу — ошибка.
func (l *Loader) Register(s Section) error {
	if s.Path == "" || s.Type == nil {
		return errors.New("config: section requires path and type")
	}
	if old, ok := l.byPath[s.Path]; ok {
		return fmt.Errorf("config: section %q registered twice (%s:%d and %s:%d)",
			s.Path, old.File, old.Line, s.File, s.Line)
	}
	if old, ok := l.byType[s.Type]; ok {
		return fmt.Errorf("config: type %s bound to two paths (%q and %q)", s.Type, old.Path, s.Path)
	}
	l.sections = append(l.sections, s)
	l.byPath[s.Path] = s
	l.byType[s.Type] = s
	return nil
}

// Load читает файлы, применяет профили и оверрайды, раскрывает плейсхолдеры,
// затем декодирует и валидирует все секции агрегированно.
func (l *Loader) Load(ctx context.Context) error {
	if l.loaded {
		return nil
	}
	_ = ctx

	tree := map[string]any{}
	files, err := l.discover()
	if err != nil {
		return err
	}
	profiles, err := l.profileNames()
	if err != nil {
		return err
	}
	var loaded []string
	for _, f := range files {
		if err := l.loadFile(tree, f); err != nil {
			return err
		}
		loaded = append(loaded, f)
		for _, prof := range profiles {
			pf := profilePath(f, prof)
			if _, statErr := os.Stat(pf); statErr != nil {
				continue
			}
			if err := l.loadFile(tree, pf); err != nil {
				return err
			}
			loaded = append(loaded, pf)
		}
	}
	l.logFiles(loaded, profiles)
	for k, v := range l.overrides {
		setPath(tree, k, v)
	}

	res := newResolver(tree)
	resolved, err := res.resolveTree(tree)
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	tree, _ = resolved.(map[string]any)

	sorted := append([]Section(nil), l.sections...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Path < sorted[j].Path })

	var errs []error
	for _, sec := range sorted {
		v, err := l.decodeSection(sec, tree)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		l.values[sec.Type] = v
	}
	if len(errs) > 0 {
		return &LoadError{Errors: errs}
	}

	l.raw = tree
	eff := cloneTree(tree).(map[string]any)
	for _, sec := range sorted {
		v := l.values[sec.Type]
		sv := reflect.ValueOf(v)
		if sv.Kind() == reflect.Ptr {
			sv = sv.Elem()
		}
		setPath(eff, sec.Path, structToTree(sv, sec.Path, l.secrets))
	}
	l.effective = eff
	l.res = newResolver(eff)
	l.props = &Props{root: eff, res: l.res, secrets: l.secrets}
	l.loaded = true
	return nil
}

// LoadError — агрегированная ошибка загрузки.
type LoadError struct {
	Errors []error
}

func (e *LoadError) Error() string {
	var b strings.Builder
	b.WriteString("config:")
	for _, err := range e.Errors {
		b.WriteString("\n  ")
		b.WriteString(err.Error())
	}
	return b.String()
}

func (e *LoadError) Unwrap() []error { return e.Errors }

func (l *Loader) decodeSection(sec Section, tree map[string]any) (any, error) {
	sub, ok := getPath(tree, sec.Path)
	if !ok || sub == nil {
		sub = map[string]any{}
	}
	m, ok := sub.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s: must be an object, got %T", sec.Path, sub)
	}

	ptr := reflect.New(sec.Type)
	res := newResolver(tree)
	if err := applyDefaults(ptr.Elem(), res); err != nil {
		return nil, fmt.Errorf("%s: %w", sec.Path, err)
	}
	coerced, err := coerce(m, sec.Type)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", sec.Path, err)
	}
	if err := decodeInto(coerced, ptr.Interface(), !l.lenient); err != nil {
		return nil, fmt.Errorf("%s", translateJSONError(err, sec.Path))
	}
	if verrs := validateStruct(ptr.Elem()); len(verrs) > 0 {
		return nil, &SectionError{Path: sec.Path, Errs: verrs}
	}
	return ptr.Interface(), nil
}

// SectionError — ошибки валидации одной секции с полными путями.
type SectionError struct {
	Path string
	Errs []error
}

func (e *SectionError) Error() string {
	var b strings.Builder
	for i, err := range e.Errs {
		if i > 0 {
			b.WriteString("\n  ")
		}
		b.WriteString(e.Path)
		b.WriteString(".")
		b.WriteString(err.Error())
	}
	return b.String()
}

func (e *SectionError) Unwrap() []error { return e.Errs }

// translateJSONError подменяет JSON Pointer на путь конфига.
func translateJSONError(err error, prefix string) string {
	detail := err.Error()
	var se *jsonv2.SemanticError
	if !errors.As(err, &se) {
		return prefix + ": " + detail
	}
	if se.Err != nil {
		detail = se.Err.Error()
	}
	field := strings.TrimPrefix(strings.ReplaceAll(string(se.JSONPointer), "/", "."), ".")
	if name := memberName(detail); name != "" {
		if field == "" {
			field = name
		} else {
			field += "." + name
		}
	}
	if field == "" {
		return prefix + ": " + detail
	}
	return prefix + "." + field + ": " + detail
}

func memberName(msg string) string {
	const marker = `member name "`
	i := strings.Index(msg, marker)
	if i < 0 {
		return ""
	}
	rest := msg[i+len(marker):]
	j := strings.IndexByte(rest, '"')
	if j < 0 {
		return ""
	}
	return rest[:j]
}

func (l *Loader) discover() ([]string, error) {
	if len(l.files) > 0 {
		return l.files, nil
	}
	if p := os.Getenv("FLECTA_CONFIG"); p != "" {
		return []string{p}, nil
	}
	for _, ext := range l.extensions() {
		name := "config." + ext
		if _, err := os.Stat(name); err == nil {
			return []string{name}, nil
		}
	}
	return nil, nil
}

func (l *Loader) extensions() []string {
	exts := make([]string, 0, len(l.decoders))
	for ext := range l.decoders {
		exts = append(exts, ext)
	}
	sort.Strings(exts)
	return exts
}

// profileNameRe — допустимое имя профиля. Профиль подставляется в имя файла
// (stem.<profile>.ext), поэтому '/', '\', '..' и пробелы недопустимы: при
// контроле над FLECTA_PROFILE они превращались бы в чтение произвольного
// файла.
var profileNameRe = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// profileNames возвращает профили из Option или FLECTA_PROFILE. Каждое имя
// проверяется по profileNameRe; невалидное значение — ошибка загрузки, а не
// молчаливое чтение соседнего файла.
func (l *Loader) profileNames() ([]string, error) {
	var raw []string
	if len(l.profiles) > 0 {
		raw = l.profiles
	} else if p := os.Getenv("FLECTA_PROFILE"); p != "" {
		raw = strings.Split(p, ",")
	} else {
		return nil, nil
	}
	out := make([]string, 0, len(raw))
	for _, name := range raw {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if !profileNameRe.MatchString(name) {
			return nil, fmt.Errorf("config: invalid profile %q: use letters, digits, '-' or '_'", name)
		}
		out = append(out, name)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// logFiles пишет итоговый список файлов конфига: какой конфиг применился,
// должно быть видно в логе, а не только в коде приложения.
func (l *Loader) logFiles(files, profiles []string) {
	logger := l.log
	if logger == nil {
		logger = slog.Default()
	}
	if len(files) == 0 && len(profiles) == 0 {
		logger.Warn("config: no config files found, defaults are used")
		return
	}
	logger.Info("config: loaded files", "files", files, "profiles", profiles)
}

func profilePath(base, profile string) string {
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	return stem + "." + strings.TrimSpace(profile) + ext
}

func (l *Loader) loadFile(tree map[string]any, path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(path)), ".")
	dec, ok := l.decoders[ext]
	if !ok {
		return fmt.Errorf("config: no decoder for %q (%s)", ext, path)
	}
	v, err := dec.Decode(data)
	if err != nil {
		return fmt.Errorf("config: %s: %w", path, err)
	}
	m, ok := v.(map[string]any)
	if !ok {
		return fmt.Errorf("config: %s: top-level value must be an object", path)
	}
	mergeTree(tree, m)
	return nil
}

// Value возвращает декодированную секцию по типу.
func (l *Loader) Value(t reflect.Type) (any, bool) {
	v, ok := l.values[t]
	return v, ok
}

// Props возвращает вью на эффективный конфиг.
func (l *Loader) Props() *Props { return l.props }

// ResolveValue раскрывает value-тег в типизированное значение.
func (l *Loader) ResolveValue(expr string, t reflect.Type) (reflect.Value, error) {
	if !l.loaded {
		return reflect.Value{}, errors.New("config: loader is not loaded")
	}
	return l.res.expandValue(expr, t)
}

// WriteExample пишет шаблон конфига с дефолтами и без секретов.
func (l *Loader) WriteExample(w io.Writer) error {
	tree := map[string]any{}
	secrets := map[string]bool{}
	res := newResolver(tree)
	for _, sec := range l.sections {
		ptr := reflect.New(sec.Type)
		if err := applyDefaults(ptr.Elem(), res); err != nil {
			return fmt.Errorf("config: %s: %w", sec.Path, err)
		}
		setPath(tree, sec.Path, structToTree(ptr.Elem(), sec.Path, secrets))
	}
	return writeTree(w, tree, secrets, false)
}

// Dump пишет эффективный конфиг с маскировкой секретов. Кроме значений типа
// Secret маскируются поля по имени ключа (dsn, url, uri, password, secret,
// token, api_key, authorization, cookie), а в headers — значения
// учётных заголовков.
func (l *Loader) Dump(w io.Writer) error {
	return writeTree(w, l.effective, l.secrets, true)
}

func structToTree(v reflect.Value, prefix string, secrets map[string]bool) map[string]any {
	m := map[string]any{}
	t := v.Type()
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		name := jsonFieldName(f)
		if name == "-" {
			continue
		}
		fv := v.Field(i)
		path := prefix + "." + name
		switch {
		case fv.Type() == secretType:
			secrets[path] = true
			m[name] = string(fv.Interface().(Secret))
		case fv.Kind() == reflect.Ptr:
			if fv.IsNil() {
				continue
			}
			if fv.Elem().Kind() == reflect.Struct && !isOpaque(fv.Elem().Type()) {
				m[name] = structToTree(fv.Elem(), path, secrets)
			} else {
				m[name] = jsonFriendly(fv.Elem())
			}
		case fv.Kind() == reflect.Struct && !isOpaque(fv.Type()):
			m[name] = structToTree(fv, path, secrets)
		default:
			m[name] = jsonFriendly(fv)
		}
	}
	return m
}

// jsonFriendly приводит значения к JSON-представимому виду.
func jsonFriendly(v reflect.Value) any {
	switch v.Type() {
	case durationType:
		return v.Interface().(time.Duration).String()
	case timeType:
		return v.Interface().(time.Time).Format(time.RFC3339)
	case urlType:
		u := v.Interface().(url.URL)
		return u.String()
	case addrType:
		return v.Interface().(netip.Addr).String()
	}
	return v.Interface()
}

// writeTree сериализует дерево в текст, маскируя секреты. heuristic включает
// маскировку по имени ключа (Dump); WriteExample её не использует, чтобы
// шаблон конфига оставался читаемым.
func writeTree(w io.Writer, tree map[string]any, secrets map[string]bool, heuristic bool) error {
	var b strings.Builder
	writeAny(&b, tree, "", 0, secrets, heuristic)
	b.WriteString("\n")
	_, err := io.WriteString(w, b.String())
	return err
}

// writeAny пишет значение по пути path. Маска применяется, если путь помечен
// секретным при разборе структуры (secrets) или — при heuristic — если имя
// ключа выглядит секретным: dsn/url/uri маскируются целиком, headers —
// по именам заголовков.
func writeAny(b *strings.Builder, v any, path string, depth int, secrets map[string]bool, heuristic bool) {
	ind := strings.Repeat("  ", depth)
	key := pathKey(path)
	masked := secrets[path] || (heuristic && dumpSecretKey(key))
	isHeaders := heuristic && headersKey(key)
	switch x := v.(type) {
	case map[string]any:
		if isHeaders {
			writeHeaderMap(b, x, path, depth, secrets, heuristic)
			return
		}
		if masked {
			b.WriteString(`"[REDACTED]"`)
			return
		}
		b.WriteString("{\n")
		keys := sortedKeys(x)
		for i, k := range keys {
			b.WriteString(ind + "  ")
			b.WriteString(strconv.Quote(k))
			b.WriteString(": ")
			writeAny(b, x[k], joinPath(path, k), depth+1, secrets, heuristic)
			if i < len(keys)-1 {
				b.WriteString(",")
			}
			b.WriteString("\n")
		}
		b.WriteString(ind + "}")
	case map[string]string:
		if isHeaders {
			writeHeaderStrings(b, x, path, depth, secrets, heuristic)
			return
		}
		if masked {
			b.WriteString(`"[REDACTED]"`)
			return
		}
		writeJSONValue(b, x)
	case []any:
		if masked {
			b.WriteString(`"[REDACTED]"`)
			return
		}
		b.WriteString("[\n")
		for i, vv := range x {
			b.WriteString(ind + "  ")
			writeAny(b, vv, path, depth+1, secrets, heuristic)
			if i < len(x)-1 {
				b.WriteString(",")
			}
			b.WriteString("\n")
		}
		b.WriteString(ind + "]")
	default:
		if masked {
			b.WriteString(`"[REDACTED]"`)
			return
		}
		writeJSONValue(b, x)
	}
}

// writeHeaderMap пишет headers, маскируя значения учётных заголовков
// (Authorization, Cookie, X-Api-Key и т.п.); остальные заголовки остаются.
func writeHeaderMap(b *strings.Builder, headers map[string]any, path string, depth int, secrets map[string]bool, heuristic bool) {
	b.WriteString("{\n")
	ind := strings.Repeat("  ", depth)
	keys := sortedKeys(headers)
	for i, k := range keys {
		b.WriteString(ind + "  ")
		b.WriteString(strconv.Quote(k))
		b.WriteString(": ")
		if secretHeader(k) {
			b.WriteString(`"[REDACTED]"`)
		} else {
			writeAny(b, headers[k], joinPath(path, k), depth+1, secrets, heuristic)
		}
		if i < len(keys)-1 {
			b.WriteString(",")
		}
		b.WriteString("\n")
	}
	b.WriteString(ind + "}")
}

// writeHeaderStrings — вариант writeHeaderMap для map[string]string.
func writeHeaderStrings(b *strings.Builder, headers map[string]string, path string, depth int, secrets map[string]bool, heuristic bool) {
	b.WriteString("{\n")
	ind := strings.Repeat("  ", depth)
	keys := sortedStringKeys(headers)
	for i, k := range keys {
		b.WriteString(ind + "  ")
		b.WriteString(strconv.Quote(k))
		b.WriteString(": ")
		if secretHeader(k) {
			b.WriteString(`"[REDACTED]"`)
		} else {
			writeAny(b, headers[k], joinPath(path, k), depth+1, secrets, heuristic)
		}
		if i < len(keys)-1 {
			b.WriteString(",")
		}
		b.WriteString("\n")
	}
	b.WriteString(ind + "}")
}

// writeJSONValue пишет значение через jsonv2 (или null при ошибке).
func writeJSONValue(b *strings.Builder, v any) {
	enc, err := jsonv2.Marshal(v)
	if err != nil {
		b.WriteString("null")
		return
	}
	b.WriteString(string(enc))
}

// pathKey возвращает последний сегмент пути конфига.
func pathKey(path string) string {
	if i := strings.LastIndexByte(path, '.'); i >= 0 {
		return path[i+1:]
	}
	return path
}

// sortedStringKeys сортирует ключи map[string]string.
func sortedStringKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func joinPath(prefix, key string) string {
	if prefix == "" {
		return key
	}
	return prefix + "." + key
}
