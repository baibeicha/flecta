package web

import (
	"sync"

	"github.com/baibeicha/flecta"
)

var enableOnce sync.Once

// Enable регистрирует web-модуль: секцию flecta.http и HTTP-сервер.
// Идемпотентен; вызывается приложением после импорта пакета.
func Enable() {
	enableOnce.Do(func() {
		flecta.Use(
			flecta.Config[HTTPSection](),
			flecta.Of(NewServer),
		)
	})
}
