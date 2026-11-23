package broker

import (
	"context"
	"sync"
	"time"
)

// Операции брокера, попадающие в Event.Op.
const (
	// OpPublish — публикация сообщений через Broker.Publish.
	OpPublish = "publish"
	// OpHandle — вызов обработчика подписки.
	OpHandle = "handle"
	// OpRetry — переопубликация сообщения после ошибки обработчика.
	OpRetry = "retry"
	// OpDLQ — публикация сообщения в dead-letter топик.
	OpDLQ = "dlq"
)

// Event — событие одной операции брокера.
//
// Событие получают наблюдатели (метрики, трейсинг, аудит), зарегистрированные
// через RegisterObserver. Драйверы шлют события на публикацию, обработку,
// повтор и DLQ.
type Event struct {
	// Broker — драйвер: "memory", "kafka", "nats" или "rabbitmq".
	Broker string
	// Topic — топик операции: для publish — топик публикации, для handle —
	// топик доставленного сообщения, для retry — retry-топик, для dlq — топик
	// dead-letter очереди.
	Topic string
	// Group — группа потребителя; у publish пуста.
	Group string
	// Op — операция: OpPublish, OpHandle, OpRetry или OpDLQ.
	Op string
	// Attempt — номер попытки: 0 — первая доставка. У события retry — номер
	// попытки, которая сейчас публикуется.
	Attempt int
	// Duration — длительность операции: для publish, handle и dlq — время
	// вызова, для retry — время переопубликации (в NATS повтор откладывает
	// сервер, поэтому там это запрошенная пауза до повторной доставки).
	Duration time.Duration
	// Err — ошибка операции; nil означает успех.
	Err error
}

// Observer получает события брокера. Вызов синхронный и происходит в
// горутине операции, поэтому Observe не должен блокировать надолго.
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

// RegisterObserver регистрирует глобального наблюдателя; вызывается модулями
// (например, web/metrics при Enable). nil игнорируется.
func RegisterObserver(o Observer) {
	if o == nil {
		return
	}
	observersMu.Lock()
	defer observersMu.Unlock()
	observers = append(observers, o)
}

// NotifyObservers рассылает событие зарегистрированным наблюдателям.
// Вызывается драйверами; паника наблюдателя не перехватывается.
func NotifyObservers(ctx context.Context, ev Event) {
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
