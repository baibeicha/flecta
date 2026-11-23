package di_test

import (
	"context"
	"testing"

	"github.com/baibeicha/flecta/di"
)

// ─── фикстура: 20 компонентов, связанных цепочкой зависимостей ─────────────
//
// Цепочка C1 ← C2 ← … ← C20 даёт топологическую сортировку глубины 20 и
// 20 вызовов конструкторов через reflect: Build выполняет реальную работу,
// а не только обход пустого графа.

type (
	benchC1  struct{ n int }
	benchC2  struct{ n int }
	benchC3  struct{ n int }
	benchC4  struct{ n int }
	benchC5  struct{ n int }
	benchC6  struct{ n int }
	benchC7  struct{ n int }
	benchC8  struct{ n int }
	benchC9  struct{ n int }
	benchC10 struct{ n int }
	benchC11 struct{ n int }
	benchC12 struct{ n int }
	benchC13 struct{ n int }
	benchC14 struct{ n int }
	benchC15 struct{ n int }
	benchC16 struct{ n int }
	benchC17 struct{ n int }
	benchC18 struct{ n int }
	benchC19 struct{ n int }
	benchC20 struct{ n int }
)

func newBenchC1() *benchC1 { return &benchC1{n: 1} }

func newBenchC2(c *benchC1) *benchC2 { return &benchC2{n: c.n + 1} }

func newBenchC3(c *benchC2) *benchC3 { return &benchC3{n: c.n + 1} }

func newBenchC4(c *benchC3) *benchC4 { return &benchC4{n: c.n + 1} }

func newBenchC5(c *benchC4) *benchC5 { return &benchC5{n: c.n + 1} }

func newBenchC6(c *benchC5) *benchC6 { return &benchC6{n: c.n + 1} }

func newBenchC7(c *benchC6) *benchC7 { return &benchC7{n: c.n + 1} }

func newBenchC8(c *benchC7) *benchC8 { return &benchC8{n: c.n + 1} }

func newBenchC9(c *benchC8) *benchC9 { return &benchC9{n: c.n + 1} }

func newBenchC10(c *benchC9) *benchC10 { return &benchC10{n: c.n + 1} }

func newBenchC11(c *benchC10) *benchC11 { return &benchC11{n: c.n + 1} }

func newBenchC12(c *benchC11) *benchC12 { return &benchC12{n: c.n + 1} }

func newBenchC13(c *benchC12) *benchC13 { return &benchC13{n: c.n + 1} }

func newBenchC14(c *benchC13) *benchC14 { return &benchC14{n: c.n + 1} }

func newBenchC15(c *benchC14) *benchC15 { return &benchC15{n: c.n + 1} }

func newBenchC16(c *benchC15) *benchC16 { return &benchC16{n: c.n + 1} }

func newBenchC17(c *benchC16) *benchC17 { return &benchC17{n: c.n + 1} }

func newBenchC18(c *benchC17) *benchC18 { return &benchC18{n: c.n + 1} }

func newBenchC19(c *benchC18) *benchC19 { return &benchC19{n: c.n + 1} }

func newBenchC20(c *benchC19) *benchC20 { return &benchC20{n: c.n + 1} }

// benchProviders возвращает 20 определений в порядке, обратном топологии:
// Build обязан отсортировать их самостоятельно.
func benchProviders() []di.Provider {
	return []di.Provider{
		{Ctor: newBenchC20},
		{Ctor: newBenchC19},
		{Ctor: newBenchC18},
		{Ctor: newBenchC17},
		{Ctor: newBenchC16},
		{Ctor: newBenchC15},
		{Ctor: newBenchC14},
		{Ctor: newBenchC13},
		{Ctor: newBenchC12},
		{Ctor: newBenchC11},
		{Ctor: newBenchC10},
		{Ctor: newBenchC9},
		{Ctor: newBenchC8},
		{Ctor: newBenchC7},
		{Ctor: newBenchC6},
		{Ctor: newBenchC5},
		{Ctor: newBenchC4},
		{Ctor: newBenchC3},
		{Ctor: newBenchC2},
		{Ctor: newBenchC1},
	}
}

// buildBenchContainer собирает контейнер из 20 компонентов вне таймера
// бенчмарка и проверяет, что он разрешается.
func buildBenchContainer(b *testing.B) *di.Container {
	b.Helper()
	c := di.New()
	for _, p := range benchProviders() {
		if err := c.Provide(p); err != nil {
			b.Fatalf("provide: %v", err)
		}
	}
	if err := c.Build(context.Background()); err != nil {
		b.Fatalf("build: %v", err)
	}
	if _, err := c.Resolve[*benchC20](); err != nil {
		b.Fatalf("resolve after build: %v", err)
	}
	return c
}

// BenchmarkDIBuild20Components — полная сборка контейнера: New, 20×Provide
// (компиляция конструкторов через reflect) и Build (топосортировка + 20
// вызовов конструкторов).
func BenchmarkDIBuild20Components(b *testing.B) {
	providers := benchProviders()
	ctx := context.Background()

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		c := di.New()
		for _, p := range providers {
			if err := c.Provide(p); err != nil {
				b.Fatalf("provide: %v", err)
			}
		}
		if err := c.Build(ctx); err != nil {
			b.Fatalf("build: %v", err)
		}
	}
}

// BenchmarkDIResolve — резолв построенного компонента по точному ключу:
// поиск в map, проверка scoped и приведение через reflect.
func BenchmarkDIResolve(b *testing.B) {
	c := buildBenchContainer(b)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := c.Resolve[*benchC20](); err != nil {
			b.Fatalf("resolve: %v", err)
		}
	}
}
