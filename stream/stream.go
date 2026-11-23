// Package stream — ленивые fluent-цепочки над iter.Seq в стиле Java Stream.
//
// Stream переиспользуемый: каждый терминальный метод (Collect, Count, …)
// заново запускает цепочку. SingleUse() делает поток одноразовым.
//
// Ошибки: MapErr останавливает цепочку при первой ошибке; после терминала
// ошибка доступна через Err(), а CollectErr/ForEachErr возвращают её сразу.
package stream

import (
	"iter"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
)

// Stream — ленивая последовательность значений.
type Stream[T any] struct {
	seq iter.Seq[T]
	st  *state
	par int
}

type state struct {
	single atomic.Bool
	used   atomic.Bool

	mu  sync.Mutex
	err error
}

// Of создаёт поток из значений.
func Of[T any](xs ...T) Stream[T] {
	return Stream[T]{
		seq: func(yield func(T) bool) {
			for _, v := range xs {
				if !yield(v) {
					return
				}
			}
		},
		st: &state{},
	}
}

// From создаёт поток из произвольной iter.Seq.
func From[T any](seq iter.Seq[T]) Stream[T] {
	return Stream[T]{seq: seq, st: &state{}}
}

// Range — целые числа [start, end).
func Range(start, end int) Stream[int] {
	return Stream[int]{
		seq: func(yield func(int) bool) {
			for i := start; i < end; i++ {
				if !yield(i) {
					return
				}
			}
		},
		st: &state{},
	}
}

// SingleUse делает поток одноразовым: повторный терминал паникует.
func (s Stream[T]) SingleUse() Stream[T] {
	if s.st != nil {
		s.st.single.Store(true)
	}
	return s
}

// Parallel включает параллельную обработку для последующих Map/Filter/ForEach.
// Параллельный оператор материализует вход (короткое замыкание не работает).
func (s Stream[T]) Parallel(workers int) Stream[T] {
	if workers > 1 {
		s.par = workers
	}
	return s
}

// Err — ошибка последнего запуска (из MapErr).
func (s Stream[T]) Err() error {
	if s.st == nil {
		return nil
	}
	s.st.mu.Lock()
	defer s.st.mu.Unlock()
	return s.st.err
}

func (s Stream[T]) begin() {
	if s.seq == nil {
		panic("stream: zero Stream (use Of or From)")
	}
	if s.st == nil {
		return
	}
	if s.st.single.Load() && s.st.used.Swap(true) {
		panic("stream: already consumed (SingleUse)")
	}
	s.st.mu.Lock()
	s.st.err = nil
	s.st.mu.Unlock()
}

// drain — внутренняя материализация без begin (для промежуточных операций).
func (s Stream[T]) drain() []T {
	out := make([]T, 0, 16)
	for v := range s.seq {
		out = append(out, v)
	}
	return out
}

func (s Stream[T]) fail(err error) {
	if s.st == nil || err == nil {
		return
	}
	s.st.mu.Lock()
	if s.st.err == nil {
		s.st.err = err
	}
	s.st.mu.Unlock()
}

func (s Stream[T]) wrap(seq iter.Seq[T]) Stream[T] {
	return Stream[T]{seq: seq, st: s.st, par: s.par}
}

// ─── промежуточные операции ───────────────────────────────────────────────

// Filter оставляет значения, удовлетворяющие предикату.
func (s Stream[T]) Filter(pred func(T) bool) Stream[T] {
	if pred == nil {
		panic("stream: nil Filter predicate")
	}
	seq := func(yield func(T) bool) {
		s.seq(func(v T) bool {
			if pred(v) {
				return yield(v)
			}
			return true
		})
	}
	if s.par > 1 {
		seq = parallelFilter(s.seq, s.par, pred)
	}
	return s.wrap(seq)
}

// Map преобразует каждый элемент.
func (s Stream[T]) Map[U any](f func(T) U) Stream[U] {
	if f == nil {
		panic("stream: nil Map func")
	}
	seq := func(yield func(U) bool) {
		s.seq(func(v T) bool { return yield(f(v)) })
	}
	if s.par > 1 {
		seq = parallelMap(s.seq, s.par, f)
	}
	return Stream[U]{seq: seq, st: s.st, par: s.par}
}

// MapErr как Map, но ошибка останавливает цепочку (см. Err/CollectErr).
func (s Stream[T]) MapErr[U any](f func(T) (U, error)) Stream[U] {
	if f == nil {
		panic("stream: nil MapErr func")
	}
	seq := func(yield func(U) bool) {
		s.seq(func(v T) bool {
			u, err := f(v)
			if err != nil {
				s.fail(err)
				return false
			}
			return yield(u)
		})
	}
	return Stream[U]{seq: seq, st: s.st, par: s.par}
}

// FlatMap разворачивает каждый элемент в срез.
func (s Stream[T]) FlatMap[U any](f func(T) []U) Stream[U] {
	if f == nil {
		panic("stream: nil FlatMap func")
	}
	return Stream[U]{seq: func(yield func(U) bool) {
		s.seq(func(v T) bool {
			for _, u := range f(v) {
				if !yield(u) {
					return false
				}
			}
			return true
		})
	}, st: s.st, par: s.par}
}

// DistinctBy удаляет элементы с повторяющимся ключом (первый побеждает).
func (s Stream[T]) DistinctBy[K comparable](key func(T) K) Stream[T] {
	if key == nil {
		panic("stream: nil DistinctBy key")
	}
	return s.wrap(func(yield func(T) bool) {
		seen := make(map[K]struct{})
		s.seq(func(v T) bool {
			k := key(v)
			if _, ok := seen[k]; ok {
				return true
			}
			seen[k] = struct{}{}
			return yield(v)
		})
	})
}

