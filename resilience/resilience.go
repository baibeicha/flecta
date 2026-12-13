// Package resilience — политики устойчивости: retry/backoff, timeout,
// circuit breaker и bulkhead. Независим от протоколов (HTTP, gRPC, брокеры).
package resilience

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// ErrOpen — цепь разомкнута, вызов отклонён без выполнения.
var ErrOpen = errors.New("resilience: circuit breaker is open")

// PermanentError помечает ошибку как неретраибельную.
type PermanentError struct{ Err error }

func (e *PermanentError) Error() string { return e.Err.Error() }
func (e *PermanentError) Unwrap() error { return e.Err }

// Permanent запрещает повторные попытки для ошибки.
func Permanent(err error) error {
	if err == nil {
		return nil
	}
	return &PermanentError{Err: err}
}

// IsPermanent сообщает, помечена ли ошибка как постоянная.
func IsPermanent(err error) bool {
	var pe *PermanentError
	return errors.As(err, &pe)
}

// Backoff вычисляет паузу перед попыткой attempt (1-based).
type Backoff func(attempt int) time.Duration

// Constant — фиксированная пауза.
func Constant(d time.Duration) Backoff {
	return func(int) time.Duration { return d }
}

// Exponential — base * 2^(attempt-1), но не больше max.
func Exponential(base, max time.Duration) Backoff {
	if base <= 0 {
		base = 50 * time.Millisecond
	}
	if max <= 0 {
		max = 5 * time.Second
	}
	return func(attempt int) time.Duration {
		if attempt < 1 {
			attempt = 1
		}
		d := base
		for i := 1; i < attempt; i++ {
			d *= 2
			if d >= max {
				return max
			}
		}
		return d
	}
}

// Option настраивает Policy.
type Option func(*Policy)

// Retry задаёт число повторов (после первой попытки) и паузу.
func Retry(attempts int, backoff Backoff) Option {
	return func(p *Policy) {
		if attempts > 0 {
			p.retries = attempts
		}
		if backoff != nil {
			p.backoff = backoff
		}
	}
}

// Timeout ограничивает каждую попытку.
func Timeout(d time.Duration) Option {
	return func(p *Policy) {
		if d > 0 {
			p.timeout = d
		}
	}
}

// CircuitBreaker включает circuit breaker.
func CircuitBreaker(maxFailures int, cooldown time.Duration) Option {
	return func(p *Policy) {
		if maxFailures > 0 && cooldown > 0 {
			p.breaker = NewBreaker(maxFailures, cooldown)
		}
	}
}

// Bulkhead ограничивает число одновременных вызовов.
func Bulkhead(size int) Option {
	return func(p *Policy) {
		if size > 0 {
			p.bulkhead = make(chan struct{}, size)
		}
	}
}

// Policy применяет набор политик к вызову.
type Policy struct {
	retries  int
	backoff  Backoff
	timeout  time.Duration
	breaker  *Breaker
	bulkhead chan struct{}
}

// New создаёт политику.
func New(opts ...Option) *Policy {
	p := &Policy{backoff: Exponential(50*time.Millisecond, 5*time.Second)}
	for _, opt := range opts {
		if opt != nil {
			opt(p)
		}
	}
	return p
}

// Do выполняет fn по политике.
func (p *Policy) Do(ctx context.Context, fn func(context.Context) error) error {
	if p == nil {
		return fn(ctx)
	}

	if p.bulkhead != nil {
		select {
		case p.bulkhead <- struct{}{}:
			defer func() { <-p.bulkhead }()
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	attempts := p.retries + 1
	var lastErr error
	for attempt := 1; attempt <= attempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if p.breaker != nil && !p.breaker.Allow() {
			return ErrOpen
		}

		err := p.doAttempt(ctx, fn)

		if p.breaker != nil {
			if err != nil {
				p.breaker.Failure()
			} else {
				p.breaker.Success()
			}
		}

		if err == nil {
			return nil
		}
		lastErr = err

		if IsPermanent(err) {
			return err
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if attempt == attempts {
			break
		}

		delay := p.backoff(attempt)
		if delay <= 0 {
			continue
		}
		timer := time.NewTimer(delay)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		}
	}
	return lastErr
}

// doAttempt выполняет одну попытку с таймаутом и при панике освобождает half-open пробу.
func (p *Policy) doAttempt(ctx context.Context, fn func(context.Context) error) error {
	callCtx := ctx
	cancel := func() {}
	if p.timeout > 0 {
		callCtx, cancel = context.WithTimeout(ctx, p.timeout)
	}
	defer cancel()

	completed := false
	defer func() {
		if !completed && p.breaker != nil {
			p.breaker.Failure()
		}
	}()

	err := fn(callCtx)
	completed = true
	return err
}

// String описывает политику (для логов).
func (p *Policy) String() string {
	if p == nil {
		return "resilience{none}"
	}
	return fmt.Sprintf("resilience{retries=%d, timeout=%s, breaker=%v, bulkhead=%d}",
		p.retries, p.timeout, p.breaker != nil, cap(p.bulkhead))
}
