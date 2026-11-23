package stream

import (
	"slices"
	"strings"
)

// Number — числовые типы для Summing/Averaging/Sum.
type Number interface {
	~int | ~int8 | ~int16 | ~int32 | ~int64 |
		~uint | ~uint8 | ~uint16 | ~uint32 | ~uint64 |
		~float32 | ~float64
}

// Collector описывает свёртку потока в результат (Java Collectors).
//
// A — внутренний аккумулятор, R — результат. Accumulate возвращает
// аккумулятор, чтобы работали как мутабельные (срезы/map), так и
// иммутабельные (числа) аккумуляторы. Combine нужен для параллельного
// CollectWith; без него коллектор выполняется последовательно.
type Collector[T, A, R any] struct {
	Init       func() A
	Accumulate func(acc A, v T) A
	Combine    func(a, b A) A
	Finish     func(acc A) R
}

// CollectWith сворачивает поток коллектором c.
func (s Stream[T]) CollectWith[A, R any](c Collector[T, A, R]) R {
	s.begin()

	if s.par > 1 && c.Combine != nil {
		items := slices.Collect(s.seq)
		if len(items) == 0 {
			return c.Finish(c.Init())
		}
		workers := workerCount(s.par, len(items))
		accs := make([]A, workers)
		chunk := (len(items) + workers - 1) / workers

		for w := 0; w < workers; w++ {
			lo := w * chunk
			if lo >= len(items) {
				accs[w] = c.Init()
				continue
			}
			hi := min(lo+chunk, len(items))
			acc := c.Init()
			for _, v := range items[lo:hi] {
				acc = c.Accumulate(acc, v)
			}
			accs[w] = acc
		}

		acc := accs[0]
		for _, other := range accs[1:] {
			acc = c.Combine(acc, other)
		}
		return c.Finish(acc)
	}

	acc := c.Init()
	for v := range s.seq {
		acc = c.Accumulate(acc, v)
	}
	return c.Finish(acc)
}

// ─── базовые коллекторы ───────────────────────────────────────────────────

// ToList собирает срез.
func ToList[T any]() Collector[T, *[]T, []T] {
	return Collector[T, *[]T, []T]{
		Init: func() *[]T {
			out := make([]T, 0, 16)
			return &out
		},
		Accumulate: func(acc *[]T, v T) *[]T {
			*acc = append(*acc, v)
			return acc
		},
		Combine: func(a, b *[]T) *[]T {
			*a = append(*a, *b...)
			return a
		},
		Finish: func(acc *[]T) []T { return *acc },
	}
}

// ToSet собирает множество.
func ToSet[T comparable]() Collector[T, map[T]struct{}, map[T]struct{}] {
	return Collector[T, map[T]struct{}, map[T]struct{}]{
		Init: func() map[T]struct{} { return make(map[T]struct{}) },
		Accumulate: func(acc map[T]struct{}, v T) map[T]struct{} {
			acc[v] = struct{}{}
			return acc
		},
		Combine: func(a, b map[T]struct{}) map[T]struct{} {
			for k := range b {
				a[k] = struct{}{}
			}
			return a
		},
		Finish: func(acc map[T]struct{}) map[T]struct{} { return acc },
	}
}

// ToMap собирает map (повторяющийся ключ — последнее значение).
func ToMap[T any, K comparable, V any](key func(T) K, value func(T) V) Collector[T, map[K]V, map[K]V] {
	return Collector[T, map[K]V, map[K]V]{
		Init: func() map[K]V { return make(map[K]V) },
		Accumulate: func(acc map[K]V, v T) map[K]V {
			acc[key(v)] = value(v)
			return acc
		},
		Combine: func(a, b map[K]V) map[K]V {
			for k, v := range b {
				a[k] = v
			}
			return a
		},
		Finish: func(acc map[K]V) map[K]V { return acc },
	}
}

