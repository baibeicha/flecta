package memory_test

import (
	"context"
	"testing"
	"time"

	"github.com/baibeicha/flecta/cache/memory"
)

// benchPayloadSize — размер значения в бенчмарках Get/Set: типичный
// сериализованный ответ, а не один байт, потому что и Get, и Set копируют
// значение.
const benchPayloadSize = 256

// BenchmarkMemoryGet — чтение существующего ключа: блокировка, поиск в map,
// проверка TTL, MoveToFront в LRU и копия значения.
func BenchmarkMemoryGet(b *testing.B) {
	ctx := context.Background()
	c := memory.New(&memory.Section{MaxEntries: 10_000, DefaultTTL: time.Minute})
	payload := make([]byte, benchPayloadSize)
	if err := c.Set(ctx, "bench:key", payload, time.Minute); err != nil {
		b.Fatalf("set: %v", err)
	}

	b.ReportAllocs()
	b.SetBytes(benchPayloadSize)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		raw, ok, err := c.Get(ctx, "bench:key")
		if err != nil || !ok {
			b.Fatalf("get: ok=%v err=%v", ok, err)
		}
		if len(raw) != benchPayloadSize {
			b.Fatalf("len = %d, want %d", len(raw), benchPayloadSize)
		}
	}
}

// BenchmarkMemorySet — запись существующего ключа: блокировка, копия
// значения, продление TTL и MoveToFront.
func BenchmarkMemorySet(b *testing.B) {
	ctx := context.Background()
	c := memory.New(&memory.Section{MaxEntries: 10_000, DefaultTTL: time.Minute})
	payload := make([]byte, benchPayloadSize)

	b.ReportAllocs()
	b.SetBytes(benchPayloadSize)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := c.Set(ctx, "bench:key", payload, time.Minute); err != nil {
			b.Fatalf("set: %v", err)
		}
	}
}
