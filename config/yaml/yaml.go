// Package yaml — YAML-драйвер для flecta/config.
//
// Подключается side-effect импортом:
//
//	import _ "github.com/baibeicha/flecta/config/yaml"
//
// Регистрирует расширения .yaml и .yml; ядро flecta/config остаётся
// без зависимостей.
package yaml

import (
	"fmt"

	"github.com/baibeicha/flecta/config"

	yamlv3 "gopkg.in/yaml.v3"
)

// Decoder реализует config.Decoder.
type Decoder struct{}

// Name возвращает имя формата.
func (Decoder) Name() string { return "yaml" }

// Decode разбирает YAML в generic-дерево с ключами-строками.
func (Decoder) Decode(data []byte) (any, error) {
	var v any
	if err := yamlv3.Unmarshal(data, &v); err != nil {
		return nil, err
	}
	return normalize(v), nil
}

func init() {
	config.RegisterDecoder("yaml", Decoder{})
	config.RegisterDecoder("yml", Decoder{})
}

// normalize приводит ключи карт к строкам: yaml.v3 отдаёт map[any]any,
// если среди ключей есть не-строки.
func normalize(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k := range x {
			x[k] = normalize(x[k])
		}
		return x
	case map[any]any:
		m := make(map[string]any, len(x))
		for k, val := range x {
			m[fmt.Sprint(k)] = normalize(val)
		}
		return m
	case []any:
		for i := range x {
			x[i] = normalize(x[i])
		}
		return x
	}
	return v
}
