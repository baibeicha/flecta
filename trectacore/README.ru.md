# flecta/trectacore

`github.com/baibeicha/flecta/trectacore` — адаптер DI-модуля `flecta` для `github.com/baibeicha/trectacore` (`v0.3.0-b.1`).

## Возможности

- Привязывает опциональную секцию конфигурации `trecta` через `flecta/config` (с fallback на `trectacore.DefaultConfig()`) или принимает явный `*trectacore.Config` через `WithConfig`.
- Регистрирует `*trectacore.Service` и `*trectacore.Engine` в DI-контейнере `flecta` через `Enable(...)` или `Module(...)`.
- Предоставляет методы `Engine()`, `RoundTripper(...)`, `HTTPClient(...)`, `DialContext(...)` и `Reload(*trectacore.Config)`.
- При `Init` подписывается на `Engine.SubscribeEvents(ctx)` и пересылает `pipeline.TrafficEvent` в `flecta/events.Bus` (если шина присутствует в DI).
- Регистрирует проверку `"trectacore"` в `flecta/web/health.Registry` (если реестр присутствует в DI).
- Корректно вызывает `Engine.Shutdown(ctx)` при завершении работы приложения.
- Оставляет `trectacore/xtransports` опциональным через `WithRegistryHook` / `WithTransportRegistry` (по умолчанию используется `presets.DefaultRegistry()` при задании хуков), чтобы сервисы не тянули `gvisor` и `utls` без явного включения.
- Поддерживает настройку inbound-слушателей через `WithInboundRegistry` / `WithInboundRegistryHook` (по умолчанию используется `presets.DefaultInboundRegistry()` при задании хуков).

## Использование

```go
package main

import (
	"context"

	"github.com/baibeicha/flecta"
	ft "github.com/baibeicha/flecta/trectacore"
)

func main() {
	app := flecta.New(
		ft.Module(),
	)
	if err := app.Build(context.Background()); err != nil {
		panic(err)
	}
	defer app.Close(context.Background())

	svc, err := app.Container().Resolve[*ft.Service]()
	if err != nil {
		panic(err)
	}
	client := svc.HTTPClient()
	_ = client
}
```

### Подключение `xtransports`

```go
import (
	ft "github.com/baibeicha/flecta/trectacore"
	"github.com/baibeicha/trectacore/xtransports"
)

ft.Module(
	ft.WithRegistryHook(xtransports.RegisterAll),
)
```

### Настройка inbound-слушателей

```go
ft.Module(
	ft.WithInboundRegistryHook(func(reg *inbound.Registry) {
		// регистрация пользовательских inbound-протоколов поверх presets.DefaultInboundRegistry()
	}),
)
```
