package flags

import (
	"context"
	"os"
	"strconv"
	"strings"
)

// typed — общая реализация типизированных методов Provider поверх поиска
// сырого значения: встроенные провайдеры конвертируют значения одинаково.
type typed struct {
	lookupFunc func(ctx context.Context, key string) (any, bool)
}

// Bool возвращает значение как bool.
func (t typed) Bool(ctx context.Context, key string, def bool) bool {
	v, ok := t.get(ctx, key)
	if !ok {
		return def
	}
	return toBool(v, def)
}

// String возвращает значение как строку.
func (t typed) String(ctx context.Context, key string, def string) string {
	v, ok := t.get(ctx, key)
	if !ok {
		return def
	}
	return toString(v, def)
}

// Int возвращает значение как int.
func (t typed) Int(ctx context.Context, key string, def int) int {
	v, ok := t.get(ctx, key)
	if !ok {
		return def
	}
	return toInt(v, def)
}

// get нормализует ключ и вызывает поиск; пустой ключ не ищется.
func (t typed) get(ctx context.Context, key string) (any, bool) {
	if t.lookupFunc == nil {
		return nil, false
	}
	key = normalizeKey(key)
	if key == "" {
		return nil, false
	}
	return t.lookupFunc(ctx, key)
}

// ─── конфиг ──────────────────────────────────────────────────────────────

// configProvider — снапшот map[string]any с нормализованными ключами.
type configProvider struct {
	typed
	values map[string]any
}

// NewConfig создаёт провайдер-снапшот из готовой карты — например, из
// Section.Values. Верхний уровень копируется: последующие изменения исходной
// карты не видны. Ключи нормализуются, пустые отбрасываются.
func NewConfig(m map[string]any) Provider {
	p := &configProvider{values: make(map[string]any, len(m))}
	for k, v := range m {
		if k = normalizeKey(k); k != "" {
			p.values[k] = v
		}
	}
	p.typed = typed{lookupFunc: p.lookup}
	return p
}

// lookup ищет значение по нормализованному ключу.
func (p *configProvider) lookup(_ context.Context, key string) (any, bool) {
	v, ok := p.values[key]
	return v, ok
}

// All возвращает копию снапшота.
func (p *configProvider) All(context.Context) map[string]any {
	out := make(map[string]any, len(p.values))
	for k, v := range p.values {
		out[k] = v
	}
	return out
}

// ─── окружение ───────────────────────────────────────────────────────────

// defaultEnvPrefix — префикс переменных окружения по умолчанию.
const defaultEnvPrefix = "FLECTA_FLAG_"

// envProvider читает переменные окружения; значения не кэшируются.
type envProvider struct {
	typed
	prefix string
}

// NewEnv создаёт провайдер из переменных окружения.
//
// Имя переменной — prefix + ключ в верхнем регистре. Пустой prefix означает
// FLECTA_FLAG_: ключ debug читается из FLECTA_FLAG_DEBUG. Пользовательский
// префикс приводится к верхнему регистру и дополняется '_', поэтому
// NewEnv("app") читает APP_DEBUG. Разделители внутри ключа не заменяются:
// ключ db.host соответствует FLECTA_FLAG_DB.HOST; для shell-сценариев
// используйте ключи с '_'.
//
// Значение остаётся сырой строкой: типизированные методы разбирают его под
// запрошенный тип — Bool понимает true/false/1/0 и ненулевые числа, Int —
// целые, String возвращает текст как есть. Поэтому FLECTA_FLAG_N=1 читается
// и как Bool (true), и как Int (1). All разбирает эвристически: целое — int,
// true/false — bool, остальное — string. Окружение читается на каждый вызов,
// поэтому изменения видны без пересоздания провайдера.
func NewEnv(prefix string) Provider {
	p := &envProvider{prefix: envPrefix(prefix)}
	p.typed = typed{lookupFunc: p.lookup}
	return p
}

// envPrefix нормализует префикс переменных окружения.
func envPrefix(prefix string) string {
	prefix = strings.ToUpper(strings.TrimSpace(prefix))
	if prefix == "" {
		return defaultEnvPrefix
	}
	if !strings.HasSuffix(prefix, "_") {
		prefix += "_"
	}
	return prefix
}

// envName возвращает имя переменной для нормализованного ключа.
func (p *envProvider) envName(key string) string {
	return p.prefix + strings.ToUpper(key)
}

// lookup читает переменную окружения по ключу. Возвращается сырая строка:
// приведение к bool/int/string делает вызывающий типизированный метод.
func (p *envProvider) lookup(_ context.Context, key string) (any, bool) {
	if key == "" {
		return nil, false
	}
	raw, ok := os.LookupEnv(p.envName(key))
	if !ok {
		return nil, false
	}
	return raw, true
}

// All перебирает os.Environ и берёт переменные с префиксом. Имя, равное
// префиксу, пропускается: у него нет ключа.
func (p *envProvider) All(context.Context) map[string]any {
	out := make(map[string]any)
	for _, kv := range os.Environ() {
		name, raw, ok := strings.Cut(kv, "=")
		if !ok || len(name) <= len(p.prefix) || !strings.HasPrefix(name, p.prefix) {
			continue
		}
		key := normalizeKey(name[len(p.prefix):])
		if key == "" {
			continue
		}
		out[key] = parseEnvValue(raw)
	}
	return out
}

// parseEnvValue разбирает значение переменной для All: целое — int,
// true/false (без учёта регистра) — bool, иначе строка как есть. Числа
// проверяются первыми, поэтому "1"/"0" остаются int: Bool всё равно прочитает
// их как true/false, а Int получит 1/0.
func parseEnvValue(raw string) any {
	trimmed := strings.TrimSpace(raw)
	if n, err := strconv.Atoi(trimmed); err == nil {
		return n
	}
	if b, ok := parseBool(trimmed); ok {
		return b
	}
	return raw
}

var (
	_ Provider       = (*configProvider)(nil)
	_ Provider       = (*envProvider)(nil)
	_ lookupProvider = (*configProvider)(nil)
	_ lookupProvider = (*envProvider)(nil)
)
