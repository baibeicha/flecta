package discovery

import (
	"math/rand/v2"
	"sync"
	"testing"
)

func TestRoundRobinCycles(t *testing.T) {
	p := NewRoundRobin()
	instances := []Instance{{Addr: "a:1"}, {Addr: "b:1"}, {Addr: "c:1"}}

	want := []string{"a:1", "b:1", "c:1", "a:1", "b:1", "c:1", "a:1"}
	for i, addr := range want {
		got, ok := p.Pick(instances)
		if !ok {
			t.Fatalf("pick %d: not ok", i)
		}
		if got.Addr != addr {
			t.Fatalf("pick %d: got %q want %q", i, got.Addr, addr)
		}
	}
}

func TestRoundRobinEmpty(t *testing.T) {
	p := NewRoundRobin()
	if _, ok := p.Pick(nil); ok {
		t.Fatal("nil slice must return false")
	}
	if _, ok := p.Pick([]Instance{}); ok {
		t.Fatal("empty slice must return false")
	}
}

func TestRoundRobinConcurrent(t *testing.T) {
	p := NewRoundRobin()
	instances := []Instance{{Addr: "a:1"}, {Addr: "b:1"}, {Addr: "c:1"}}

	var (
		mu     sync.Mutex
		counts = make(map[string]int, len(instances))
		wg     sync.WaitGroup
	)
	const (
		goroutines = 8
		perRoutine = 300
	)
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < perRoutine; i++ {
				in, ok := p.Pick(instances)
				if !ok {
					t.Errorf("pick returned false")
					return
				}
				mu.Lock()
				counts[in.Addr]++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()

	const total = goroutines * perRoutine
	if len(counts) != len(instances) {
		t.Fatalf("counts: %v", counts)
	}
	for _, in := range instances {
		if counts[in.Addr] != total/len(instances) {
			t.Fatalf("unbalanced round-robin: %v", counts)
		}
	}
}

func TestWeightedDistribution(t *testing.T) {
	p := NewWeighted().(*Weighted)
	// Фиксируем seed, чтобы тест распределения был детерминированным.
	p.mu.Lock()
	p.rng = rand.New(rand.NewPCG(1, 2))
	p.mu.Unlock()

	instances := []Instance{
		{Addr: "heavy:1", Weight: 3},
		{Addr: "light:1", Weight: 1},
	}
	counts := pickCounts(t, p, instances, 4000)

	ratio := float64(counts["heavy:1"]) / 4000
	if ratio < 0.70 || ratio > 0.80 {
		t.Fatalf("weighted ratio: %.3f counts=%v", ratio, counts)
	}
	if counts["heavy:1"]+counts["light:1"] != 4000 {
		t.Fatalf("unexpected instances: %v", counts)
	}
}

func TestWeightedZeroAndNegativeWeights(t *testing.T) {
	p := NewWeighted().(*Weighted)
	p.mu.Lock()
	p.rng = rand.New(rand.NewPCG(3, 4))
	p.mu.Unlock()

	instances := []Instance{
		{Addr: "zero:1", Weight: 0},
		{Addr: "negative:1", Weight: -5},
	}
	counts := pickCounts(t, p, instances, 2000)

	ratio := float64(counts["zero:1"]) / 2000
	if ratio < 0.42 || ratio > 0.58 {
		t.Fatalf("zero/negative weights must be equal: %.3f counts=%v", ratio, counts)
	}
}

func TestWeightedEmpty(t *testing.T) {
	p := NewWeighted()
	if _, ok := p.Pick(nil); ok {
		t.Fatal("nil slice must return false")
	}
	if _, ok := p.Pick([]Instance{}); ok {
		t.Fatal("empty slice must return false")
	}
}

func pickCounts(t *testing.T, p Picker, instances []Instance, n int) map[string]int {
	t.Helper()
	counts := make(map[string]int, len(instances))
	for i := 0; i < n; i++ {
		in, ok := p.Pick(instances)
		if !ok {
			t.Fatalf("pick %d: not ok", i)
		}
		counts[in.Addr]++
	}
	return counts
}
