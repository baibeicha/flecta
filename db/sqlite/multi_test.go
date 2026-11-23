package sqlite_test

import (
	"context"
	"sync"
	"testing"

	"github.com/baibeicha/flecta/db"
	"github.com/baibeicha/flecta/db/sqlite"
)

func TestManagerMultipleConnections(t *testing.T) {
	sqlite.Enable()
	cfg := &db.Section{
		Connections: map[string]*db.Connection{
			"default": {
				Driver:  "sqlite",
				DSN:     "file:mgr_default?mode=memory&cache=shared",
				MaxOpen: 1,
			},
			"analytics": {
				Driver:  "sqlite",
				DSN:     "file:mgr_analytics?mode=memory&cache=shared",
				MaxOpen: 1,
			},
		},
	}

	m, err := db.NewManager(context.Background(), cfg, discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })

	names := m.Names()
	if len(names) != 2 || names[0] != "analytics" || names[1] != "default" {
		t.Fatalf("names: %v", names)
	}

	def, err := m.DB("default")
	if err != nil {
		t.Fatal(err)
	}
	if def.Name() != "default" {
		t.Fatalf("name: %s", def.Name())
	}
	if _, err := def.Exec(context.Background(), `CREATE TABLE only_default(id INTEGER)`); err != nil {
		t.Fatal(err)
	}

	analytics, err := m.DB("analytics")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := analytics.Query[int64](context.Background(), `SELECT COUNT(*) FROM only_default`); err == nil {
		t.Fatal("connections must be isolated")
	}

	if err := m.Health(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := m.DB("missing"); err == nil {
		t.Fatal("unknown connection must fail")
	}

	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	if err := m.Close(); err != nil {
		t.Fatalf("close must be idempotent: %v", err)
	}
	if _, err := m.DB("default"); err == nil {
		t.Fatal("closed manager must fail")
	}
}

type eventSink struct {
	mu     sync.Mutex
	events []db.Event
}

func (s *eventSink) Observe(_ context.Context, ev db.Event) {
	if ev.DB != "obs_db" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, ev)
}

func TestObserver(t *testing.T) {
	sqlite.Enable()
	sink := &eventSink{}
	db.RegisterObserver(sink)

	cfg := &db.Section{Connections: map[string]*db.Connection{
		"obs_db": {Driver: "sqlite", DSN: "file:obs_db?mode=memory&cache=shared", MaxOpen: 1},
	}}
	m, err := db.NewManager(context.Background(), cfg, discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })

	d, err := m.DB("obs_db")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := d.Exec(ctx, `CREATE TABLE events(id INTEGER)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query[int64](ctx, `SELECT COUNT(*) FROM events`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query[int64](ctx, `SELECT * FROM missing_table`); err == nil {
		t.Fatal("expected error")
	}

	sink.mu.Lock()
	defer sink.mu.Unlock()
	var (
		execs, queries, errs int
	)
	for _, ev := range sink.events {
		switch ev.Op {
		case "exec":
			execs++
		case "query":
			queries++
		}
		if ev.Err != nil {
			errs++
		}
	}
	if execs < 1 || queries < 2 || errs < 1 {
		t.Fatalf("events: execs=%d queries=%d errs=%d", execs, queries, errs)
	}
}

func TestManagerErrors(t *testing.T) {
	sqlite.Enable()
	tests := []struct {
		name string
		cfg  *db.Section
	}{
		{"nil", nil},
		{"empty", &db.Section{}},
		{"unknown driver", &db.Section{Driver: "nope", DSN: "x"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m, err := db.NewManager(context.Background(), tt.cfg, discardLogger())
			if err == nil {
				_ = m.Close()
				t.Fatal("expected error")
			}
		})
	}
}
