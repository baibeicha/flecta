package metrics_test

import (
	"testing"
	"time"

	"github.com/baibeicha/flecta/web/metrics"
)

// snapshotSample ищет сэмпл по имени и лейблам.
func snapshotSample(t *testing.T, samples []metrics.Sample, name string, labels map[string]string) metrics.Sample {
	t.Helper()
	for _, s := range samples {
		if s.Name != name || len(s.Labels) != len(labels) {
			continue
		}
		match := true
		for k, want := range labels {
			if got, ok := s.Labels[k]; !ok || got != want {
				match = false
				break
			}
		}
		if match {
			return s
		}
	}
	t.Fatalf("sample %q%v not found in %v", name, labels, samples)
	return metrics.Sample{}
}

// snapshotNames возвращает имена метрик снапшота.
func snapshotNames(samples []metrics.Sample) []string {
	names := make([]string, 0, len(samples))
	for _, s := range samples {
		names = append(names, s.Name)
	}
	return names
}

func TestSnapshotValuesTypesAndLabels(t *testing.T) {
	reg := metrics.NewRegistry()
	reg.Inc("orders_created_total", "Created orders.", map[string]string{"region": "eu"})
	reg.Inc("orders_created_total", "Created orders.", map[string]string{"region": "eu"})
	reg.Set("queue_depth", "Queue depth.", nil, 42)
	reg.Observe("orders_processing_seconds", "Processing time.", map[string]string{"op": "get"}, 25*time.Millisecond)

	samples := reg.Snapshot()

	counter := snapshotSample(t, samples, "orders_created_total", map[string]string{"region": "eu"})
	if counter.Type != "counter" {
		t.Fatalf("counter type = %q, want counter", counter.Type)
	}
	if counter.Value != 2 {
		t.Fatalf("counter value = %v, want 2", counter.Value)
	}

	gauge := snapshotSample(t, samples, "queue_depth", nil)
	if gauge.Type != "gauge" {
		t.Fatalf("gauge type = %q, want gauge", gauge.Type)
	}
	if gauge.Value != 42 {
		t.Fatalf("gauge value = %v, want 42", gauge.Value)
	}
	if gauge.Labels != nil {
		t.Fatalf("gauge labels = %v, want nil", gauge.Labels)
	}

	histogram := snapshotSample(t, samples, "orders_processing_seconds", map[string]string{"op": "get"})
	if histogram.Type != "histogram" {
		t.Fatalf("histogram type = %q, want histogram", histogram.Type)
	}
	if histogram.Value != 1 {
		t.Fatalf("histogram value = %v, want 1 (observations)", histogram.Value)
	}
}

// TestSnapshotIncludesRuntimeMetrics проверяет, что снапшот повторяет
// Prometheus-экспозицию и содержит runtime-метрики процесса.
func TestSnapshotIncludesRuntimeMetrics(t *testing.T) {
	reg := metrics.NewRegistry()
	reg.Inc("probe_total", "", nil)
	samples := reg.Snapshot()

	for _, name := range []string{"probe_total", "go_goroutines", "go_memstats_alloc_bytes"} {
		var found bool
		for _, s := range samples {
			if s.Name == name {
				found = true
				if s.Type != "gauge" && name != "probe_total" {
					t.Fatalf("%s type = %q, want gauge", name, s.Type)
				}
				break
			}
		}
		if !found {
			t.Fatalf("snapshot has no %q: %v", name, snapshotNames(samples))
		}
	}
}

// TestSnapshotRegistryBeatsRuntime проверяет приоритет метрики реестра над
// runtime-метрикой с тем же именем (как в текстовой экспозиции).
func TestSnapshotRegistryBeatsRuntime(t *testing.T) {
	reg := metrics.NewRegistry()
	reg.Set("go_goroutines", "Custom.", nil, 7)

	var count int
	for _, s := range reg.Snapshot() {
		if s.Name != "go_goroutines" {
			continue
		}
		count++
		if s.Value != 7 {
			t.Fatalf("go_goroutines = %v, want 7", s.Value)
		}
	}
	if count != 1 {
		t.Fatalf("go_goroutines appears %d times, want 1", count)
	}
}

// TestSnapshotIsCopy проверяет, что Snapshot не даёт доступа к состоянию
// реестра.
func TestSnapshotIsCopy(t *testing.T) {
	reg := metrics.NewRegistry()
	reg.Inc("orders_total", "", map[string]string{"region": "eu"})

	first := snapshotSample(t, reg.Snapshot(), "orders_total", map[string]string{"region": "eu"})
	first.Labels["region"] = "mutated"

	second := snapshotSample(t, reg.Snapshot(), "orders_total", map[string]string{"region": "eu"})
	if second.Labels["region"] != "eu" {
		t.Fatalf("registry labels were mutated through Snapshot: %v", second.Labels)
	}
}

func TestSnapshotNilRegistry(t *testing.T) {
	var reg *metrics.Registry
	if got := reg.Snapshot(); got != nil {
		t.Fatalf("nil registry snapshot = %v, want nil", got)
	}
}
