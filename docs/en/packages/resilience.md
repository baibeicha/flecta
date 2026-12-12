# Package `resilience`

`import "github.com/baibeicha/flecta/resilience"`

Protocol-agnostic resilience policies: retry with backoff, per-attempt timeout, circuit breaker, and bulkhead concurrency limiting.

## Errors

- `ErrOpen` — Circuit breaker is open; the call was rejected without execution.

## Types

### `PermanentError`
```go
type PermanentError struct{ Err error }
```
Marks an error as non-retryable.
- `func (e *PermanentError) Error() string`
- `func (e *PermanentError) Unwrap() error`

### `Backoff`
```go
type Backoff func(attempt int) time.Duration
```
Computes the delay before `attempt` (1-based).

### `Option`
```go
type Option func(*Policy)
```
Configures a `Policy`.

### `Policy`
```go
type Policy struct { /* unexported fields */ }
```
Applies a configured set of resilience policies to a function call.

#### Methods
- `func (p *Policy) Do(ctx context.Context, fn func(context.Context) error) error` — Executes `fn` under the policy (bulkhead, circuit breaker, timeout, and retries). If `p` is `nil`, calls `fn(ctx)` directly.
- `func (p *Policy) String() string` — Returns a string summary of the policy for logging.

### `Breaker`
```go
type Breaker struct { /* unexported fields */ }
```
Circuit breaker with half-open probing.

#### Methods
- `func (b *Breaker) Allow() bool` — Reports whether a call is permitted.
- `func (b *Breaker) Success()` — Records a successful call and closes the breaker.
- `func (b *Breaker) Failure()` — Records a failed call and opens the breaker if `maxFailures` is reached (or immediately from half-open).
- `func (b *Breaker) Reset()` — Resets the breaker to the `"closed"` state and clears the failure counter.
- `func (b *Breaker) CancelProbe()` — Releases the half-open probe slot if the caller cancels the operation before executing the RPC.
- `func (b *Breaker) State() string` — Returns the current state: `"closed"`, `"open"`, or `"half-open"`.

## Functions

- `func Permanent(err error) error` — Wraps `err` in `*PermanentError` to prevent retries. Returns `nil` if `err == nil`.
- `func IsPermanent(err error) bool` — Reports whether `err` contains a `*PermanentError`.
- `func Constant(d time.Duration) Backoff` — Returns a fixed-delay `Backoff`.
- `func Exponential(base, max time.Duration) Backoff` — Returns an exponential `Backoff` (`base * 2^(attempt-1)` capped at `max`). Defaults to `50ms` base and `5s` max if non-positive.
- `func New(opts ...Option) *Policy` — Creates a `Policy` (defaults to `Exponential(50*time.Millisecond, 5*time.Second)`).
- `func NewBreaker(maxFailures int, cooldown time.Duration) *Breaker` — Creates a `Breaker` (defaults to 5 failures and 30s cooldown if non-positive).
- `func Retry(attempts int, backoff Backoff) Option` — Sets the number of retries (after the initial attempt) and backoff strategy.
- `func Timeout(d time.Duration) Option` — Sets a per-attempt timeout.
- `func CircuitBreaker(maxFailures int, cooldown time.Duration) Option` — Enables a circuit breaker.
- `func Bulkhead(size int) Option` — Limits the number of concurrent calls.
