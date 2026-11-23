package events

import (
	"context"
	"errors"
)

// Publisher — типизированный публикатор события E.
//
// Это граница для моков: generic-метод шины не реализует интерфейс,
// поэтому адаптер собирается из method value инстанцированного метода.
type Publisher[E any] interface {
	Publish(ctx context.Context, e E) error
}

type publisherFunc[E any] func(context.Context, E) error

func (f publisherFunc[E]) Publish(ctx context.Context, e E) error { return f(ctx, e) }

// PublisherFor адаптирует шину к Publisher[E].
func PublisherFor[E any](b *Bus) Publisher[E] { return publisherFunc[E](b.Publish[E]) }

// Emitter — негенерик-граница публикации: реализуется *Bus, мокается в тестах.
type Emitter interface {
	Emit(ctx context.Context, e any) error
}

// Emit публикует типизированное событие через Emitter.
func Emit[E any](ctx context.Context, em Emitter, e E) error {
	if em == nil {
		return errors.New("events: nil emitter")
	}
	return em.Emit(ctx, e)
}