// Sorted сортирует поток (материализует его).
func (s Stream[T]) Sorted(cmp func(a, b T) int) Stream[T] {
	if cmp == nil {
		panic("stream: nil Sorted comparator")
	}
	return s.wrap(func(yield func(T) bool) {
		items := s.drain()
		slices.SortStableFunc(items, cmp)
		for _, v := range items {
			if !yield(v) {
				return
			}
		}
	})
}

// Limit ограничивает поток первыми n элементами.
func (s Stream[T]) Limit(n int) Stream[T] {
	if n <= 0 {
		return s.wrap(func(func(T) bool) {})
	}
	return s.wrap(func(yield func(T) bool) {
		count := 0
		s.seq(func(v T) bool {
			if count >= n {
				return false
			}
			count++
			return yield(v)
		})
	})
}

// Skip пропускает первые n элементов.
func (s Stream[T]) Skip(n int) Stream[T] {
	if n <= 0 {
		return s
	}
	return s.wrap(func(yield func(T) bool) {
		skipped := 0
		s.seq(func(v T) bool {
			if skipped < n {
				skipped++
				return true
			}
			return yield(v)
		})
	})
}

// Peek вызывает f для каждого элемента, не меняя поток.
func (s Stream[T]) Peek(f func(T)) Stream[T] {
	if f == nil {
		return s
	}
	return s.wrap(func(yield func(T) bool) {
		s.seq(func(v T) bool {
			f(v)
			return yield(v)
		})
	})
}

// TakeWhile берёт элементы, пока предикат истинен.
func (s Stream[T]) TakeWhile(pred func(T) bool) Stream[T] {
	return s.wrap(func(yield func(T) bool) {
		s.seq(func(v T) bool {
			if !pred(v) {
				return false
			}
			return yield(v)
		})
	})
}

// DropWhile пропускает элементы, пока предикат истинен.
func (s Stream[T]) DropWhile(pred func(T) bool) Stream[T] {
	return s.wrap(func(yield func(T) bool) {
		dropping := true
		s.seq(func(v T) bool {
			if dropping && pred(v) {
				return true
			}
			dropping = false
			return yield(v)
		})
	})
}

// ─── терминальные операции ────────────────────────────────────────────────

// Collect материализует поток.
func (s Stream[T]) Collect() []T {
	s.begin()
	out := make([]T, 0, 16)
	if s.seq != nil {
		for v := range s.seq {
			out = append(out, v)
		}
	}
	return out
}

// CollectErr материализует поток и возвращает ошибку MapErr.
func (s Stream[T]) CollectErr() ([]T, error) {
	out := s.Collect()
	return out, s.Err()
}

// ForEach применяет f к каждому элементу.
func (s Stream[T]) ForEach(f func(T)) {
	if f == nil {
		return
	}
	if s.par > 1 {
		s.begin()
		parallelForEach(s.seq, s.par, f)
		return
	}
	s.begin()
	for v := range s.seq {
		f(v)
	}
}

// ForEachErr как ForEach, но возвращает ошибку MapErr.
func (s Stream[T]) ForEachErr(f func(T)) error {
	s.ForEach(f)
	return s.Err()
}

// Count возвращает число элементов.
func (s Stream[T]) Count() int {
	s.begin()
	n := 0
	for range s.seq {
		n++
	}
	return n
}

// Any сообщает, есть ли элемент с предикатом.
func (s Stream[T]) Any(pred func(T) bool) bool {
	s.begin()
	for v := range s.seq {
		if pred(v) {
			return true
		}
	}
	return false
}

// All сообщает, все ли элементы удовлетворяют предикату.
func (s Stream[T]) All(pred func(T) bool) bool {
	s.begin()
	for v := range s.seq {
		if !pred(v) {
			return false
		}
	}
	return true
}

// First возвращает первый элемент.
func (s Stream[T]) First() (T, bool) {
	s.begin()
	for v := range s.seq {
		return v, true
	}
	var zero T
	return zero, false
}

// Reduce сворачивает поток.
func (s Stream[T]) Reduce[U any](init U, f func(U, T) U) U {
	s.begin()
	acc := init
	for v := range s.seq {
		acc = f(acc, v)
	}
	return acc
}

// ToMap собирает поток в map.
func (s Stream[T]) ToMap[K comparable, V any](key func(T) K, value func(T) V) map[K]V {
	s.begin()
	m := make(map[K]V)
	for v := range s.seq {
		m[key(v)] = value(v)
	}
	return m
}

// GroupBy группирует элементы по ключу.
func (s Stream[T]) GroupBy[K comparable](key func(T) K) map[K][]T {
	s.begin()
	m := make(map[K][]T)
	for v := range s.seq {
		k := key(v)
		m[k] = append(m[k], v)
	}
	return m
}

// ─── free-функции там, где нужен constraint на T ──────────────────────────

// Distinct удаляет повторяющиеся элементы (T comparable).
func Distinct[T comparable](s Stream[T]) Stream[T] {
	return s.DistinctBy(func(v T) T { return v })
}

// Join склеивает строковый поток.
func Join(s Stream[string], sep string) string {
	return strings.Join(s.Collect(), sep)
}

// Sum суммирует числа.
func Sum[T ~int | ~int8 | ~int16 | ~int32 | ~int64 |
	~uint | ~uint8 | ~uint16 | ~uint32 | ~uint64 |
	~float32 | ~float64](s Stream[T]) T {
	var sum T
	for _, v := range s.Collect() {
		sum += v
	}
	return sum
}