// Joining склеивает строки: prefix + s1 + sep + s2 + suffix.
func Joining(sep, prefix, suffix string) Collector[string, *strings.Builder, string] {
	return Collector[string, *strings.Builder, string]{
		Init: func() *strings.Builder { return &strings.Builder{} },
		Accumulate: func(acc *strings.Builder, v string) *strings.Builder {
			if acc.Len() > 0 {
				acc.WriteString(sep)
			}
			acc.WriteString(v)
			return acc
		},
		Combine: func(a, b *strings.Builder) *strings.Builder {
			if b.Len() > 0 {
				if a.Len() > 0 {
					a.WriteString(sep)
				}
				a.WriteString(b.String())
			}
			return a
		},
		Finish: func(acc *strings.Builder) string {
			return prefix + acc.String() + suffix
		},
	}
}

// JoiningBy склеивает строковое представление элементов.
func JoiningBy[T any](sep, prefix, suffix string, f func(T) string) Collector[T, *strings.Builder, string] {
	return Mapping(f, Joining(sep, prefix, suffix))
}

// Counting считает элементы.
func Counting[T any]() Collector[T, int, int] {
	return Collector[T, int, int]{
		Init:       func() int { return 0 },
		Accumulate: func(acc int, _ T) int { return acc + 1 },
		Combine:    func(a, b int) int { return a + b },
		Finish:     func(acc int) int { return acc },
	}
}

// Summing суммирует числовое значение элемента.
func Summing[T any, N Number](f func(T) N) Collector[T, N, N] {
	return Collector[T, N, N]{
		Init:       func() N { var zero N; return zero },
		Accumulate: func(acc N, v T) N { return acc + f(v) },
		Combine:    func(a, b N) N { return a + b },
		Finish:     func(acc N) N { return acc },
	}
}

type avgState[N Number] struct {
	sum N
	n   int
}

// Averaging считает среднее.
func Averaging[T any, N Number](f func(T) N) Collector[T, avgState[N], float64] {
	return Collector[T, avgState[N], float64]{
		Init: func() avgState[N] { return avgState[N]{} },
		Accumulate: func(acc avgState[N], v T) avgState[N] {
			acc.sum += f(v)
			acc.n++
			return acc
		},
		Combine: func(a, b avgState[N]) avgState[N] {
			return avgState[N]{sum: a.sum + b.sum, n: a.n + b.n}
		},
		Finish: func(acc avgState[N]) float64 {
			if acc.n == 0 {
				return 0
			}
			return float64(acc.sum) / float64(acc.n)
		},
	}
}

// Reducing сворачивает элементы функцией (последовательно; Combine нет).
func Reducing[T, A any](init A, f func(A, T) A) Collector[T, A, A] {
	return Collector[T, A, A]{
		Init:       func() A { return init },
		Accumulate: f,
		Finish:     func(acc A) A { return acc },
	}
}

// ─── группировка и партиционирование ──────────────────────────────────────

// GroupingBy группирует элементы по ключу.
func GroupingBy[T any, K comparable](key func(T) K) Collector[T, map[K][]T, map[K][]T] {
	return Collector[T, map[K][]T, map[K][]T]{
		Init: func() map[K][]T { return make(map[K][]T) },
		Accumulate: func(acc map[K][]T, v T) map[K][]T {
			k := key(v)
			acc[k] = append(acc[k], v)
			return acc
		},
		Combine: func(a, b map[K][]T) map[K][]T {
			for k, vals := range b {
				a[k] = append(a[k], vals...)
			}
			return a
		},
		Finish: func(acc map[K][]T) map[K][]T { return acc },
	}
}

// GroupingByWith группирует с downstream-коллектором.
func GroupingByWith[T any, K comparable, A, R any](
	key func(T) K,
	downstream Collector[T, A, R],
) Collector[T, map[K]A, map[K]R] {
	c := Collector[T, map[K]A, map[K]R]{
		Init: func() map[K]A { return make(map[K]A) },
		Accumulate: func(acc map[K]A, v T) map[K]A {
			k := key(v)
			sub, ok := acc[k]
			if !ok {
				sub = downstream.Init()
			}
			acc[k] = downstream.Accumulate(sub, v)
			return acc
		},
		Finish: func(acc map[K]A) map[K]R {
			out := make(map[K]R, len(acc))
			for k, sub := range acc {
				out[k] = downstream.Finish(sub)
			}
			return out
		},
	}
	if downstream.Combine != nil {
		c.Combine = func(a, b map[K]A) map[K]A {
			for k, sub := range b {
				if existing, ok := a[k]; ok {
					a[k] = downstream.Combine(existing, sub)
				} else {
					a[k] = sub
				}
			}
			return a
		}
	}
	return c
}

