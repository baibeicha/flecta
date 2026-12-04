# flecta/goatui

[Русский](README.ru.md)

Integration of the [GoatUI](https://github.com/baibeicha/goatui) TUI framework into `flecta` (`github.com/baibeicha/flecta/goatui` `v0.1.0-b.1`).

## Features

- **All GoatUI modes (`flecta.goatui.mode`)**:
  - `app` — tabs on `*goatui.App`: implement `goatui.TabProvider` (`RegisterTabs(*goatui.App)`).
  - `window` — screen stack and URL navigation on `*window.WindowManager` + `*router.Router`: implement `goatui.Routable` (`Routes(*router.Router)`).
  - `model` — custom `tea.Model` via `goatui.WithModel(...)`.
  - `auto` (default) — selects the mode automatically from registered components (`TabProvider`, `Routable`, `tea.Model`).
- **Lifecycle**:
  - `goatui.Run(app)` initializes the DI graph (`Init` for HTTP/gRPC/DB), runs `tea.Program.Run` on the main thread, and closes the container (`Close`) on exit.
  - With `background: true` in config, `Host.Init` runs `tea.Program` in the background for compatibility with `lifecycle.Run`, and `Shutdown` stops the program and waits for terminal restoration.
- **Safe logging, FPS, and event bridge**:
  - `*LogBuffer` buffers `slog` records and suppresses `stdout` output while the GoatUI terminal is active when `suppress_stdout: true`.
  - The `fps` option in `flecta.goatui` caps render rate via `tea.WithFPS`.
  - `goatui.Bridge[E]` forwards events from `events.Bus` into the GoatUI message loop via `goatui.Sender`.
  - User screens in `ModeApp` implementing `ConsumesKey(input.Key) bool` retain key input without interception by global `App` bindings.
- **Opt-in flecta Inspector (`InspectorModule` / `EnableInspector`)**:
  - Enabled separately; adds an `Inspector` tab (in `app` mode) or `/flecta/inspector` route in `Router`/`Omnibar` (in `window` mode).
  - Displays live `slog` logs with level filtering (`l`), auto-follow (`f`), and clearing (`c`), plus sortable `VirtualTable` panels for `health.Registry` checks and `metrics.Registry` samples (`r` refresh, `p` / `Tab` panel focus, `s` sort).
  - **Inspector Metrics live ring-buffer multi-series Braille chart**:
    - Renders a single live multi-series Braille chart (`v` / `V` or click to toggle visibility; configured via `WithInspectorChart(bool)`).
    - Allocates a fixed-capacity ring buffer per actively collected metric (`DefaultInspectorChartCapacity = 120` points, configured via `WithInspectorChartCapacity(int)`); disabled metrics allocate no buffer.
    - Supports pre-selecting series via `WithInspectorChartMetrics(names...)` (by metric name or `"name{label=val}"`) and plotting up to 8 color series simultaneously.
    - Metrics table keybindings:
      - `Space`: toggle ring-buffer sample collection for the selected metric
      - `Enter`: toggle plotting the selected metric on the Braille chart
      - `n`: toggle per-series normalization
      - `d`: toggle rate/delta mode (counter resets are clamped to `0`)
      - `z`: pause/resume chart sampling
      - `x`: clear collected samples
      - `X`: disable all series
      - `+` / `=` and `-` / `_`: adjust chart height percentage (25%–70%)

## Usage

```go
fgui.Enable()
fgui.EnableInspector() // optional

flecta.Use(flecta.Of(NewMyTabs))
log.Fatal(fgui.Run(flecta.New()))
```
