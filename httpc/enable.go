package httpc

import (
	"sync"

	"github.com/baibeicha/flecta"
)

var enableOnce sync.Once

// Enable регистрирует httpc-модуль: секцию flecta.httpc, Manager и *Client
// клиента "default". Идемпотентен; вызывается приложением после импорта пакета.
func Enable() {
	enableOnce.Do(func() {
		flecta.Use(
			flecta.Config[Section](flecta.Path("httpc")),
			flecta.Of(NewManager),
			flecta.Of(func(m *Manager) (*Client, error) { return m.Default() }),
		)
	})
}
