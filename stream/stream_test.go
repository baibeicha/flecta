package stream_test

import (
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/baibeicha/flecta/stream"
)

func TestMapFilterChain(t *testing.T) {
	got := stream.Of(1, 2, 3, 4, 5, 6).
		Filter(func(v int) bool { return v%2 == 0 }).
		Map(func(v int) string { return fmt.Sprintf("<%d>", v) }).
		Collect()

	want := []string{"<2>", "<4>", "<6>"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestLaziness(t *testing.T) {
	calls := 0
	s := stream.Of(1, 2, 3).Map(func(v int) int {
		calls++
		return v * 2
	})
	if calls != 0 {
		t.Fatalf("map must be lazy, calls=%d", calls)
	}
	if got := s.Collect(); len(got) != 3 {
		t.Fatalf("collect: %v", got)
	}
	if calls != 3 {
		t.Fatalf("calls=%d", calls)
	}
}

func TestReusable(t *testing.T) {
	s := stream.Of(1, 2, 3).Map(func(v int) int { return v + 1 })

	a := s.Collect()
	b := s.Collect()
	if !slices.Equal(a, b) || !slices.Equal(a, []int{2, 3, 4}) {
		t.Fatalf("reuse: %v %v", a, b)
	}
}

func TestSingleUse(t *testing.T) {
	s := stream.Of(1, 2, 3).SingleUse()
	if got := s.Collect(); len(got) != 3 {
		t.Fatalf("first: %v", got)
	}

	defer func() {
		if r := recover(); r == nil {
			t.Fatal("second terminal must panic")
		}
	}()
	s.Collect()
}

func TestMapErr(t *testing.T) {
	boom := errors.New("boom")
	s := stream.Of(1, 2, 3, 4).MapErr(func(v int) (int, error) {
		if v == 3 {
			return 0, boom
		}
		return v * 10, nil
	})

	got, err := s.CollectErr()
	if !errors.Is(err, boom) {
		t.Fatalf("err: %v", err)
	}
	if !slices.Equal(got, []int{10, 20}) {
		t.Fatalf("got %v", got)
	}
	if !errors.Is(s.Err(), boom) {
		t.Fatalf("Err(): %v", s.Err())
	}

	// повторный запуск сбрасывает ошибку и снова упирается в неё
	got2, err2 := s.CollectErr()
	if !errors.Is(err2, boom) || !slices.Equal(got2, []int{10, 20}) {
		t.Fatalf("re-run: %v %v", got2, err2)
	}
}

func TestShortCircuit(t *testing.T) {
	seen := 0
	got := stream.Range(0, 1_000_000).
		Peek(func(int) { seen++ }).
		Limit(3).
		Collect()
	if !slices.Equal(got, []int{0, 1, 2}) {
		t.Fatalf("got %v", got)
	}
	if seen != 4 { // upstream успевает отдать один лишний элемент
		t.Fatalf("peek calls=%d", seen)
	}

	first, ok := stream.Of(7, 8, 9).First()
	if !ok || first != 7 {
		t.Fatalf("first: %v %v", first, ok)
	}
	if !stream.Of(1, 2, 3).Any(func(v int) bool { return v == 2 }) {
		t.Fatal("any")
	}
	if stream.Of(1, 2, 3).All(func(v int) bool { return v < 3 }) {
		t.Fatal("all must be false")
	}
}

func TestTransformations(t *testing.T) {
	flat := stream.Of([]int{1, 2}, []int{3}).FlatMap(func(v []int) []int { return v }).Collect()
	if !slices.Equal(flat, []int{1, 2, 3}) {
		t.Fatalf("flat: %v", flat)
	}

	distinct := stream.Distinct(stream.Of(1, 1, 2, 3, 2)).Collect()
	if !slices.Equal(distinct, []int{1, 2, 3}) {
		t.Fatalf("distinct: %v", distinct)
	}

	byLen := stream.Of("a", "bb", "cc", "d").DistinctBy(func(s string) int { return len(s) }).Collect()
	if !slices.Equal(byLen, []string{"a", "bb"}) {
		t.Fatalf("distinctBy: %v", byLen)
	}

	sorted := stream.Of(3, 1, 2).Sorted(func(a, b int) int { return a - b }).Collect()
	if !slices.Equal(sorted, []int{1, 2, 3}) {
		t.Fatalf("sorted: %v", sorted)
	}

	taken := stream.Of(1, 2, 3, 4, 1).TakeWhile(func(v int) bool { return v < 4 }).Collect()
	if !slices.Equal(taken, []int{1, 2, 3}) {
		t.Fatalf("takeWhile: %v", taken)
	}

	dropped := stream.Of(1, 2, 3, 4).DropWhile(func(v int) bool { return v < 3 }).Collect()
	if !slices.Equal(dropped, []int{3, 4}) {
		t.Fatalf("dropWhile: %v", dropped)
	}

	skipped := stream.Of(1, 2, 3, 4).Skip(2).Collect()
	if !slices.Equal(skipped, []int{3, 4}) {
		t.Fatalf("skip: %v", skipped)
	}
}

func TestTerminals(t *testing.T) {
	words := stream.Of("a", "bb", "cc")

	if got := stream.Join(words, ","); got != "a,bb,cc" {
		t.Fatalf("join: %q", got)
	}
	if got := stream.Sum(stream.Of(1, 2, 3)); got != 6 {
		t.Fatalf("sum: %d", got)
	}
	if got := words.Count(); got != 3 {
		t.Fatalf("count: %d", got)
	}

	m := words.ToMap(func(s string) int { return len(s) }, func(s string) string { return s })
	if m[2] != "cc" {
		t.Fatalf("toMap: %v", m)
	}

	groups := stream.Of("a", "bb", "cc").GroupBy(func(s string) int { return len(s) })
	if len(groups[2]) != 2 {
		t.Fatalf("groupBy: %v", groups)
	}

	total := stream.Of(1, 2, 3).Reduce(0, func(acc, v int) int { return acc + v })
	if total != 6 {
		t.Fatalf("reduce: %d", total)
	}

	var seen []int
	stream.Of(1, 2, 3).ForEach(func(v int) { seen = append(seen, v) })
	if !slices.Equal(seen, []int{1, 2, 3}) {
		t.Fatalf("forEach: %v", seen)
	}
}

func TestParallelOrdered(t *testing.T) {
	seq := stream.Of(1, 2, 3, 4, 5, 6, 7, 8)

	par := seq.Parallel(4).
		Map(func(v int) int { return v * 10 }).
		Filter(func(v int) bool { return v%20 == 0 }).
		Collect()

	want := []int{20, 40, 60, 80}
	if !slices.Equal(par, want) {
		t.Fatalf("parallel: %v", par)
	}
}

func TestParallelForEach(t *testing.T) {
	const n = 200
	var (
		mu   sync.Mutex
		seen = make(map[int]int)
	)
	stream.Range(1, n+1).Parallel(8).ForEach(func(v int) {
		mu.Lock()
		seen[v]++
		mu.Unlock()
	})
	if len(seen) != n {
		t.Fatalf("seen=%d", len(seen))
	}
	for v, c := range seen {
		if c != 1 {
			t.Fatalf("value %d seen %d times", v, c)
		}
	}
}

func TestParallelMoreWorkersThanItems(t *testing.T) {
	got := stream.Of(1, 2).Parallel(50).Map(func(v int) int { return v + 1 }).Collect()
	if !slices.Equal(got, []int{2, 3}) {
		t.Fatalf("got %v", got)
	}
}

func TestFrom(t *testing.T) {
	seq := func(yield func(int) bool) {
		for i := 0; i < 3; i++ {
			if !yield(i) {
				return
			}
		}
	}
	if got := stream.From(seq).Collect(); !slices.Equal(got, []int{0, 1, 2}) {
		t.Fatalf("from: %v", got)
	}
}

func BenchmarkFilterMapStream(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = stream.Range(0, 1000).
			Filter(func(v int) bool { return v%2 == 0 }).
			Map(func(v int) int { return v * 2 }).
			Collect()
	}
}

func BenchmarkFilterMapLoop(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		out := make([]int, 0, 500)
		for v := 0; v < 1000; v++ {
			if v%2 != 0 {
				continue
			}
			out = append(out, v*2)
		}
		_ = out
	}
}

func TestParallelPanicCaller(t *testing.T) {
	for _, op := range []string{"map", "filter", "each"} {
		t.Run(op, func(t *testing.T) {
			defer func() {
				if recover() != "boom" {
					t.Fatal("missing caller panic")
				}
			}()
			s := stream.Range(0, 100).Parallel(2)
			switch op {
			case "map":
				s.Map(func(int) int { panic("boom") }).Collect()
			case "filter":
				s.Filter(func(int) bool { panic("boom") }).Collect()
			default:
				s.ForEach(func(int) { panic("boom") })
			}
		})
	}
}
