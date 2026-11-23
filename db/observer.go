package db

import (
	"context"
	"sync"
	"time"
)

// Event — событие выполнения запроса.
type Event struct {
	DB string
	Op string // query | exec
	// Query — нормализованный SQL: строковые и числовые литералы заменены на
	// `?`, длина ограничена 256 символами. Значения параметров в событие не
	// попадают.
	Query    string
	Duration time.Duration
	Err      error
}

// Observer получает события запросов (метрики, трейсинг, аудит).
type Observer interface {
	Observe(ctx context.Context, ev Event)
}

// ObserverFunc — адаптер функции к Observer.
type ObserverFunc func(ctx context.Context, ev Event)

// Observe реализует Observer.
func (f ObserverFunc) Observe(ctx context.Context, ev Event) { f(ctx, ev) }

var (
	observersMu sync.RWMutex
	observers   []Observer
)

// RegisterObserver регистрирует наблюдателя; вызывается модулями
// (например, web/metrics при Enable). Наблюдатели применяются ко всем
// соединениям, созданным после регистрации.
func RegisterObserver(o Observer) {
	if o == nil {
		return
	}
	observersMu.Lock()
	defer observersMu.Unlock()
	observers = append(observers, o)
}

func notify(ctx context.Context, ev Event) {
	observersMu.RLock()
	if len(observers) == 0 {
		observersMu.RUnlock()
		return
	}
	list := append([]Observer(nil), observers...)
	observersMu.RUnlock()

	for _, o := range list {
		o.Observe(ctx, ev)
	}
}

// hasObservers сообщает, нужен ли нормализованный SQL (дешёвый fast-path).
func hasObservers() bool {
	observersMu.RLock()
	defer observersMu.RUnlock()
	return len(observers) > 0
}
