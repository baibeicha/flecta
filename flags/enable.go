package flags

import (
	"sync"

	"github.com/baibeicha/flecta"
)

// Section — секция flecta.flags конфига:
//
//	{"flecta": {"flags": {"values": {"debug": true, "workers": 4}}}}
type Section struct {
	Values map[string]any `json:"values"`
}

var enableOnce sync.Once

// Enable регистрирует flags в flecta: секцию flecta.flags и *Flags, собранный
// из её values. Идемпотентен — повторные вызовы ничего не делают.
//
// В собранный Flags попадает только конфиг: окружение подключается вручную —
// New(NewEnv(""), NewConfig(values)) или своим провайдером.
func Enable() {
	enableOnce.Do(func() {
		flecta.Use(
			flecta.Config[Section](flecta.Path("flags")),
			flecta.Of(func(cfg *Section) *Flags {
				if cfg == nil {
					return New()
				}
				return New(NewConfig(cfg.Values))
			}),
		)
	})
}
