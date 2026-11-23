package stream

import (
	"iter"
	"slices"
	"sync"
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

		jobs := make(chan int)
		var wg sync.WaitGroup
		wg.Add(n)
		for w := 0; w < n; w++ {
			go func() {
				defer wg.Done()
				for i := range jobs {
					out[i] = f(items[i])
				}
			}()
		}
		for i := range items {
			jobs <- i
		}
		close(jobs)
		wg.Wait()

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

		jobs := make(chan int)
		var wg sync.WaitGroup
		wg.Add(n)
		for w := 0; w < n; w++ {
			go func() {
				defer wg.Done()
				for i := range jobs {
					keep[i] = pred(items[i])
				}
			}()
		}
		for i := range items {
			jobs <- i
		}
		close(jobs)
		wg.Wait()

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

	jobs := make(chan T)
	var wg sync.WaitGroup
	wg.Add(n)
	for w := 0; w < n; w++ {
		go func() {
			defer wg.Done()
			for v := range jobs {
				f(v)
			}
		}()
	}
	for _, v := range items {
		jobs <- v
	}
	close(jobs)
	wg.Wait()
}
