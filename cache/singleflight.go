package cache

import (
	"context"
	"sync"
)

// flightGroup — минимальный singleflight (без внешних зависимостей).
type flightGroup struct {
	mu    sync.Mutex
	calls map[string]*flightCall
}

type flightCall struct {
	done     chan struct{}
	val      any
	err      error
	panicked bool
	panicVal any
}

var flight = &flightGroup{calls: make(map[string]*flightCall)}

// ForgetFlight removes key from the package-level singleflight group so
// subsequent GetOrLoad calls start a fresh load instead of waiting on an
// in-flight call.
func ForgetFlight(key string) {
	flight.Forget(key)
}

// Forget removes key from the in-flight map so subsequent callers start a new call.
func (g *flightGroup) Forget(key string) {
	g.mu.Lock()
	delete(g.calls, key)
	g.mu.Unlock()
}

// Do выполняет fn один раз для ключа среди параллельных вызовов.
func (g *flightGroup) Do(key string, fn func() (any, error)) (any, error) {
	return g.DoContext(context.Background(), key, fn)
}

// DoContext выполняет fn один раз для ключа среди параллельных вызовов.
// Ожидающие вызовы уважают отмену ctx; паника внутри fn безопасно
// очищает запись и пробуждает всех ожидающих.
func (g *flightGroup) DoContext(ctx context.Context, key string, fn func() (any, error)) (any, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	g.mu.Lock()
	if c, ok := g.calls[key]; ok {
		g.mu.Unlock()
		select {
		case <-c.done:
			if c.panicked {
				panic(c.panicVal)
			}
			return c.val, c.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	c := &flightCall{done: make(chan struct{})}
	g.calls[key] = c
	g.mu.Unlock()

	finished := false
	defer func() {
		var panicVal any
		var panicked bool
		if !finished {
			if r := recover(); r != nil {
				panicked = true
				panicVal = r
				c.panicked = true
				c.panicVal = r
			}
		}
		g.mu.Lock()
		if g.calls[key] == c {
			delete(g.calls, key)
		}
		g.mu.Unlock()
		close(c.done)
		if panicked {
			panic(panicVal)
		}
	}()

	c.val, c.err = fn()
	finished = true
	return c.val, c.err
}
