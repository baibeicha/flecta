// Package flags — значения флагов приложения (feature flags, настройки
// окружения) из упорядоченного набора источников.
//
// Приоритет решает последний источник: провайдеры перекрывают друг друга в
// порядке объявления, поверх них лежат оверрайды Set. Ключи нормализуются —
// обрезаются пробелы и приводится нижний регистр, поэтому Debug, DEBUG и
// " debug " — один и тот же флаг.
//
// Если ключ найден, но значение не приводится к запрошенному типу,
// возвращается def, а поиск не откатывается на нижележащие провайдеры: иначе
// опечатка в верхнем слое молча подменялась бы старым значением.
//
// Встроенные провайдеры: NewConfig (снапшот карты, например Section.Values) и
// NewEnv (переменные окружения). Enable регистрирует в flecta секцию
// flecta.flags и готовый *Flags.
//
// Flags безопасен для конкурентного использования. All отдаёт независимую
// копию, поэтому результат можно менять.
package flags

import (
	"context"
	"strings"
	"sync"
)

// Provider — источник значений флагов.
//
// Типизированные методы возвращают def, если ключ не задан или значение
// нельзя привести к запрошенному типу. All возвращает все значения
// источника; регистр ключей при чтении не важен.
type Provider interface {
	Bool(ctx context.Context, key string, def bool) bool
	String(ctx context.Context, key string, def string) string
	Int(ctx context.Context, key string, def int) int
	All(ctx context.Context) map[string]any
}

// lookupProvider — необязательный быстрый путь встроенных провайдеров:
// прямой поиск сырого значения без построения карты All на каждый вызов.
// Вне пакета реализовать нельзя: это внутренний контракт.
type lookupProvider interface {
	lookup(ctx context.Context, key string) (any, bool)
}

// Flags — флаги приложения: упорядоченные провайдеры, оверрайды и подписчики.
//
// Порядок разрешения ключа: оверрайды Set, затем провайдеры от последнего к
// первому, затем def из вызова. Flags сам удовлетворяет Provider, поэтому его
// можно вложить источником в другой Flags.
type Flags struct {
	providers []Provider

	mu        sync.RWMutex
	overrides map[string]any
	subs      []func(key string, value any)
}

var _ Provider = (*Flags)(nil)

// New создаёт Flags. Последний провайдер перекрывает предыдущие; nil
// провайдеры игнорируются.
func New(providers ...Provider) *Flags {
	ps := make([]Provider, 0, len(providers))
	for _, p := range providers {
		if p != nil {
			ps = append(ps, p)
		}
	}
	return &Flags{providers: ps, overrides: make(map[string]any)}
}

// Bool возвращает значение ключа как bool.
func (f *Flags) Bool(ctx context.Context, key string, def bool) bool {
	v, ok := f.value(ctx, key)
	if !ok {
		return def
	}
	return toBool(v, def)
}

// String возвращает значение ключа как строку.
func (f *Flags) String(ctx context.Context, key string, def string) string {
	v, ok := f.value(ctx, key)
	if !ok {
		return def
	}
	return toString(v, def)
}

// Int возвращает значение ключа как int.
func (f *Flags) Int(ctx context.Context, key string, def int) int {
	v, ok := f.value(ctx, key)
	if !ok {
		return def
	}
	return toInt(v, def)
}

// Set задаёт оверрайд в памяти — он перекрывает все провайдеры.
//
// Ключ нормализуется, пустой ключ игнорируется. value == nil снимает
// оверрайд, после чего снова видно значение провайдеров. Подписчики
// вызываются синхронно после записи и вне блокировки: из подписчика можно
// снова вызывать Set и методы Flags. Паника подписчика не перехватывается.
func (f *Flags) Set(key string, value any) {
	key = normalizeKey(key)
	if key == "" {
		return
	}

	f.mu.Lock()
	if f.overrides == nil {
		f.overrides = make(map[string]any)
	}
	if value == nil {
		delete(f.overrides, key)
	} else {
		f.overrides[key] = value
	}
	subs := append([]func(key string, value any){}, f.subs...)
	f.mu.Unlock()

	for _, fn := range subs {
		fn(key, value)
	}
}

// All возвращает слияние всех источников: провайдеры по порядку объявления
// (последний перекрывает предыдущие), затем оверрайды Set. Ключи
// нормализованы, пустые отброшены. Результат — копия, её можно менять.
func (f *Flags) All(ctx context.Context) map[string]any {
	out := make(map[string]any)
	for _, p := range f.providers {
		for k, v := range p.All(ctx) {
			if k = normalizeKey(k); k != "" {
				out[k] = v
			}
		}
	}

	f.mu.RLock()
	defer f.mu.RUnlock()
	for k, v := range f.overrides {
		out[k] = v
	}
	return out
}

// Subscribe добавляет подписчика на Set. Подписчик получает нормализованный
// ключ и записанное значение (nil при снятии оверрайда); вызовы идут в
// порядке подписки, история не проигрывается. Отписки нет — подписка обычно
// живёт весь процесс. nil игнорируется.
func (f *Flags) Subscribe(fn func(key string, value any)) {
	if fn == nil {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.subs = append(f.subs, fn)
}

// value возвращает эффективное сырое значение ключа: оверрайд, затем
// провайдеры от последнего к первому.
func (f *Flags) value(ctx context.Context, key string) (any, bool) {
	key = normalizeKey(key)
	if key == "" {
		return nil, false
	}

	f.mu.RLock()
	v, ok := f.overrides[key]
	f.mu.RUnlock()
	if ok {
		return v, true
	}
	return f.search(ctx, key)
}

// search ищет ключ по провайдерам от последнего к первому.
func (f *Flags) search(ctx context.Context, key string) (any, bool) {
	for i := len(f.providers) - 1; i >= 0; i-- {
		p := f.providers[i]
		if lp, ok := p.(lookupProvider); ok {
			if v, found := lp.lookup(ctx, key); found {
				return v, true
			}
			continue
		}
		if v, found := findValue(p.All(ctx), key); found {
			return v, true
		}
	}
	return nil, false
}

// findValue ищет ключ в карте провайдера: сначала точное совпадение, затем
// нормализованное — сторонний провайдер может отдать ключи в исходном виде.
func findValue(m map[string]any, key string) (any, bool) {
	if v, ok := m[key]; ok {
		return v, true
	}
	for k, v := range m {
		if normalizeKey(k) == key {
			return v, true
		}
	}
	return nil, false
}

// normalizeKey приводит ключ к каноническому виду: без внешних пробелов, в
// нижнем регистре.
func normalizeKey(key string) string {
	return strings.ToLower(strings.TrimSpace(key))
}
