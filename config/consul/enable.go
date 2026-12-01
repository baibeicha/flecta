package consul

import (
	"github.com/baibeicha/flecta"
)

type moduleKey struct{}

// Module возвращает stateless-бандл consul (секция flecta.consul и *Client).
func Module() flecta.Component {
	return flecta.Module(
		flecta.Config[Section](flecta.Path("consul")),
		flecta.Of(New),
	)
}

// Enable регистрирует в flecta секцию flecta.consul и компонент *Client.
// Идемпотентен до вызова flecta.ResetRegistry.
//
//	consul.Enable()
//	app := flecta.New()
//	// ... app.Build(ctx) ...
//	client, err := app.Container().Resolve[*consul.Client]()
//
// Секция flecta.consul читается загрузчиком как обычно: defaults из тегов,
// файл, профиль, flecta.Set. Конструктор — New: сборка приложения проверяет
// адрес, но в сеть не ходит.
func Enable() {
	flecta.UseOnce(moduleKey{}, Module())
}
