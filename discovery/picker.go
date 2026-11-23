package discovery

import (
	"math/rand/v2"
	"sync"
)

// Picker выбирает один инстанс из набора. false означает, что набор пуст.
type Picker interface {
	Pick(instances []Instance) (Instance, bool)
}

var (
	_ Picker = (*RoundRobin)(nil)
	_ Picker = (*Weighted)(nil)
)

// RoundRobin — потокобезопасная балансировка по кругу.
type RoundRobin struct {
	mu   sync.Mutex
	next uint64
}

// NewRoundRobin создаёт round-robin picker.
func NewRoundRobin() Picker { return &RoundRobin{} }

// Pick возвращает следующий инстанс по кругу.
func (p *RoundRobin) Pick(instances []Instance) (Instance, bool) {
	if len(instances) == 0 {
		return Instance{}, false
	}
	p.mu.Lock()
	i := p.next % uint64(len(instances))
	p.next++
	p.mu.Unlock()
	return instances[i], true
}

// Weighted — потокобезопасная взвешенная случайная балансировка.
//
// Вес <= 0 трактуется как 1. Чем больше Weight, тем чаще инстанс
// выбирается.
type Weighted struct {
	mu  sync.Mutex
	rng *rand.Rand
}

// NewWeighted создаёт взвешенный picker.
func NewWeighted() Picker {
	return &Weighted{rng: rand.New(rand.NewPCG(rand.Uint64(), rand.Uint64()))}
}

// Pick выбирает инстанс случайно, пропорционально весам.
func (p *Weighted) Pick(instances []Instance) (Instance, bool) {
	if len(instances) == 0 {
		return Instance{}, false
	}

	var total float64
	for _, in := range instances {
		total += weightOf(in.Weight)
	}

	p.mu.Lock()
	r := p.rng.Float64() * total
	p.mu.Unlock()

	for _, in := range instances {
		r -= weightOf(in.Weight)
		if r < 0 {
			return in, true
		}
	}
	// Сюда можно попасть только из-за погрешности округления float64.
	return instances[len(instances)-1], true
}

func weightOf(w int) float64 {
	if w <= 0 {
		return 1
	}
	return float64(w)
}
