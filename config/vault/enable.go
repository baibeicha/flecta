package vault

import (
	"sync"

	"github.com/baibeicha/flecta"
)

// enableOnce защищает от повторной регистрации при нескольких вызовах Enable.
var enableOnce sync.Once

// Enable регистрирует в flecta секцию flecta.vault и компонент *Client.
// Идемпотентен.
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
	enableOnce.Do(func() {
		flecta.Use(
			flecta.Config[Section](flecta.Path("vault")),
			flecta.Of(New),
		)
	})
}
