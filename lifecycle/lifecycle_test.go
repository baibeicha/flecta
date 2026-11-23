package lifecycle_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/lifecycle"
)

type probe struct {
	healthy bool
	inited  bool
	stopped bool
}

func (p *probe) Init(context.Context) error     { p.inited = true; return nil }
func (p *probe) Shutdown(context.Context) error { p.stopped = true; return nil }

func (p *probe) HealthCheck(context.Context) error {
	if !p.healthy {
		return errors.New("unhealthy")
	}
	return nil
}

func newApp(p *probe) *flecta.App {
	return flecta.New(flecta.Of(func() *probe { return p }))
}

func TestStartStop(t *testing.T) {
	p := &probe{healthy: true}
	r := lifecycle.New(newApp(p))
	ctx := context.Background()

	if r.Ready() {
		t.Fatal("must not be ready before Start")
	}
	if err := r.Health(ctx); err == nil {
		t.Fatal("health before start must fail")
	}

	if err := r.Start(ctx); err != nil {
		t.Fatalf("start: %v", err)
	}
	if !r.Ready() {
		t.Fatal("not ready after Start")
	}
	if !p.inited {
		t.Fatal("Init not called")
	}
	if err := r.Health(ctx); err != nil {
		t.Fatalf("health: %v", err)
	}

	if err := r.Stop(ctx); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if r.Ready() {
		t.Fatal("ready after Stop")
	}
	if !p.stopped {
		t.Fatal("Shutdown not called")
	}
}

func TestHealthFailure(t *testing.T) {
	p := &probe{healthy: false}
	r := lifecycle.New(newApp(p))
	ctx := context.Background()
	if err := r.Start(ctx); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer func() { _ = r.Stop(ctx) }()

	err := r.Health(ctx)
	if err == nil || !strings.Contains(err.Error(), "unhealthy") {
		t.Fatalf("want unhealthy, got %v", err)
	}
}

func TestRunWithCancel(t *testing.T) {
	p := &probe{healthy: true}
	r := lifecycle.New(newApp(p), lifecycle.WithBuildTimeout(2*time.Second))

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if err := r.Run(ctx); err != nil {
		t.Fatalf("run: %v", err)
	}
	if !p.stopped {
		t.Fatal("Run must stop the app")
	}
	if r.Ready() {
		t.Fatal("ready after Run")
	}
}

func TestBuildFailureMarksNotReady(t *testing.T) {
	type needs interface{ Do() }

	app := flecta.New(flecta.Of(func(n needs) *probe { return &probe{} }))
	r := lifecycle.New(app, lifecycle.WithBuildTimeout(time.Second))

	err := r.Start(context.Background())
	if err == nil {
		t.Fatal("want build error")
	}
	if r.Ready() {
		t.Fatal("ready after failed build")
	}
	if herr := r.Health(context.Background()); herr == nil || !strings.Contains(herr.Error(), "not started") {
		t.Fatalf("health after failed build: %v", herr)
	}
}
