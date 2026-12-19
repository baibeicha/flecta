package stream

import (
	"iter"
	"slices"
	"sync"
	"sync/atomic"
)

func workerCount(workers, n int) int {
	if workers < 1 {
		return 1
	}
	if workers > n {
		return n
	}
	return workers
}

// parallelMap применяет f в workers горутинах, сохраняя порядок.
func parallelMap[T, U any](seq iter.Seq[T], workers int, f func(T) U) iter.Seq[U] {
	return func(yield func(U) bool) {
		items := slices.Collect(seq)
		if len(items) == 0 {
			return
		}
		out := make([]U, len(items))
		n := workerCount(workers, len(items))

		runWorkers(n, len(items), func(i int) { out[i] = f(items[i]) })

		for _, v := range out {
			if !yield(v) {
				return
			}
		}
	}
}

// parallelFilter фильтрует в workers горутинах, сохраняя порядок.
func parallelFilter[T any](seq iter.Seq[T], workers int, pred func(T) bool) iter.Seq[T] {
	return func(yield func(T) bool) {
		items := slices.Collect(seq)
		if len(items) == 0 {
			return
		}
		keep := make([]bool, len(items))
		n := workerCount(workers, len(items))

		runWorkers(n, len(items), func(i int) { keep[i] = pred(items[i]) })

		for i, v := range items {
			if keep[i] && !yield(v) {
				return
			}
		}
	}
}

// parallelForEach вызывает f конкурентно (порядок не гарантируется).
func parallelForEach[T any](seq iter.Seq[T], workers int, f func(T)) {
	items := slices.Collect(seq)
	if len(items) == 0 {
		return
	}
	n := workerCount(workers, len(items))

	runWorkers(n, len(items), func(i int) { f(items[i]) })
}

// runWorkers joins all callbacks before propagating the first panic to the caller.
func runWorkers(n, size int, run func(int)) {
	var next atomic.Int64
	var stopped atomic.Bool
	var first any
	var wg sync.WaitGroup
	wg.Add(n)
	for w := 0; w < n; w++ {
		go func() {
			defer wg.Done()
			defer func() {
				if v := recover(); v != nil && !stopped.Swap(true) {
					first = v
				}
			}()
			for !stopped.Load() {
				i := int(next.Add(1) - 1)
				if i >= size {
					return
				}
				run(i)
			}
		}()
	}
	wg.Wait()
	if stopped.Load() {
		panic(first)
	}
}
