# Package `stream`

`import "github.com/baibeicha/flecta/stream"`

Lazy fluent pipelines over `iter.Seq` in the style of Java Streams. Streams are reusable by default (each terminal operation re-runs the pipeline); `SingleUse()` makes a stream single-use.

## Interfaces

### `Number`
```go
type Number interface {
	~int | ~int8 | ~int16 | ~int32 | ~int64 |
		~uint | ~uint8 | ~uint16 | ~uint32 | ~uint64 |
		~float32 | ~float64
}
```
Constraint for numeric types used by `Summing`, `Averaging`, and `Sum`.

## Types

### `Stream[T any]`
```go
type Stream[T any] struct { /* unexported fields */ }
```
Lazy sequence of values.

#### Configuration & Error Methods
- `func (s Stream[T]) SingleUse() Stream[T]` — Marks the stream as single-use; a second terminal call panics.
- `func (s Stream[T]) Parallel(workers int) Stream[T]` — Enables parallel execution for subsequent `Map`, `Filter`, `ForEach`, and `CollectWith` (when `Combine != nil`). Materializes input.
- `func (s Stream[T]) Err() error` — Returns the first error recorded by `MapErr` during the last run.

#### Intermediate Operations
- `func (s Stream[T]) Filter(pred func(T) bool) Stream[T]` — Keeps elements matching `pred`.
- `func (s Stream[T]) Map[U any](f func(T) U) Stream[U]` — Transforms each element.
- `func (s Stream[T]) MapErr[U any](f func(T) (U, error)) Stream[U]` — Transforms each element; stops the pipeline on the first error.
- `func (s Stream[T]) FlatMap[U any](f func(T) []U) Stream[U]` — Flattens each element into a slice.
- `func (s Stream[T]) DistinctBy[K comparable](key func(T) K) Stream[T]` — Deduplicates elements by key (first wins).
- `func (s Stream[T]) Sorted(cmp func(a, b T) int) Stream[T]` — Sorts elements stably (materializes the stream).
- `func (s Stream[T]) Limit(n int) Stream[T]` — Truncates the stream to the first `n` elements.
- `func (s Stream[T]) Skip(n int) Stream[T]` — Skips the first `n` elements.
- `func (s Stream[T]) Peek(f func(T)) Stream[T]` — Invokes `f` on each element as it passes through.
- `func (s Stream[T]) TakeWhile(pred func(T) bool) Stream[T]` — Yields elements while `pred` returns `true`.
- `func (s Stream[T]) DropWhile(pred func(T) bool) Stream[T]` — Drops elements while `pred` returns `true`, then yields the rest.

#### Terminal Operations
- `func (s Stream[T]) Collect() []T` — Collects elements into a slice.
- `func (s Stream[T]) CollectErr() ([]T, error)` — Collects elements and returns `s.Err()`.
- `func (s Stream[T]) CollectWith[A, R any](c Collector[T, A, R]) R` — Reduces the stream using `Collector`.
- `func (s Stream[T]) ForEach(f func(T))` — Invokes `f` for each element.
- `func (s Stream[T]) ForEachErr(f func(T)) error` — Invokes `f` for each element and returns `s.Err()`.
- `func (s Stream[T]) Count() int` — Returns the number of elements.
- `func (s Stream[T]) Any(pred func(T) bool) bool` — Reports whether any element matches `pred`.
- `func (s Stream[T]) All(pred func(T) bool) bool` — Reports whether all elements match `pred`.
- `func (s Stream[T]) First() (T, bool)` — Returns the first element, or `(zero, false)` if empty.
- `func (s Stream[T]) Reduce[U any](init U, f func(U, T) U) U` — Folds elements left-to-right starting from `init`.
- `func (s Stream[T]) ToMap[K comparable, V any](key func(T) K, value func(T) V) map[K]V` — Collects elements into a map.
- `func (s Stream[T]) GroupBy[K comparable](key func(T) K) map[K][]T` — Groups elements by key.

