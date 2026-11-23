// Package lifecycle — раннер приложения: сборка с таймаутом, ожидание сигнала,
// остановка с таймаутом, проверки Ready/Health.
package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/baibeicha/flecta"
)

// Checker — компонент, умеющий проверять своё здоровье.
type Checker interface {
	HealthCheck(ctx context.Context) error
}

// Option — настройка раннера.
type Option func(*Runner)

// WithBuildTimeout ограничивает фазу сборки.
func WithBuildTimeout(d time.Duration) Option { return func(r *Runner) { r.buildTimeout = d } }

// WithStopTimeout ограничивает фазу остановки.
func WithStopTimeout(d time.Duration) Option { return func(r *Runner) { r.stopTimeout = d } }

// WithSignals задаёт сигналы graceful shutdown.
func WithSignals(sig ...os.Signal) Option { return func(r *Runner) { r.signals = sig } }

// WithLogger задаёт логгер раннера.
func WithLogger(l *slog.Logger) Option { return func(r *Runner) { r.log = l } }

// Runner управляет жизненным циклом приложения.
type Runner struct {
	app          *flecta.App
	buildTimeout time.Duration
	stopTimeout  time.Duration
	signals      []os.Signal
	log          *slog.Logger

	mu       sync.RWMutex
	ready    bool
	stopping bool
	buildErr error
	checks   []Checker
}

// New создаёт раннер.
func New(app *flecta.App, opts ...Option) *Runner {
	r := &Runner{
		app:          app,
		buildTimeout: 30 * time.Second,
		stopTimeout:  30 * time.Second,
		signals:      []os.Signal{os.Interrupt, syscall.SIGTERM},
		log:          slog.Default(),
	}
	for _, o := range opts {
		o(r)
	}
	if r.log == nil {
		r.log = slog.Default()
	}
	return r
}

// Start собирает граф и объявляет приложение готовым.
func (r *Runner) Start(ctx context.Context) error {
	if r.app == nil {
		return errors.New("lifecycle: nil app")
	}
	buildCtx := ctx
	if r.buildTimeout > 0 {
		var cancel context.CancelFunc
		buildCtx, cancel = context.WithTimeout(ctx, r.buildTimeout)
		defer cancel()
	}

	if err := r.app.Build(buildCtx); err != nil {
		r.mu.Lock()
		r.buildErr = err
		r.ready = false
		r.mu.Unlock()
		return err
	}

	checks := make([]Checker, 0, 4)
	for _, inst := range r.app.Container().All() {
		if c, ok := inst.(Checker); ok {
			checks = append(checks, c)
		}
	}

	r.mu.Lock()
	r.checks = checks
	r.ready = true
	r.buildErr = nil
	r.mu.Unlock()

	r.log.Info("application started", "components", len(r.app.Container().All()))
	return nil
}

// Wait блокируется до сигнала или отмены ctx.
func (r *Runner) Wait(ctx context.Context) error {
	sigCtx, stop := signal.NotifyContext(ctx, r.signals...)
	defer stop()

	select {
	case <-sigCtx.Done():
		return nil
	case <-ctx.Done():
		return nil
	}
}

// Stop останавливает приложение с таймаутом. Идемпотентен.
func (r *Runner) Stop(ctx context.Context) error {
	if r.app == nil {
		return nil
	}
	r.mu.Lock()
	if r.stopping {
		r.mu.Unlock()
		return nil
	}
	r.stopping = true
	r.ready = false
	r.mu.Unlock()

	base := context.WithoutCancel(ctx)
	if r.stopTimeout > 0 {
		var cancel context.CancelFunc
		base, cancel = context.WithTimeout(base, r.stopTimeout)
		defer cancel()
	}

	err := r.app.Close(base)
	if err != nil {
		r.log.Error("application stop failed", "err", err)
		return err
	}
	r.log.Info("application stopped")
	return nil
}

// Run выполняет Start, ждёт сигнал и останавливает приложение.
func (r *Runner) Run(ctx context.Context) error {
	if err := r.Start(ctx); err != nil {
		return err
	}
	waitErr := r.Wait(ctx)
	stopErr := r.Stop(ctx)
	return errors.Join(waitErr, stopErr)
}

// Ready сообщает, что приложение собрано и ещё не остановлено.
func (r *Runner) Ready() bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.ready && !r.stopping
}

// Health запускает проверки компонентов; Ready=false — ошибка.
func (r *Runner) Health(ctx context.Context) error {
	r.mu.RLock()
	ready := r.ready && !r.stopping
	checks := append([]Checker(nil), r.checks...)
	buildErr := r.buildErr
	r.mu.RUnlock()

	if buildErr != nil {
		return fmt.Errorf("lifecycle: not started: %w", buildErr)
	}
	if !ready {
		return errors.New("lifecycle: not ready")
	}

	var errs []error
	for _, c := range checks {
		if err := c.HealthCheck(ctx); err != nil {
			errs = append(errs, fmt.Errorf("%T: %w", c, err))
		}
	}
	return errors.Join(errs...)
}
