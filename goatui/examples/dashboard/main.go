package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"sync/atomic"
	"time"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/events"
	fgui "github.com/baibeicha/flecta/goatui"
	flog "github.com/baibeicha/flecta/log"
	"github.com/baibeicha/flecta/web"
	"github.com/baibeicha/flecta/web/health"
	"github.com/baibeicha/flecta/web/metrics"
	"github.com/baibeicha/goatui"
	"github.com/baibeicha/goatui/pkg/core/buffer"
	"github.com/baibeicha/goatui/pkg/core/cell"
	"github.com/baibeicha/goatui/pkg/tea"
)

type heartbeatEvent struct {
	Tick int
}

type dashboardTabs struct {
	bus    *events.Bus
	sender fgui.Sender
	log    *slog.Logger
	mreg   *metrics.Registry
	hits   atomic.Int64
	sub    *events.Subscription
	stopCh chan struct{}
}

func newDashboard(bus *events.Bus, sender fgui.Sender, logger *slog.Logger, reg *health.Registry, mreg *metrics.Registry) (*dashboardTabs, error) {
	reg.Add("self", func(context.Context) error { return nil })

	sub, err := fgui.Bridge(bus, sender, func(ev heartbeatEvent) tea.Msg {
		return ev
	})
	if err != nil {
		return nil, err
	}

	return &dashboardTabs{
		bus:    bus,
		sender: sender,
		log:    flog.Module(logger, "dashboard"),
		mreg:   mreg,
		sub:    sub,
		stopCh: make(chan struct{}),
	}, nil
}

func (d *dashboardTabs) RegisterTabs(app *goatui.App) {
	app.SetStatus("flecta + GoatUI", "Tab: switch | Ctrl+Q: quit")
	app.AddTab("overview", "Overview", func(f *tea.Frame, area buffer.Rect) {
		f.Buffer.SetString(area.X+2, area.Y+1, "flecta + GoatUI dashboard (Ctrl+Q to quit)", cell.DefaultColor(), cell.DefaultColor(), cell.AttrBold)
		f.Buffer.SetString(area.X+2, area.Y+3, fmt.Sprintf("HTTP endpoints: /healthz /readyz /metrics | heartbeats=%d", d.hits.Load()), cell.DefaultColor(), cell.DefaultColor(), cell.AttrNone)
		f.Buffer.SetString(area.X+2, area.Y+4, "Switch to [2] Inspector for live logs, health checks and metrics.", cell.DefaultColor(), cell.DefaultColor(), cell.AttrDim)
	})
}

func (d *dashboardTabs) Routes(r *web.Router) {
	r.GET("/", func(context.Context) (map[string]string, error) {
		return map[string]string{"status": "running"}, nil
	})
}

func (d *dashboardTabs) Init(context.Context) error {
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for i := 1; ; i++ {
			select {
			case <-d.stopCh:
				return
			case <-ticker.C:
				d.hits.Add(1)
				d.mreg.Inc("demo_heartbeats_total", "Heartbeats processed", nil)
				d.log.Info("heartbeat", "tick", i)
				_ = d.bus.Publish(context.Background(), heartbeatEvent{Tick: i})
			}
		}
	}()
	return nil
}

func (d *dashboardTabs) Shutdown(context.Context) error {
	close(d.stopCh)
	if d.sub != nil {
		return d.sub.Close()
	}
	return nil
}

func main() {
	web.Enable()
	metrics.Enable()
	fgui.Enable()
	fgui.EnableInspector()

	flecta.Use(
		flecta.Of(health.NewRegistry),
		flecta.Of(health.NewController),
		flecta.Of(newDashboard),
	)

	if err := fgui.Run(flecta.New()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
