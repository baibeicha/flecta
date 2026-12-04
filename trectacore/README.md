# flecta/trectacore

`github.com/baibeicha/flecta/trectacore` is the `flecta` DI adapter module for `github.com/baibeicha/trectacore`.

## Features

- Binds the optional `trecta` configuration section via `flecta/config` (falling back to `trectacore.DefaultConfig()`), or accepts an explicit `*trectacore.Config` via `WithConfig`.
- Registers `*trectacore.Service` and `*trectacore.Engine` in the `flecta` DI container via `Enable(...)` or `Module(...)`.
- Exposes `Engine()`, `RoundTripper(...)`, `HTTPClient(...)`, `DialContext(...)`, and `Reload(*trectacore.Config)`.
- Subscribes to `Engine.SubscribeEvents(ctx)` on `Init` and forwards `pipeline.TrafficEvent` onto `flecta/events.Bus` when present in DI.
- Registers a `"trectacore"` readiness check in `flecta/web/health.Registry` when present in DI.
- Calls `Engine.Shutdown(ctx)` cleanly on application shutdown.
- Keeps `trectacore/xtransports` optional via `WithRegistryHook` / `WithTransportRegistry` so services do not pull `gvisor` or `utls` unless they opt in.

## Usage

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

### Opting in to `xtransports`

```go
import (
	ft "github.com/baibeicha/flecta/trectacore"
	"github.com/baibeicha/trectacore/xtransports"
)

ft.Module(
	ft.WithRegistryHook(xtransports.RegisterAll),
)
```
