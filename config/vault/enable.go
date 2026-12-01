package vault

import (
	"github.com/baibeicha/flecta"
)

type moduleKey struct{}

// Module возвращает stateless-бандл vault (секция flecta.vault и *Client).
func Module() flecta.Component {
	return flecta.Module(
		flecta.Config[Section](flecta.Path("vault")),
		flecta.Of(New),
	)
}

// Enable регистрирует в flecta секцию flecta.vault и компонент *Client.
// Идемпотентен до вызова flecta.ResetRegistry.
//
//	vault.Enable()
//	app := flecta.New()
//	// ... app.Build(ctx) ...
//	client, err := app.Container().Resolve[*vault.Client]()
//
// Секция flecta.vault читается загрузчиком как обычно: defaults из тегов,
// файл, профиль, flecta.Set. Конструктор — New: сборка приложения проверяет
// секцию (addr и path обязательны, kv_version из {1, 2}), но в сеть не ходит.
func Enable() {
	flecta.UseOnce(moduleKey{}, Module())
}
