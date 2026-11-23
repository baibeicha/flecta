package consul

import (
	"sync"

	"github.com/baibeicha/flecta"
)

// enableOnce защищает от повторной регистрации при нескольких вызовах Enable.
var enableOnce sync.Once

// Enable регистрирует в flecta секцию flecta.consul и компонент *Client.
// Идемпотентен.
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
	enableOnce.Do(func() {
		flecta.Use(
			flecta.Config[Section](flecta.Path("consul")),
			flecta.Of(New),
		)
	})
}
