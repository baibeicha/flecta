// Package health — liveness/readiness endpoints для flecta/web.
package health

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"sync"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/web"
)

// Check — проверка здоровья.
type Check func(ctx context.Context) error

// Registry хранит именованные проверки.
type Registry struct {
	mu     sync.RWMutex
	checks map[string]Check
}

// NewRegistry создаёт пустой реестр.
func NewRegistry() *Registry {
	return &Registry{checks: map[string]Check{}}
}

// Add регистрирует проверку.
func (r *Registry) Add(name string, c Check) {
	if c == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.checks[name] = c
}

// Check выполняет все проверки и агрегирует ошибки.
func (r *Registry) Check(ctx context.Context) error {
	_, err := r.check(ctx)
	return err
}

// check выполняет все проверки и возвращает имена упавших (в
// лексикографическом порядке) и объединённую ошибку с деталями.
func (r *Registry) check(ctx context.Context) ([]string, error) {
	if r == nil {
		return nil, nil
	}
	r.mu.RLock()
	checks := make(map[string]Check, len(r.checks))
	for name, c := range r.checks {
		checks[name] = c
	}
	r.mu.RUnlock()

	var (
		errs    []error
		failing []string
	)
	for name, c := range checks {
		if err := c(ctx); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
			failing = append(failing, name)
		}
	}
	sort.Strings(failing)
	return failing, errors.Join(errs...)
}

// Section — секция конфига flecta.health.
type Section struct {
	LivePath  string `json:"live_path" default:"/healthz"`
	ReadyPath string `json:"ready_path" default:"/readyz"`
}

// Controller регистрирует /healthz и /readyz.
type Controller struct {
	reg *Registry
	cfg *Section
}

// NewController создаёт контроллер здоровья.
func NewController(reg *Registry, cfg *Section) *Controller {
	if cfg == nil {
		cfg = &Section{}
	}
	if cfg.LivePath == "" {
		cfg.LivePath = "/healthz"
	}
	if cfg.ReadyPath == "" {
		cfg.ReadyPath = "/readyz"
	}
	return &Controller{reg: reg, cfg: cfg}
}

// Routes регистрирует health-роуты.
func (c *Controller) Routes(r *web.Router) {
	r.GET(c.cfg.LivePath, c.live)
	r.GET(c.cfg.ReadyPath, c.ready)
}

func (c *Controller) live(context.Context) (map[string]string, error) {
	return map[string]string{"status": "ok"}, nil
}

// ready отдаёт 503 и список упавших проверок без текста ошибок: ошибки
// драйверов БД/Redis часто содержат DSN, хост и пользователя, а /readyz —
// публичный маршрут. Детали уходят в лог с уровнем error.
func (c *Controller) ready(ctx context.Context) (web.ResponseBody, error) {
	failing, err := c.reg.check(ctx)
	if err != nil {
		slog.Error("health: readiness check failed", "failing", failing, "err", err)
		return web.ResponseBody{
			Status: http.StatusServiceUnavailable,
			Body:   map[string]any{"status": "unhealthy", "failing": failing},
		}, nil
	}
	return web.JSON(http.StatusOK, map[string]string{"status": "ok"}), nil
}

type moduleKey struct{}

// Module возвращает stateless-бандл health-модуля (секция flecta.health,
// *Registry и *Controller) без глобального состояния.
func Module() flecta.Component {
	return flecta.Module(
		flecta.Config[Section](flecta.Path("health")),
		flecta.Of(NewRegistry),
		flecta.Of(NewController),
	)
}

// Enable регистрирует health-модуль: секцию flecta.health, реестр и роуты.
// Идемпотентен до вызова flecta.ResetRegistry.
func Enable() {
	flecta.UseOnce(moduleKey{}, Module())
}
