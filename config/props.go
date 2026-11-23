package config

import (
	"fmt"
	"io"
	"reflect"
	"sort"
	"strings"
)

// Props — доступ к эффективному конфигу по путям flecta.<модуль>...
//
// Всегда доступна как встроенный компонент: регистрировать не нужно.
type Props struct {
	root    map[string]any
	res     *resolver
	secrets map[string]bool
	prefix  string
}

// NewProps создаёт Props над готовым деревом (для тестов).
func NewProps(root map[string]any) *Props {
	return &Props{root: root, res: newResolver(root), secrets: map[string]bool{}}
}

func (p *Props) fullPath(path string) string {
	switch {
	case p.prefix == "":
		return path
	case path == "":
		return p.prefix
	default:
		return p.prefix + "." + path
	}
}

// Get декодирует значение по абсолютному пути в T.
func (p *Props) Get[T any](path string) (T, error) {
	var zero T
	full := p.fullPath(path)
	v, ok := getPath(p.root, full)
	if !ok {
		return zero, fmt.Errorf("config: key %q not found", full)
	}
	t := reflect.TypeFor[T]()
	if t.Kind() == reflect.Interface {
		if v == nil {
			return zero, nil
		}
		rv := reflect.ValueOf(v)
		if rv.Type().AssignableTo(t) {
			return rv.Interface().(T), nil
		}
		return zero, fmt.Errorf("config: %s: %s is not assignable to %s", full, rv.Type(), t)
	}
	rv, err := convertAny(v, t)
	if err != nil {
		return zero, fmt.Errorf("config: %s: %w", full, err)
	}
	out, ok := rv.Interface().(T)
	if !ok {
		return zero, fmt.Errorf("config: %s: cannot convert %s to %s", full, rv.Type(), t)
	}
	return out, nil
}

// GetOr возвращает def, если ключа нет; ошибка конверсии остаётся ошибкой.
func (p *Props) GetOr[T any](path string, def T) (T, error) {
	if _, ok := getPath(p.root, p.fullPath(path)); !ok {
		return def, nil
	}
	return p.Get[T](path)
}

// MustGet паникует при отсутствии ключа или ошибке конверсии.
func (p *Props) MustGet[T any](path string) T {
	v, err := p.Get[T](path)
	if err != nil {
		panic(err)
	}
	return v
}

// Sub возвращает вью на поддерево.
func (p *Props) Sub(path string) *Props {
	return &Props{root: p.root, res: p.res, secrets: p.secrets, prefix: p.fullPath(path)}
}

// Bind декодирует поддерево в dst со strict-семантикой секций.
func (p *Props) Bind(path string, dst any) error {
	full := p.fullPath(path)
	v, ok := getPath(p.root, full)
	if !ok {
		return fmt.Errorf("config: key %q not found", full)
	}
	if err := decodeInto(v, dst, true); err != nil {
		return fmt.Errorf("config: %s: %w", full, err)
	}
	return nil
}

// Has сообщает, есть ли ключ по пути.
func (p *Props) Has(path string) bool {
	_, ok := getPath(p.root, p.fullPath(path))
	return ok
}

// Keys возвращает пути под префиксом в детерминированном порядке.
func (p *Props) Keys(prefix string) []string {
	full := p.fullPath(prefix)
	var out []string
	walkKeys(p.root, "", func(path string) {
		if full == "" || path == full || strings.HasPrefix(path, full+".") {
			out = append(out, path)
		}
	})
	sort.Strings(out)
	return out
}

// Lookup — негенерик-граница для моков.
func (p *Props) Lookup(path string) (any, bool) {
	return getPath(p.root, p.fullPath(path))
}

// Dump пишет эффективный конфиг с маскировкой секретов: значения типа Secret,
// а также поля с секретными именами (dsn, url, uri, password, secret, token,
// api_key, authorization, cookie) и учётные заголовки внутри headers.
func (p *Props) Dump(w io.Writer) error {
	return writeTree(w, p.root, p.secrets, true)
}

func walkKeys(v any, prefix string, fn func(string)) {
	m, ok := v.(map[string]any)
	if !ok {
		return
	}
	for _, k := range sortedKeys(m) {
		path := joinPath(prefix, k)
		fn(path)
		walkKeys(m[k], path, fn)
	}
}
