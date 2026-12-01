package httpc

import (
	"github.com/baibeicha/flecta"
)

type moduleKey struct{}

// Module возвращает stateless-бандл httpc (секция flecta.httpc, *Manager и *Client).
func Module() flecta.Component {
	return flecta.Module(
		flecta.Config[Section](flecta.Path("httpc")),
		flecta.Of(NewManager),
		flecta.Of(func(m *Manager) (*Client, error) { return m.Default() }),
	)
}

// Enable регистрирует httpc-модуль: секцию flecta.httpc, Manager и *Client
// клиента "default". Идемпотентен до вызова flecta.ResetRegistry; вызывается приложением после импорта пакета.
func Enable() {
	flecta.UseOnce(moduleKey{}, Module())
}
