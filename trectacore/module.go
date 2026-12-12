package trectacore

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/di"
	"github.com/baibeicha/flecta/events"
	"github.com/baibeicha/flecta/web/health"
	tc "github.com/baibeicha/trectacore"
	"github.com/baibeicha/trectacore/inbound"
	"github.com/baibeicha/trectacore/pipeline"
	"github.com/baibeicha/trectacore/presets"
	"github.com/baibeicha/trectacore/transport"
)

const healthCheckName = "trectacore"

type options struct {
	cfg                  *tc.Config
	hasCfg               bool
	registry             *transport.Registry
	registryHooks        []func(*transport.Registry)
	inboundRegistry      *inbound.Registry
	inboundRegistryHooks []func(*inbound.Registry)
	engineOpts           []tc.Option
	clientOpts           []tc.ClientOption
	dialOpts             []tc.DialOption
}

// Option configures the trectacore flecta module and Service.
type Option func(*options)

// WithConfig overrides the DI-bound "trecta" config section with cfg.
// If cfg is nil, trectacore.DefaultConfig() is used.
func WithConfig(cfg *tc.Config) Option {
	return func(o *options) {
		o.cfg = cfg
		o.hasCfg = true
	}
}

// WithTransportRegistry sets an explicit transport.Registry for the Engine.
func WithTransportRegistry(reg *transport.Registry) Option {
	return func(o *options) {
		o.registry = reg
	}
}

// WithRegistryHook registers a callback invoked on the transport.Registry
// before Engine construction (for example, xtransports.RegisterAll).
func WithRegistryHook(fn func(*transport.Registry)) Option {
	return func(o *options) {
		if fn != nil {
			o.registryHooks = append(o.registryHooks, fn)
		}
	}
}

// WithInboundRegistry sets an explicit inbound.Registry for the Engine.
func WithInboundRegistry(reg *inbound.Registry) Option {
	return func(o *options) {
		o.inboundRegistry = reg
	}
}

// WithInboundRegistryHook registers a callback invoked on the inbound.Registry
// before Engine construction.
func WithInboundRegistryHook(fn func(*inbound.Registry)) Option {
	return func(o *options) {
		if fn != nil {
			o.inboundRegistryHooks = append(o.inboundRegistryHooks, fn)
		}
	}
}

// WithEngineOptions appends low-level trectacore.Option values passed to trectacore.New.
func WithEngineOptions(opts ...tc.Option) Option {
	return func(o *options) {
		for _, opt := range opts {
			if opt != nil {
				o.engineOpts = append(o.engineOpts, opt)
			}
		}
	}
}

// WithClientOptions appends default trectacore.ClientOption values used by
// RoundTripper and HTTPClient.
func WithClientOptions(opts ...tc.ClientOption) Option {
	return func(o *options) {
		for _, opt := range opts {
			if opt != nil {
				o.clientOpts = append(o.clientOpts, opt)
			}
		}
	}
}

// WithDialOptions appends default trectacore.DialOption values used by DialContext.
func WithDialOptions(opts ...tc.DialOption) Option {
	return func(o *options) {
		for _, opt := range opts {
			if opt != nil {
				o.dialOpts = append(o.dialOpts, opt)
			}
		}
	}
}

// ServiceDeps lists the DI dependencies consumed by NewService.
type ServiceDeps struct {
	di.In

	Config *tc.Config       `optional:"true"`
	Bus    *events.Bus      `optional:"true"`
	Health *health.Registry `optional:"true"`
	Logger *slog.Logger     `optional:"true"`
}

// Service manages a trectacore.Engine within a flecta application lifecycle.
type Service struct {
	engine     *tc.Engine
	cfg        *tc.Config
	bus        *events.Bus
	health     *health.Registry
	log        *slog.Logger
	clientOpts []tc.ClientOption
	dialOpts   []tc.DialOption
	dialer     *tc.Dialer

	mu       sync.Mutex
	started  bool
	closed   atomic.Bool
	cancel   context.CancelFunc
	wg       sync.WaitGroup
	shutOnce sync.Once
	shutErr  error
}

type moduleKey struct{}

// Module returns a stateless flecta component bundle that binds the optional
// "trecta" configuration section and provides *Service and *trectacore.Engine.
func Module(opts ...Option) flecta.Component {
	copied := append([]Option(nil), opts...)
	ctor := func(deps ServiceDeps) (*Service, error) {
		return NewServiceWithOptions(deps, copied...)
	}
	return flecta.Module(
		flecta.Config[tc.Config](flecta.Path("trecta")),
		flecta.Of(ctor),
		flecta.Of(func(s *Service) *tc.Engine { return s.Engine() }),
	)
}

// Enable registers the trectacore module in the global flecta registry once.
// Subsequent calls are ignored until flecta.ResetRegistry().
func Enable(opts ...Option) {
	flecta.UseOnce(moduleKey{}, Module(opts...))
}

// NewService constructs a Service with default options.
func NewService(deps ServiceDeps) (*Service, error) {
	return NewServiceWithOptions(deps)
}

