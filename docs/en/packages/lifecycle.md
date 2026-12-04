# Package `lifecycle`

`import "github.com/baibeicha/flecta/lifecycle"`

Application lifecycle runner: bounded build timeout, OS signal waiting, bounded graceful shutdown, and `Ready`/`Health` checks.

## Interfaces

### `Checker`
```go
type Checker interface {
	HealthCheck(ctx context.Context) error
}
```
Implemented by components that support health checks.

## Types

### `Option`
```go
type Option func(*Runner)
```
Configuration option for `Runner`.

### `Runner`
```go
type Runner struct { /* unexported fields */ }
```
Manages the application's start, signal wait, and shutdown lifecycle.

#### Methods
- `func (r *Runner) Start(ctx context.Context) error` — Builds the application with `buildTimeout`, collects `Checker` components, and marks the runner as ready.
- `func (r *Runner) Wait(ctx context.Context) error` — Blocks until an OS signal (`signals`) or `ctx` cancellation.
- `func (r *Runner) Stop(ctx context.Context) error` — Closes the application with `stopTimeout`. Idempotent.
- `func (r *Runner) Run(ctx context.Context) error` — Runs `Start`, `Wait`, and `Stop` in sequence.
- `func (r *Runner) Ready() bool` — Reports whether the application is built and not stopping.
- `func (r *Runner) Health(ctx context.Context) error` — Runs `HealthCheck` on all collected `Checker` components; returns an error if not ready.

## Functions

- `func New(app *flecta.App, opts ...Option) *Runner` — Creates a `Runner` with default timeouts (30s build, 30s stop), signals (`os.Interrupt`, `syscall.SIGTERM`), and `slog.Default()`.
- `func Run(app *flecta.App, opts ...Option) error` — Convenience helper that creates a `Runner` and runs it until `SIGINT` or `SIGTERM`.
- `func WithBuildTimeout(d time.Duration) Option` — Sets the build phase timeout.
- `func WithStopTimeout(d time.Duration) Option` — Sets the stop phase timeout.
- `func WithSignals(sig ...os.Signal) Option` — Sets the OS signals that trigger graceful shutdown.
- `func WithLogger(l *slog.Logger) Option` — Sets the runner's logger.
