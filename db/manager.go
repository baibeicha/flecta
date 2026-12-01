package db

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"sync"
)

// Manager открывает и хранит несколько именованных соединений.
type Manager struct {
	mu     sync.RWMutex
	dbs    map[string]*DB
	names  []string
	closed bool
}

// NewManager открывает все соединения из секции flecta.db.
func NewManager(ctx context.Context, cfg *Section, log *slog.Logger, opts ...Option) (*Manager, error) {
	return newManager(ctx, cfg, log, buildOptions(opts))
}

func newManager(ctx context.Context, cfg *Section, log *slog.Logger, o options) (*Manager, error) {
	conns, err := connectionsOf(cfg)
	if err != nil {
		return nil, err
	}

	m := &Manager{dbs: make(map[string]*DB, len(conns))}
	names := make([]string, 0, len(conns))
	for name := range conns {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		d, err := openConnection(ctx, name, normalizeConnection(conns[name]), cfg.SlowQuery, queryTimeoutOf(cfg, o), log, o)
		if err != nil {
			_ = m.Close()
			return nil, err
		}
		m.dbs[name] = d
		m.names = append(m.names, name)
	}
	return m, nil
}

func connectionsOf(cfg *Section) (map[string]*Connection, error) {
	if cfg == nil {
		return nil, errors.New("db: nil config")
	}
	if len(cfg.Connections) > 0 {
		out := make(map[string]*Connection, len(cfg.Connections))
		for name, c := range cfg.Connections {
			if c == nil {
				return nil, fmt.Errorf("db: connection %q is empty", name)
			}
			out[name] = c
		}
		return out, nil
	}
	conn, err := defaultConnection(cfg)
	if err != nil {
		return nil, err
	}
	return map[string]*Connection{"default": conn}, nil
}

// DB возвращает соединение по имени.
func (m *Manager) DB(name string) (*DB, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.closed {
		return nil, errors.New("db: manager is closed")
	}
	d, ok := m.dbs[name]
	if !ok {
		return nil, fmt.Errorf("db: connection %q is not configured", name)
	}
	return d, nil
}

// Default возвращает соединение "default".
func (m *Manager) Default() (*DB, error) { return m.DB("default") }

// Names возвращает имена соединений.
func (m *Manager) Names() []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return append([]string(nil), m.names...)
}

// Health проверяет все соединения.
func (m *Manager) Health(ctx context.Context) error {
	m.mu.RLock()
	dbs := make([]*DB, 0, len(m.dbs))
	for _, d := range m.dbs {
		dbs = append(dbs, d)
	}
	m.mu.RUnlock()

	var errs []error
	for _, d := range dbs {
		if err := d.Health(ctx); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", d.Name(), err))
		}
	}
	return errors.Join(errs...)
}

// Shutdown закрывает все соединения при остановке DI-контейнера.
func (m *Manager) Shutdown(context.Context) error { return m.Close() }

// Close закрывает все соединения (идемпотентно).
func (m *Manager) Close() error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	dbs := make([]*DB, 0, len(m.dbs))
	for _, d := range m.dbs {
		dbs = append(dbs, d)
	}
	m.mu.Unlock()

	var errs []error
	for _, d := range dbs {
		if err := d.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
