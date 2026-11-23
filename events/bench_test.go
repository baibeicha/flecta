package events_test

import (
	"context"
	"testing"

	"github.com/baibeicha/flecta/events"
)

// benchEvent — отдельный тип события, чтобы бенчмарк не пересекался с
// подписками из юнит-тестов пакета.
type benchEvent struct{ N int }

// BenchmarkPublishSync10Subscribers — синхронная публикация события, которое
// обрабатывают 10 подписчиков: матчинг по типу, сортировка по приоритету,
// обёртка middleware и вызов каждого обработчика в горутине публикатора.
func BenchmarkPublishSync10Subscribers(b *testing.B) {
	bus := events.New()
	b.Cleanup(func() { _ = bus.Shutdown(context.Background()) })

	hits := 0
	for i := 0; i < 10; i++ {
		if _, err := bus.Subscribe(func(context.Context, benchEvent) error {
			hits++
			return nil
		}); err != nil {
			b.Fatalf("subscribe: %v", err)
		}
	}

	ctx := context.Background()
	ev := benchEvent{N: 1}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := bus.Publish(ctx, ev); err != nil {
			b.Fatalf("publish: %v", err)
		}
	}
	b.StopTimer()

	// Синхронная доставка обязана была вызвать всех 10 подписчиков.
	if want := 10 * b.N; hits != want {
		b.Fatalf("handler calls = %d, want %d", hits, want)
	}
}
