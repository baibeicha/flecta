package grpc

import (
	"context"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
)

// Event — событие выполненного RPC (серверного или клиентского).
type Event struct {
	// Method — полное имя метода, например /orders.Orders/Get.
	Method string

	// Code — gRPC-код результата (codes.OK при успехе).
	Code codes.Code

	// Duration — длительность вызова, включая повторы на клиенте.
	Duration time.Duration

	// Err — исходная ошибка (nil при успехе).
	Err error
}

// Observer получает события gRPC-вызовов: метрики, трейсинг, аудит.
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

// RegisterObserver регистрирует наблюдателя для всех серверов и клиентов.
// Вызывается модулями (например, метриками) или приложением.
func RegisterObserver(o Observer) {
	if o == nil {
		return
	}
	observersMu.Lock()
	defer observersMu.Unlock()
	observers = append(observers, o)
}

// ResetObservers очищает глобальный реестр наблюдателей (для тестов).
func ResetObservers() {
	observersMu.Lock()
	defer observersMu.Unlock()
	observers = nil
}

// notify рассылает событие снимку реестра; наблюдатели не блокируют друг друга.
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
