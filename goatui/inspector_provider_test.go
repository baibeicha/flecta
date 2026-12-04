package goatui

import (
	"context"
	"testing"

	"github.com/baibeicha/flecta/web/metrics"
)

type stubInspectorProvider struct {
	snap InspectorSnapshot
	err  error
}

func (s *stubInspectorProvider) InspectorSnapshot(context.Context) (InspectorSnapshot, error) {
	return s.snap, s.err
}

func TestCollectInspectorSnapshotUsesRemoteProvider(t *testing.T) {
	localReg := metrics.NewRegistry()
	localReg.Set("local_only_metric", "local", nil, 1)

	prov := &stubInspectorProvider{
		snap: InspectorSnapshot{
			Goroutines: 77,
			AllocBytes: 9876543,
			Samples: []metrics.Sample{
				{Name: "trecta_active_connections", Type: "gauge", Value: 12},
				{Name: "go_goroutines", Type: "gauge", Value: 77},
			},
		},
	}

	got := collectInspectorSnapshot(1, nil, localReg, prov)
	if got.goroutines != 77 || got.allocBytes != 9876543 {
		t.Fatalf("unexpected remote runtime stats: goroutines=%d allocBytes=%d", got.goroutines, got.allocBytes)
	}
	if len(got.samples) != 2 || got.samples[0].Name != "trecta_active_connections" || got.samples[0].Value != 12 {
		t.Fatalf("expected remote sorted samples, got %+v", got.samples)
	}
}
