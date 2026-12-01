package web

import (
	"github.com/baibeicha/flecta"
)

type moduleKey struct{}

// Module возвращает stateless-бандл web-модуля (секция flecta.http и *Server)
// для передачи в flecta.New/flecta.Run без глобального состояния.
func Module() flecta.Component {
	return flecta.Module(
		flecta.Config[HTTPSection](),
		flecta.Of(NewServer),
	)
}

// Enable регистрирует web-модуль: секцию flecta.http и HTTP-сервер.
// Идемпотентен до вызова flecta.ResetRegistry; вызывается приложением после импорта пакета.
func Enable() {
	flecta.UseOnce(moduleKey{}, Module())
}