### `Collector[T, A, R any]`
```go
type Collector[T, A, R any] struct {
	Init       func() A
	Accumulate func(acc A, v T) A
	Combine    func(a, b A) A
	Finish     func(acc A) R
}
```
Describes a mutable or immutable reduction of a stream. `Combine` is used for parallel `CollectWith`; if `nil`, reduction runs sequentially.

### `Partition[T any]`
```go
type Partition[T any] struct {
	True  T
	False T
}
```
Holds the two groups produced by `PartitioningBy` and `PartitioningByWith`.

## Functions

### Constructors & Helpers
- `func Of[T any](xs ...T) Stream[T]` — Creates a stream from values.
- `func From[T any](seq iter.Seq[T]) Stream[T]` — Creates a stream from an `iter.Seq`.
- `func Range(start, end int) Stream[int]` — Creates a stream of integers in `[start, end)`.
- `func Distinct[T comparable](s Stream[T]) Stream[T]` — Deduplicates comparable elements.
- `func Join(s Stream[string], sep string) string` — Joins a string stream with `sep`.
- `func Sum[T Number](s Stream[T]) T` — Sums a stream of numbers.

### Collectors
- `func ToList[T any]() Collector[T, *[]T, []T]` — Collects into a slice.
- `func ToSet[T comparable]() Collector[T, map[T]struct{}, map[T]struct{}]` — Collects into a set.
- `func ToMap[T any, K comparable, V any](key func(T) K, value func(T) V) Collector[T, map[K]V, map[K]V]` — Collects into a map (last value wins on duplicate keys).
- `func Joining(sep, prefix, suffix string) Collector[string, *strings.Builder, string]` — Joins strings as `prefix + s1 + sep + s2 + suffix`.
- `func JoiningBy[T any](sep, prefix, suffix string, f func(T) string) Collector[T, *strings.Builder, string]` — Maps elements to strings and joins them.
- `func Counting[T any]() Collector[T, int, int]` — Counts elements.
- `func Summing[T any, N Number](f func(T) N) Collector[T, N, N]` — Sums numeric values extracted by `f`.
- `func Averaging[T any, N Number](f func(T) N) Collector[T, avgState[N], float64]` — Computes the arithmetic mean (0 if empty).
- `func Reducing[T, A any](init A, f func(A, T) A) Collector[T, A, A]` — Sequential fold collector.
- `func GroupingBy[T any, K comparable](key func(T) K) Collector[T, map[K][]T, map[K][]T]` — Groups elements by key.
- `func GroupingByWith[T any, K comparable, A, R any](key func(T) K, downstream Collector[T, A, R]) Collector[T, map[K]A, map[K]R]` — Groups elements by key and reduces each group with `downstream`.
- `func PartitioningBy[T any](pred func(T) bool) Collector[T, Partition[*[]T], Partition[[]T]]` — Partitions elements by `pred`.
- `func PartitioningByWith[T any, A, R any](pred func(T) bool, downstream Collector[T, A, R]) Collector[T, Partition[A], Partition[R]]` — Partitions elements by `pred` and reduces each partition with `downstream`.
- `func Mapping[T, U, A, R any](f func(T) U, downstream Collector[U, A, R]) Collector[T, A, R]` — Adapts a collector by mapping elements before accumulation.
- `func Filtering[T, A, R any](pred func(T) bool, downstream Collector[T, A, R]) Collector[T, A, R]` — Adapts a collector by filtering elements before accumulation.
- `func CollectingAndThen[T, A, R, RR any](downstream Collector[T, A, R], after func(R) RR) Collector[T, A, RR]` — Applies `after` to the result of `downstream`.
- `func Teeing[T, A1, R1, A2, R2, R any](c1 Collector[T, A1, R1], c2 Collector[T, A2, R2], merge func(R1, R2) R) Collector[T, teeState[A1, A2], R]` — Feeds elements to both `c1` and `c2` and merges their results.