// Partition — результат PartitioningBy.
type Partition[A any] struct {
	True  A
	False A
}

// PartitioningBy делит элементы по предикату.
func PartitioningBy[T any](pred func(T) bool) Collector[T, Partition[*[]T], Partition[[]T]] {
	return PartitioningByWith(pred, ToList[T]())
}

// PartitioningByWith делит элементы с downstream-коллектором.
func PartitioningByWith[T any, A, R any](
	pred func(T) bool,
	downstream Collector[T, A, R],
) Collector[T, Partition[A], Partition[R]] {
	c := Collector[T, Partition[A], Partition[R]]{
		Init: func() Partition[A] {
			return Partition[A]{True: downstream.Init(), False: downstream.Init()}
		},
		Accumulate: func(acc Partition[A], v T) Partition[A] {
			if pred(v) {
				acc.True = downstream.Accumulate(acc.True, v)
			} else {
				acc.False = downstream.Accumulate(acc.False, v)
			}
			return acc
		},
		Finish: func(acc Partition[A]) Partition[R] {
			return Partition[R]{
				True:  downstream.Finish(acc.True),
				False: downstream.Finish(acc.False),
			}
		},
	}
	if downstream.Combine != nil {
		c.Combine = func(a, b Partition[A]) Partition[A] {
			return Partition[A]{
				True:  downstream.Combine(a.True, b.True),
				False: downstream.Combine(a.False, b.False),
			}
		}
	}
	return c
}

// ─── адаптеры-коллекторы ──────────────────────────────────────────────────

// Mapping применяет f перед downstream-коллектором.
func Mapping[T, U, A, R any](f func(T) U, downstream Collector[U, A, R]) Collector[T, A, R] {
	return Collector[T, A, R]{
		Init: downstream.Init,
		Accumulate: func(acc A, v T) A {
			return downstream.Accumulate(acc, f(v))
		},
		Combine: downstream.Combine,
		Finish:  downstream.Finish,
	}
}

// Filtering пропускает элементы через предикат перед downstream.
func Filtering[T, A, R any](pred func(T) bool, downstream Collector[T, A, R]) Collector[T, A, R] {
	return Collector[T, A, R]{
		Init: downstream.Init,
		Accumulate: func(acc A, v T) A {
			if pred(v) {
				return downstream.Accumulate(acc, v)
			}
			return acc
		},
		Combine: downstream.Combine,
		Finish:  downstream.Finish,
	}
}

// CollectingAndThen применяет after к результату downstream.
func CollectingAndThen[T, A, R, RR any](downstream Collector[T, A, R], after func(R) RR) Collector[T, A, RR] {
	return Collector[T, A, RR]{
		Init:       downstream.Init,
		Accumulate: downstream.Accumulate,
		Combine:    downstream.Combine,
		Finish: func(acc A) RR {
			return after(downstream.Finish(acc))
		},
	}
}

// Tee — аккумулятор Teeing.
type Tee[A1, A2 any] struct {
	First  A1
	Second A2
}

// Teeing применяет два коллектора и объединяет результаты.
func Teeing[T, A1, R1, A2, R2, R any](
	first Collector[T, A1, R1],
	second Collector[T, A2, R2],
	merge func(R1, R2) R,
) Collector[T, Tee[A1, A2], R] {
	c := Collector[T, Tee[A1, A2], R]{
		Init: func() Tee[A1, A2] {
			return Tee[A1, A2]{First: first.Init(), Second: second.Init()}
		},
		Accumulate: func(acc Tee[A1, A2], v T) Tee[A1, A2] {
			acc.First = first.Accumulate(acc.First, v)
			acc.Second = second.Accumulate(acc.Second, v)
			return acc
		},
		Finish: func(acc Tee[A1, A2]) R {
			return merge(first.Finish(acc.First), second.Finish(acc.Second))
		},
	}
	if first.Combine != nil && second.Combine != nil {
		c.Combine = func(a, b Tee[A1, A2]) Tee[A1, A2] {
			return Tee[A1, A2]{
				First:  first.Combine(a.First, b.First),
				Second: second.Combine(a.Second, b.Second),
			}
		}
	}
	return c
}
