package trectacore_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/events"
	ft "github.com/baibeicha/flecta/trectacore"
	"github.com/baibeicha/flecta/web/health"
	tc "github.com/baibeicha/trectacore"
	"github.com/baibeicha/trectacore/inbound"
	"github.com/baibeicha/trectacore/pipeline"
	"github.com/baibeicha/trectacore/transport"
)

func TestModuleLifecycleRoundTripEventsHealth(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok")
	}))
	defer srv.Close()

	cfg := tc.DefaultConfig()
	cfg.SSRF.DenyPrivateNetworks = true
	cfg.SSRF.AllowCIDRs = []string{"127.0.0.1/32"}

	var hookCalled atomic.Bool
	reg := health.NewRegistry()

	app := flecta.New(
		flecta.Value(reg),
		ft.Module(
			ft.WithConfig(cfg),
			ft.WithRegistryHook(func(r *transport.Registry) {
				if r != nil {
					hookCalled.Store(true)
				}
			}),
		),
	)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := app.Build(ctx); err != nil {
		t.Fatalf("app.Build: %v", err)
	}

	if !hookCalled.Load() {
		t.Fatal("expected WithRegistryHook to be called")
	}

	svc, err := app.Container().Resolve[*ft.Service]()
	if err != nil {
		t.Fatalf("resolve *Service: %v", err)
	}
	eng, err := app.Container().Resolve[*tc.Engine]()
	if err != nil {
		t.Fatalf("resolve *trectacore.Engine: %v", err)
	}
	if svc.Engine() != eng {
		t.Fatal("resolved *trectacore.Engine does not match Service.Engine()")
	}

	bus, err := app.Container().Resolve[*events.Bus]()
	if err != nil {
		t.Fatalf("resolve *events.Bus: %v", err)
	}

	evCh := make(chan pipeline.TrafficEvent, 8)
	if _, err := bus.Subscribe(func(_ context.Context, ev pipeline.TrafficEvent) error {
		select {
		case evCh <- ev:
		default:
		}
		return nil
	}); err != nil {
		t.Fatalf("bus.Subscribe: %v", err)
	}

	// Verify health check passes before shutdown.
	if err := reg.Check(ctx); err != nil {
		t.Fatalf("health check before shutdown: %v", err)
	}
	results := reg.Results(ctx)
	foundHealth := false
	for _, r := range results {
		if r.Name == "trectacore" && r.Err == nil {
			foundHealth = true
			break
		}
	}
	if !foundHealth {
		t.Fatalf("expected passing trectacore health check, got: %+v", results)
	}

	// Perform HTTP request through Service.RoundTripper().
	client := &http.Client{
		Transport: svc.RoundTripper(),
		Timeout:   5 * time.Second,
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatalf("NewRequestWithContext: %v", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("client.Do: %v", err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if resp.StatusCode != http.StatusOK || string(body) != "ok" {
		t.Fatalf("unexpected response: status=%d body=%q", resp.StatusCode, string(body))
	}

	// Verify egress TrafficEvent was forwarded onto flecta/events.Bus.
	select {
	case ev := <-evCh:
		if ev.Outbound == "" {
			t.Fatalf("expected non-empty TrafficEvent.Outbound, got %+v", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for TrafficEvent on events.Bus")
	}

	// Verify Reload works with valid config.
	if err := svc.Reload(cfg); err != nil {
		t.Fatalf("svc.Reload: %v", err)
	}

	// Clean Shutdown.
	if err := app.Close(ctx); err != nil {
		t.Fatalf("app.Close: %v", err)
	}

	// Health check must report error after shutdown.
	if err := reg.Check(context.Background()); err == nil {
		t.Fatal("expected health check to fail after shutdown")
	}
}

func TestEnableIdempotentAndDefaultConfig(t *testing.T) {
	flecta.ResetRegistry()
	t.Cleanup(flecta.ResetRegistry)

	ft.Enable()
	ft.Enable()

	app := flecta.New()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := app.Build(ctx); err != nil {
		t.Fatalf("app.Build: %v", err)
	}
	defer func() {
		if err := app.Close(context.Background()); err != nil {
			t.Fatalf("app.Close: %v", err)
		}
	}()

	svc, err := app.Container().Resolve[*ft.Service]()
	if err != nil {
		t.Fatalf("resolve *Service: %v", err)
	}
	if svc.HTTPClient() == nil {
		t.Fatal("expected non-nil HTTPClient")
	}
}

func TestWithInboundRegistryAndHook(t *testing.T) {
	customReg := inbound.NewRegistry()
	var hookReg *inbound.Registry

	app := flecta.New(
		ft.Module(
			ft.WithConfig(tc.DefaultConfig()),
			ft.WithInboundRegistry(customReg),
			ft.WithInboundRegistryHook(func(r *inbound.Registry) {
				hookReg = r
			}),
		),
	)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := app.Build(ctx); err != nil {
		t.Fatalf("app.Build: %v", err)
	}
	defer func() {
		if err := app.Close(context.Background()); err != nil {
			t.Fatalf("app.Close: %v", err)
		}
	}()

	if hookReg != customReg {
		t.Fatalf("WithInboundRegistryHook got %p, want %p", hookReg, customReg)
	}
}
