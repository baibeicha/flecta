package broker_test

import (
	"context"
	"testing"

	"github.com/baibeicha/flecta/broker"
)

// BenchmarkMemoryPublishHandler — сквозной путь in-process брокера:
// Publish выбирает подписчика группы, кладёт сообщение в канал, воркер
// вызывает handler; цикл ждёт подтверждения обработки.
func BenchmarkMemoryPublishHandler(b *testing.B) {
	ctx := context.Background()
	mem := broker.NewMemory()

	done := make(chan struct{}, 1)
	sub, err := mem.Subscribe(ctx, "bench.topic", "bench-group", func(context.Context, broker.Message) error {
		done <- struct{}{}
		return nil
	}, broker.Buffer(256))
	if err != nil {
		b.Fatalf("subscribe: %v", err)
	}
	b.Cleanup(func() {
		_ = sub.Close()
		_ = mem.Close(context.Background())
	})

	msg := broker.Message{
		Topic:   "bench.topic",
		Key:     "bench-key",
		Body:    []byte(`{"id":1,"name":"bench"}`),
		Headers: map[string]string{"content-type": "application/json"},
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := mem.Publish(ctx, msg); err != nil {
			b.Fatalf("publish: %v", err)
		}
		<-done // ждём, пока воркер действительно вызвал handler
	}
}
