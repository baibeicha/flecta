package flags

import (
	"github.com/baibeicha/flecta"
)

// Section — секция flecta.flags конфига:
//
//	{"flecta": {"flags": {"values": {"debug": true, "workers": 4}}}}
type Section struct {
	Values map[string]any `json:"values"`
}

type moduleKey struct{}

// Module возвращает stateless-бандл flags (секция flecta.flags и *Flags).
func Module() flecta.Component {
	return flecta.Module(
		flecta.Config[Section](flecta.Path("flags")),
		flecta.Of(func(cfg *Section) *Flags {
			if cfg == nil {
				return New()
			}
			return New(NewConfig(cfg.Values))
		}),
	)
}

// Enable регистрирует flags в flecta: секцию flecta.flags и *Flags, собранный
// из её values. Идемпотентен до вызова flecta.ResetRegistry.
//
// В собранный Flags попадает только конфиг: окружение подключается вручную —
// New(NewEnv(""), NewConfig(values)) или своим провайдером.
func Enable() {
	flecta.UseOnce(moduleKey{}, Module())
}