// NewServiceWithOptions constructs a Service configured with opts.
func NewServiceWithOptions(deps ServiceDeps, opts ...Option) (*Service, error) {
	var o options
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}

	rawCfg := deps.Config
	if o.hasCfg {
		rawCfg = o.cfg
	}
	cfg := normalizeConfig(rawCfg)

	engineOpts := make([]tc.Option, 0, 1+len(o.engineOpts))
	if o.registry != nil || len(o.registryHooks) > 0 {
		reg := o.registry
		if reg == nil {
			reg = presets.DefaultRegistry()
		}
		for _, hook := range o.registryHooks {
			hook(reg)
		}
		engineOpts = append(engineOpts, tc.WithTransportRegistry(reg))
	}
	if o.inboundRegistry != nil || len(o.inboundRegistryHooks) > 0 {
		reg := o.inboundRegistry
		if reg == nil {
			reg = presets.DefaultInboundRegistry()
		}
		for _, hook := range o.inboundRegistryHooks {
			hook(reg)
		}
		engineOpts = append(engineOpts, tc.WithInboundRegistry(reg))
	}
	engineOpts = append(engineOpts, o.engineOpts...)

	eng, err := tc.New(cfg, engineOpts...)
	if err != nil {
		return nil, err
	}

	logger := deps.Logger
	if logger == nil {
		logger = slog.Default()
	}

	clientOpts := append([]tc.ClientOption(nil), o.clientOpts...)
	dialOpts := append([]tc.DialOption(nil), o.dialOpts...)

	return &Service{
		engine:     eng,
		cfg:        cfg,
		bus:        deps.Bus,
		health:     deps.Health,
		log:        logger,
		clientOpts: clientOpts,
		dialOpts:   dialOpts,
		dialer:     eng.Dialer(dialOpts...),
	}, nil
}

// Init starts background event forwarding to flecta/events.Bus (when present),
// registers the "trectacore" health check in flecta/web/health.Registry (when
// present), and starts any configured inbound listeners.
func (s *Service) Init(ctx context.Context) error {
	if s.closed.Load() {
		return tc.ErrEngineClosed
	}

	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return nil
	}
	s.started = true
	hasListeners := len(s.cfg.Listeners) > 0
	runCtx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	s.mu.Unlock()

	if s.health != nil {
		s.health.Add(healthCheckName, s.HealthCheck)
	}

	if s.bus != nil {
		evCh := s.engine.SubscribeEvents(runCtx)
		s.wg.Add(1)
		go s.forwardEvents(runCtx, evCh)
	}

	if hasListeners {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			if err := s.engine.ListenAndServe(runCtx); err != nil && !s.closed.Load() {
				s.log.Error("trectacore listener stopped", "err", err)
			}
		}()
	}

	_ = ctx
	return nil
}

func (s *Service) forwardEvents(ctx context.Context, evCh <-chan pipeline.TrafficEvent) {
	defer s.wg.Done()
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-evCh:
			if !ok {
				return
			}
			if err := s.bus.Publish(ctx, ev); err != nil && !errors.Is(err, events.ErrClosed) && !errors.Is(err, context.Canceled) {
				s.log.Debug("trectacore event publish failed", "err", err)
			}
		}
	}
}

// Shutdown stops event forwarding and shuts down the underlying Engine.
func (s *Service) Shutdown(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}

	s.shutOnce.Do(func() {
		s.closed.Store(true)

		s.mu.Lock()
		cancel := s.cancel
		s.cancel = nil
		s.mu.Unlock()

		if cancel != nil {
			cancel()
		}

		engErr := s.engine.Shutdown(ctx)

		waitDone := make(chan struct{})
		go func() {
			s.wg.Wait()
			close(waitDone)
		}()

		select {
		case <-waitDone:
			s.shutErr = engErr
		case <-ctx.Done():
			s.shutErr = errors.Join(engErr, ctx.Err())
		}
	})

	return s.shutErr
}

// HealthCheck reports whether the Engine is active and not shut down.
func (s *Service) HealthCheck(ctx context.Context) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	if s == nil || s.engine == nil || s.closed.Load() {
		return tc.ErrEngineClosed
	}
	return nil
}

// Engine returns the underlying *trectacore.Engine.
func (s *Service) Engine() *tc.Engine {
	if s == nil {
		return nil
	}
	return s.engine
}

// RoundTripper returns an http.RoundTripper enforced by the Engine's policies.
func (s *Service) RoundTripper(opts ...tc.ClientOption) http.RoundTripper {
	if len(opts) == 0 {
		return s.engine.RoundTripper(s.clientOpts...)
	}
	merged := make([]tc.ClientOption, 0, len(s.clientOpts)+len(opts))
	merged = append(merged, s.clientOpts...)
	merged = append(merged, opts...)
	return s.engine.RoundTripper(merged...)
}

// HTTPClient returns an *http.Client backed by RoundTripper.
func (s *Service) HTTPClient(opts ...tc.ClientOption) *http.Client {
	s.mu.Lock()
	timeout := s.cfg.DialTimeout
	s.mu.Unlock()
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	return &http.Client{
		Transport: s.RoundTripper(opts...),
		Timeout:   timeout,
	}
}

// DialContext opens an outbound connection through the Engine's routing and SSRF policies.
func (s *Service) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	return s.dialer.DialContext(ctx, network, addr)
}

// Reload validates cfg and atomically swaps the Engine's runtime configuration.
func (s *Service) Reload(cfg *tc.Config) error {
	normalized := normalizeConfig(cfg)
	if err := s.engine.Reload(normalized); err != nil {
		return err
	}
	s.mu.Lock()
	s.cfg = normalized
	s.mu.Unlock()
	return nil
}
