# Пакет `stream`

`import "github.com/baibeicha/flecta/stream"`

Ленивые fluent-цепочки над `iter.Seq` в стиле Java Stream. Потоки переиспользуемы по умолчанию (каждый терминальный метод заново запускает цепочку); `SingleUse()` делает поток одноразовым.

## Интерфейсы

### `Number`
```go
type Number interface {
	~int | ~int8 | ~int16 | ~int32 | ~int64 |
		~uint | ~uint8 | ~uint16 | ~uint32 | ~uint64 |
		~float32 | ~float64
}
```
Ограничение для числовых типов в `Summing`, `Averaging` и `Sum`.

## Типы

### `Stream[T any]`
```go
type Stream[T any] struct { /* неэкспортируемые поля */ }
```
Ленивая последовательность значений.

#### Конфигурация и ошибки
- `func (s Stream[T]) SingleUse() Stream[T]` — Делает поток одноразовым: повторный терминальный вызов паникует.
- `func (s Stream[T]) Parallel(workers int) Stream[T]` — Включает параллельную обработку для последующих `Map`, `Filter`, `ForEach` и `CollectWith` (если `Combine != nil`). Материализует вход.
- `func (s Stream[T]) Err() error` — Возвращает первую ошибку из `MapErr` последнего запуска.

#### Промежуточные операции
- `func (s Stream[T]) Filter(pred func(T) bool) Stream[T]` — Оставляет элементы, удовлетворяющие `pred`.
- `func (s Stream[T]) Map[U any](f func(T) U) Stream[U]` — Преобразует каждый элемент.
- `func (s Stream[T]) MapErr[U any](f func(T) (U, error)) Stream[U]` — Преобразует каждый элемент; останавливает цепочку при первой ошибке.
- `func (s Stream[T]) FlatMap[U any](f func(T) []U) Stream[U]` — Разворачивает каждый элемент в срез.
- `func (s Stream[T]) DistinctBy[K comparable](key func(T) K) Stream[T]` — Удаляет элементы с повторяющимся ключом (первый побеждает).
- `func (s Stream[T]) Sorted(cmp func(a, b T) int) Stream[T]` — Стабильно сортирует поток (материализует его).
- `func (s Stream[T]) Limit(n int) Stream[T]` — Ограничивает поток первыми `n` элементами.
- `func (s Stream[T]) Skip(n int) Stream[T]` — Пропускает первые `n` элементов.
- `func (s Stream[T]) Peek(f func(T)) Stream[T]` — Вызывает `f` для каждого проходящего элемента.
- `func (s Stream[T]) TakeWhile(pred func(T) bool) Stream[T]` — Отдаёт элементы, пока `pred` возвращает `true`.
- `func (s Stream[T]) DropWhile(pred func(T) bool) Stream[T]` — Пропускает элементы, пока `pred` возвращает `true`, затем отдаёт остальные.

#### Терминальные операции
- `func (s Stream[T]) Collect() []T` — Собирает элементы в срез.
- `func (s Stream[T]) CollectErr() ([]T, error)` — Собирает элементы и возвращает `s.Err()`.
- `func (s Stream[T]) CollectWith[A, R any](c Collector[T, A, R]) R` — Сворачивает поток коллектором `Collector`.
- `func (s Stream[T]) ForEach(f func(T))` — Вызывает `f` для каждого элемента.
- `func (s Stream[T]) ForEachErr(f func(T)) error` — Вызывает `f` для каждого элемента и возвращает `s.Err()`.
- `func (s Stream[T]) Count() int` — Возвращает количество элементов.
- `func (s Stream[T]) Any(pred func(T) bool) bool` — Проверяет, удовлетворяет ли хотя бы один элемент `pred`.
- `func (s Stream[T]) All(pred func(T) bool) bool` — Проверяет, удовлетворяют ли все элементы `pred`.
- `func (s Stream[T]) First() (T, bool)` — Возвращает первый элемент или `(zero, false)`, если поток пуст.
- `func (s Stream[T]) Reduce[U any](init U, f func(U, T) U) U` — Сворачивает элементы слева направо, начиная с `init`.
- `func (s Stream[T]) ToMap[K comparable, V any](key func(T) K, value func(T) V) map[K]V` — Собирает элементы в map.
- `func (s Stream[T]) GroupBy[K comparable](key func(T) K) map[K][]T` — Группирует элементы по ключу.

