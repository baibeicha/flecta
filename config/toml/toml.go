// Package toml — TOML-драйвер для flecta/config.
//
// Подключается side-effect импортом:
//
//	import _ "github.com/baibeicha/flecta/config/toml"
package toml

import (
	"github.com/baibeicha/flecta/config"

	tomlv2 "github.com/pelletier/go-toml/v2"
)

// Decoder реализует config.Decoder.
type Decoder struct{}

// Name возвращает имя формата.
func (Decoder) Name() string { return "toml" }

// Decode разбирает TOML в generic-дерево. Даты и время go-toml отдаёт
// как time.Time, что дальше корректно сериализуется в JSON.
func (Decoder) Decode(data []byte) (any, error) {
	var v map[string]any
	if err := tomlv2.Unmarshal(data, &v); err != nil {
		return nil, err
	}
	return v, nil
}

func init() {
	config.RegisterDecoder("toml", Decoder{})
}