### `Collector[T, A, R any]`
```go
type Collector[T, A, R any] struct {
	Init       func() A
	Accumulate func(acc A, v T) A
	Combine    func(a, b A) A
	Finish     func(acc A) R
}
```
Описание свёртки потока. `Combine` используется для параллельного `CollectWith`; при `nil` свёртка выполняется последовательно.

### `Partition[T any]`
```go
type Partition[T any] struct {
	True  T
	False T
}
```
Результат `PartitioningBy` и `PartitioningByWith`.

## Функции

### Конструкторы и вспомогательные функции
- `func Of[T any](xs ...T) Stream[T]` — Создаёт поток из значений.
- `func From[T any](seq iter.Seq[T]) Stream[T]` — Создаёт поток из `iter.Seq`.
- `func Range(start, end int) Stream[int]` — Целые числа в диапазоне `[start, end)`.
- `func Distinct[T comparable](s Stream[T]) Stream[T]` — Удаляет дубликаты comparable-элементов.
- `func Join(s Stream[string], sep string) string` — Склеивает строковый поток через `sep`.
- `func Sum[T Number](s Stream[T]) T` — Суммирует числовой поток.

### Коллекторы
- `func ToList[T any]() Collector[T, *[]T, []T]` — Собирает срез.
- `func ToSet[T comparable]() Collector[T, map[T]struct{}, map[T]struct{}]` — Собирает множество.
- `func ToMap[T any, K comparable, V any](key func(T) K, value func(T) V) Collector[T, map[K]V, map[K]V]` — Собирает map (при дубликате ключа побеждает последнее значение).
- `func Joining(sep, prefix, suffix string) Collector[string, *strings.Builder, string]` — Склеивает строки: `prefix + s1 + sep + s2 + suffix`.
- `func JoiningBy[T any](sep, prefix, suffix string, f func(T) string) Collector[T, *strings.Builder, string]` — Преобразует элементы в строки и склеивает их.
- `func Counting[T any]() Collector[T, int, int]` — Считает элементы.
- `func Summing[T any, N Number](f func(T) N) Collector[T, N, N]` — Суммирует числовые значения, извлекаемые `f`.
- `func Averaging[T any, N Number](f func(T) N) Collector[T, avgState[N], float64]` — Вычисляет среднее арифметическое (0, если поток пуст).
- `func Reducing[T, A any](init A, f func(A, T) A) Collector[T, A, A]` — Последовательная свёртка.
- `func GroupingBy[T any, K comparable](key func(T) K) Collector[T, map[K][]T, map[K][]T]` — Группирует элементы по ключу.
- `func GroupingByWith[T any, K comparable, A, R any](key func(T) K, downstream Collector[T, A, R]) Collector[T, map[K]A, map[K]R]` — Группирует элементы по ключу и применяет `downstream` к каждой группе.
- `func PartitioningBy[T any](pred func(T) bool) Collector[T, Partition[*[]T], Partition[[]T]]` — Разделяет элементы по предикату `pred`.
- `func PartitioningByWith[T any, A, R any](pred func(T) bool, downstream Collector[T, A, R]) Collector[T, Partition[A], Partition[R]]` — Разделяет элементы по `pred` и применяет `downstream` к каждой части.
- `func Mapping[T, U, A, R any](f func(T) U, downstream Collector[U, A, R]) Collector[T, A, R]` — Адаптирует коллектор, преобразуя элементы перед аккумуляцией.
- `func Filtering[T, A, R any](pred func(T) bool, downstream Collector[T, A, R]) Collector[T, A, R]` — Адаптирует коллектор, фильтруя элементы перед аккумуляцией.
- `func CollectingAndThen[T, A, R, RR any](downstream Collector[T, A, R], after func(R) RR) Collector[T, A, RR]` — Применяет `after` к результату `downstream`.
- `func Teeing[T, A1, R1, A2, R2, R any](c1 Collector[T, A1, R1], c2 Collector[T, A2, R2], merge func(R1, R2) R) Collector[T, teeState[A1, A2], R]` — Передаёт элементы в `c1` и `c2` и объединяет их результаты через `merge`.
