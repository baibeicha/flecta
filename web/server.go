package web

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/pprof"
	"net/netip"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/baibeicha/flecta/di"
)

// HTTPSection — секция конфига flecta.http.
type HTTPSection struct {
	Addr string `json:"addr" default:":8080"`

	// TLSCert и TLSKey — пути к PEM-файлам сертификата и ключа. Если заданы,
	// сервер поднимает HTTPS; HTTP/2 включается автоматически.
	TLSCert string `json:"tls_cert" default:""`
	TLSKey  string `json:"tls_key" default:""`
	// TLSMinVersion — минимальная версия TLS: "1.0", "1.1", "1.2" или "1.3".
	// Версии 1.0 и 1.1 разрешены только при AllowLegacyTLS.
	TLSMinVersion string `json:"tls_min_version" default:"1.2"`
	// AllowLegacyTLS разрешает tls_min_version "1.0"/"1.1". Небезопасно:
	// включение пишется в лог уровнем warn.
	AllowLegacyTLS bool `json:"allow_legacy_tls" default:"false"`

	// TrustedProxies — IP-адреса и CIDR-сети доверенных прокси, от которых
	// принимается X-Forwarded-For (см. ClientIP).
	TrustedProxies []string `json:"trusted_proxies"`

	// TrustedHosts — список разрешённых значений заголовка Host (без порта;
	// поддерживается шаблон "*.example.com"). Запрос с Host вне списка
	// получает 400. Пусто — проверка выключена.
	TrustedHosts []string `json:"trusted_hosts"`

	// ReadTimeout и WriteTimeout ограничивают чтение запроса и запись ответа;
	// 0 — без таймаута (как в http.Server).
	ReadTimeout  time.Duration `json:"read_timeout" default:"5s"`
	WriteTimeout time.Duration `json:"write_timeout" default:"10s"`

	// ReadHeaderTimeout ограничивает чтение заголовков запроса (защита от
	// Slowloris). 0 или отрицательное значение — значение по умолчанию (10s).
	ReadHeaderTimeout time.Duration `json:"read_header_timeout" default:"10s"`
	// IdleTimeout — таймаут простоя keep-alive соединения. 0 или отрицательное
	// значение — значение по умолчанию (60s).
	IdleTimeout time.Duration `json:"idle_timeout" default:"60s"`
	// MaxHeaderBytes — максимальный размер заголовков запроса в байтах.
	// 0 или отрицательное значение — значение по умолчанию (64 КиБ).
	MaxHeaderBytes int `json:"max_header_bytes" default:"65536"`

	ShutdownTimeout time.Duration `json:"shutdown_timeout" default:"10s"`
	MaxBodyBytes    int64         `json:"max_body_bytes" default:"1048576"`

	// MaxUploadBytes — предел размера одного загружаемого файла в байтах.
	// 0 или отрицательное значение — значение по умолчанию (32 МиБ).
	// Общий лимит тела (MaxBodyBytes) при этом продолжает действовать.
	MaxUploadBytes int64 `json:"max_upload_bytes" default:"33554432"`
	// MaxUploadFiles — максимальное число файлов в одной multipart-форме
	// (0 или отрицательное значение — по умолчанию 10). Превышение — 400.
	MaxUploadFiles int `json:"max_upload_files" default:"10"`
	// AllowedUploadTypes — необязательный белый список Content-Type
	// загружаемых файлов (например, "image/png"). Пусто — любой тип.
	AllowedUploadTypes []string `json:"allowed_upload_types"`

	// SecurityHeadersDisabled отключает middleware security-headers
	// (X-Content-Type-Options, Referrer-Policy, X-Frame-Options,
	// Cross-Origin-Opener-Policy).
	SecurityHeadersDisabled bool `json:"security_headers_disabled" default:"false"`

	// CSP — opt-in Content-Security-Policy. Пусто — заголовок не выставляется:
	// для JSON API он не нужен, а для HTML политика зависит от приложения.
	// Пример: "default-src 'self'; object-src 'none'".
	CSP string `json:"csp"`

	BasePath    string `json:"base_path" default:""`
	LogRoutes   bool   `json:"log_routes" default:"false"`
	Pprof       bool   `json:"pprof" default:"false"`
	PprofPrefix string `json:"pprof_prefix" default:"/debug/pprof"`
	// PprofAllowCIDR — IP-сети, которым разрешён доступ к pprof. Пусто —
	// loopback и частные сети (127.0.0.0/8, ::1/128, 10.0.0.0/8,
	// 172.16.0.0/12, 192.168.0.0/16, fc00::/7). Остальным — 403.
	PprofAllowCIDR []string `json:"pprof_allow_cidr" default:"127.0.0.0/8,::1/128,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16,fc00::/7"`
}

// Значения по умолчанию для полей HTTPSection, у которых нулевое значение
// само по себе не является безопасным (в т.ч. при прямой сборке секции в коде,
// без загрузчика конфига).
const (
	// defaultTLSMinVersion — минимальная версия TLS по умолчанию.
	defaultTLSMinVersion = "1.2"

	// defaultReadHeaderTimeout — таймаут чтения заголовков запроса.
	defaultReadHeaderTimeout = 10 * time.Second
	// defaultIdleTimeout — таймаут простоя keep-alive соединения.
	defaultIdleTimeout = 60 * time.Second
	// defaultMaxHeaderBytes — максимальный размер заголовков запроса (64 КиБ).
	defaultMaxHeaderBytes = 64 << 10
)

// defaultPprofAllowCIDR — сети, которым pprof разрешён по умолчанию: loopback
// и частные диапазоны. Сами профили содержат чувствительные данные, поэтому
// по умолчанию они не выставляются в публичную сеть.
var defaultPprofAllowCIDR = []string{
	"127.0.0.0/8",
	"::1/128",
	"10.0.0.0/8",
	"172.16.0.0/12",
	"192.168.0.0/16",
	"fc00::/7",
}

// Server — HTTP-сервер: собирает контроллеры, поднимает listener, гасит его.
type Server struct {
	container *di.Container
	cfg       *HTTPSection
	log       *slog.Logger
	router    *Router

	// cfgErr — ошибка разбора секции, которую некуда вернуть из NewServer;
	// отдаётся из Init вместе с остальными ошибками конфигурации.
	cfgErr error

	// pprofNets — разобранный PprofAllowCIDR.
	pprofNets []netip.Prefix

	mu   sync.Mutex
	http *http.Server
	addr string
}

// NewServer создаёт сервер. Регистрирует встроенные middleware и глобальные
// (например, auth), но не маршруты — они появятся в Init.
func NewServer(c *di.Container, cfg *HTTPSection, l *slog.Logger) *Server {
	if cfg == nil {
		cfg = &HTTPSection{}
	}
	if cfg.Addr == "" {
		cfg.Addr = ":8080"
	}
	if cfg.MaxBodyBytes == 0 {
		cfg.MaxBodyBytes = 1 << 20
	}
	if cfg.MaxUploadBytes <= 0 {
		cfg.MaxUploadBytes = DefaultMaxUploadBytes
	}
	if cfg.MaxUploadFiles <= 0 {
		cfg.MaxUploadFiles = DefaultMaxUploadFiles
	}
	if cfg.ReadHeaderTimeout <= 0 {
		cfg.ReadHeaderTimeout = defaultReadHeaderTimeout
	}
	if cfg.IdleTimeout <= 0 {
		cfg.IdleTimeout = defaultIdleTimeout
	}
	if cfg.MaxHeaderBytes <= 0 {
		cfg.MaxHeaderBytes = defaultMaxHeaderBytes
	}
	if cfg.ShutdownTimeout == 0 {
		cfg.ShutdownTimeout = 10 * time.Second
	}
	if cfg.TLSMinVersion == "" {
		cfg.TLSMinVersion = defaultTLSMinVersion
	}
	if l == nil {
		l = slog.Default()
	}

	// Ошибку разбора вернёт Init, а middleware продолжит работать без
	// доверенных прокси: X-Forwarded-For в этом случае игнорируется.
	clientIP, cfgErr := TrustedProxies(cfg.TrustedProxies)
	if cfgErr != nil {
		clientIP = clientIPMiddleware(nil)
	}
	pprofNets, pprofErr := parsePprofNets(cfg.PprofAllowCIDR)
	if pprofErr != nil {
		cfgErr = errors.Join(cfgErr, pprofErr)
	}

	r := NewRouter()
	r.SetUploadConfig(UploadConfig{
		MaxBytes:     cfg.MaxUploadBytes,
		MaxFiles:     cfg.MaxUploadFiles,
		AllowedTypes: cfg.AllowedUploadTypes,
	})
	r.RegisterMiddleware(MWRecover, Recover())
	// Security-headers идёт сразу после recover: заголовки попадают и в ответы
	// встроенных обработчиков (404/405), и в panic-ответ Recover.
	if !cfg.SecurityHeadersDisabled {
		r.RegisterMiddleware(MWSecurityHeaders, SecurityHeadersWithCSP(cfg.CSP))
	}
	r.RegisterMiddleware(MWRequestID, RequestID())
	r.RegisterMiddleware(MWClientIP, clientIP)
	r.RegisterMiddleware(MWAccessLog, AccessLog(l))
	// Проверка Host идёт после access-log, чтобы отказ 400 тоже попадал в лог,
	// и до создания scope: запрос с чужим Host не должен выполнять хендлеры.
	if len(cfg.TrustedHosts) > 0 {
		r.RegisterMiddleware(MWTrustedHosts, TrustedHosts(cfg.TrustedHosts))
	}
	r.RegisterMiddleware(MWScope, Scopes(c))
	r.RegisterMiddleware(MWBodyLimit, BodyLimit(cfg.MaxBodyBytes))
	applyGlobalMiddleware(r)

	return &Server{container: c, cfg: cfg, log: l, router: r, cfgErr: cfgErr, pprofNets: pprofNets}
}

// Router возвращает роутер (для тестов и интроспекции).
func (s *Server) Router() *Router { return s.router }

// Init собирает маршруты и запускает listener.
func (s *Server) Init(ctx context.Context) error {
	if s.cfgErr != nil {
		return s.cfgErr
	}
	tlsConf, err := s.tlsSettings()
	if err != nil {
		return err
	}
	s.registerMiddlewareProviders()

	target := s.router
	if s.cfg.BasePath != "" {
		target = s.router.Group(s.cfg.BasePath)
	}

	var routables []Routable
	if s.container != nil {
		for _, inst := range s.container.All() {
			if r, ok := inst.(Routable); ok {
				routables = append(routables, r)
			}
		}
	}
	for _, r := range routables {
		r.Routes(target)
	}
	s.registerPprof(target)

	if err := s.router.FreezeDefault(); err != nil {
		return fmt.Errorf("web: routes: %w", err)
	}

	routes := s.router.Routes()
	if len(routes) == 0 {
		s.log.Warn("web: no routes registered, server is idle")
		return nil
	}
	if s.cfg.LogRoutes {
		for _, rt := range routes {
			s.log.Info("route", "method", rt.Method, "path", rt.Pattern, "handler", rt.Name)
		}
	}

	ln, err := net.Listen("tcp", s.cfg.Addr)
	if err != nil {
		return fmt.Errorf("web: listen %s: %w", s.cfg.Addr, err)
	}

	h := s.newHTTPServer(tlsConf)

	s.mu.Lock()
	s.http = h
	s.addr = ln.Addr().String()
	s.mu.Unlock()

	go func() {
		var err error
		if tlsConf != nil {
			// Сертификат уже прочитан в tlsSettings: пустые пути его не
			// перечитывают, а HTTP/2 включается сам.
			err = h.ServeTLS(ln, "", "")
		} else {
			err = h.Serve(ln)
		}
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.log.Error("web: serve failed", "err", err)
		}
	}()
	s.log.Info("web: listening", "addr", s.addr, "routes", len(routes), "tls", tlsConf != nil, "tls_min_version", s.cfg.TLSMinVersion)
	return nil
}

// newHTTPServer собирает http.Server из секции. ReadHeaderTimeout, IdleTimeout
// и MaxHeaderBytes к этому моменту уже заполнены NewServer; ReadTimeout и
// WriteTimeout передаются как есть — 0 означает «без ограничения».
func (s *Server) newHTTPServer(tlsConf *tls.Config) *http.Server {
	return &http.Server{
		Handler:           s.router,
		TLSConfig:         tlsConf,
		ReadTimeout:       s.cfg.ReadTimeout,
		WriteTimeout:      s.cfg.WriteTimeout,
		ReadHeaderTimeout: s.cfg.ReadHeaderTimeout,
		IdleTimeout:       s.cfg.IdleTimeout,
		MaxHeaderBytes:    s.cfg.MaxHeaderBytes,
	}
}

// tlsSettings проверяет TLS-часть секции и собирает конфигурацию.
//
// Возвращает nil-конфигурацию, если сертификат и ключ не заданы. Пара
// читается сразу: ошибка в файлах должна быть видна из Init, а не из
// горутины Serve. Неполная пара cert/key или неизвестная версия TLS — ошибка.
// TLS 1.0/1.1 допускаются только с AllowLegacyTLS (и логируются warn'ом).
func (s *Server) tlsSettings() (*tls.Config, error) {
	if s.cfg.TLSMinVersion == "" {
		s.cfg.TLSMinVersion = defaultTLSMinVersion
	}
	version, err := parseTLSVersion(s.cfg.TLSMinVersion)
	if err != nil {
		return nil, err
	}
	if version < tls.VersionTLS12 {
		if !s.cfg.AllowLegacyTLS {
			return nil, fmt.Errorf("web: tls_min_version %q is insecure, set allow_legacy_tls to enable TLS 1.0/1.1", s.cfg.TLSMinVersion)
		}
		s.log.Warn("web: insecure TLS version enabled", "tls_min_version", s.cfg.TLSMinVersion)
	}

	certFile, keyFile := s.cfg.TLSCert, s.cfg.TLSKey
	if certFile == "" && keyFile == "" {
		return nil, nil
	}
	if certFile == "" || keyFile == "" {
		return nil, errors.New("web: tls_cert and tls_key must be set together")
	}
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, fmt.Errorf("web: load tls key pair: %w", err)
	}
	return &tls.Config{
		MinVersion:   version,
		Certificates: []tls.Certificate{cert},
	}, nil
}

// parseTLSVersion переводит строку конфига ("1.2", "TLS1.3", ...) в константу
// crypto/tls. Пустая строка — версия по умолчанию.
func parseTLSVersion(v string) (uint16, error) {
	s := strings.TrimSpace(strings.ToLower(v))
	s = strings.TrimPrefix(s, "tls")
	switch strings.TrimSpace(s) {
	case "", defaultTLSMinVersion:
		return tls.VersionTLS12, nil
	case "1.0":
		return tls.VersionTLS10, nil
	case "1.1":
		return tls.VersionTLS11, nil
	case "1.3":
		return tls.VersionTLS13, nil
	}
	return 0, fmt.Errorf("web: unknown tls_min_version %q, want 1.0, 1.1, 1.2 or 1.3", v)
}

// Shutdown мягко останавливает сервер с таймаутом.
func (s *Server) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	h := s.http
	s.mu.Unlock()
	if h == nil {
		return nil
	}

	stopCtx := context.WithoutCancel(ctx)
	if s.cfg.ShutdownTimeout > 0 {
		var cancel context.CancelFunc
		stopCtx, cancel = context.WithTimeout(stopCtx, s.cfg.ShutdownTimeout)
		defer cancel()
	}

	err := h.Shutdown(stopCtx)
	if errors.Is(err, context.DeadlineExceeded) {
		_ = h.Close()
	}
	return err
}

// Addr возвращает фактический адрес listener (после Init).
func (s *Server) Addr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.addr
}

// registerMiddlewareProviders автоматически ставит в глобальную цепочку
// middleware компонентов, реализующих MiddlewareProvider (CORS, rate limit).
//
// Провайдеры упорядочены по MiddlewarePriority (меньше — снаружи). Провайдеры,
// реализующие middlewareAfterAuth (rate limit по subject), и все следующие за
// ними по приоритету вставляются после MWAuth — иначе principal ещё не в
// контексте, и ключ молча деградирует до IP.
func (s *Server) registerMiddlewareProviders() {
	if s.container == nil {
		return
	}
	var providers []MiddlewareProvider
	for _, inst := range s.container.All() {
		mp, ok := inst.(MiddlewareProvider)
		if !ok {
			continue
		}
		if idProv, ok := mp.(middlewareID); ok && idProv.MiddlewareID() == MWAuth {
			if !s.router.HasMiddleware(MWAuth) {
				if s.router.HasMiddleware(MWScope) {
					s.router.RegisterMiddlewareAfter(MWScope, MWAuth, mp.Middleware())
				} else {
					s.router.RegisterMiddleware(MWAuth, mp.Middleware())
				}
			}
			continue
		}
		providers = append(providers, mp)
	}
	sort.SliceStable(providers, func(i, j int) bool {
		return providerPriority(providers[i]) < providerPriority(providers[j])
	})

	hasAuth := s.router.HasMiddleware(MWAuth)
	split := len(providers)
	for i, mp := range providers {
		if providerAfterAuth(mp) {
			split = i
			break
		}
	}

	if hasAuth {
		// Перед auth: вставка по возрастанию приоритета перед MWAuth
		// сохраняет порядок (каждый следующий становится ближе к auth).
		for i := 0; i < split; i++ {
			s.router.RegisterMiddlewareBefore(MWAuth, providerID(i), providers[i].Middleware())
		}
		// После auth: цепочка строится от предыдущего провайдера.
		after := MWAuth
		for i := split; i < len(providers); i++ {
			id := providerID(i)
			s.router.RegisterMiddlewareAfter(after, id, providers[i].Middleware())
			after = id
		}
		return
	}

	// auth не подключён: сохраняем возрастание приоритета после body-limit
	// (или в конце цепочки). Провайдеру, которому нужен principal, это
	// заведомо не поможет — предупреждаем.
	anchor := ""
	if s.router.HasMiddleware(MWBodyLimit) {
		anchor = MWBodyLimit
	}
	for i, mp := range providers {
		id := providerID(i)
		if providerAfterAuth(mp) {
			s.log.Warn("web: middleware provider requires auth, but auth is not registered", "id", id)
		}
		if anchor == "" {
			s.router.RegisterMiddleware(id, mp.Middleware())
			continue
		}
		s.router.RegisterMiddlewareAfter(anchor, id, mp.Middleware())
		anchor = id
	}
}

// providerID — идентификатор auto-подключённого middleware провайдера.
func providerID(i int) string { return fmt.Sprintf("provider-%d", i) }

func providerPriority(mp MiddlewareProvider) int {
	if p, ok := mp.(middlewarePriority); ok {
		return p.MiddlewarePriority()
	}
	return 100
}

func providerAfterAuth(mp MiddlewareProvider) bool {
	p, ok := mp.(middlewareAfterAuth)
	return ok && p.MiddlewareAfterAuth()
}

// parsePprofNets разбирает PprofAllowCIDR. Пустой список означает сети по
// умолчанию (loopback и частные диапазоны).
func parsePprofNets(entries []string) ([]netip.Prefix, error) {
	if len(entries) == 0 {
		entries = defaultPprofAllowCIDR
	}
	var out []netip.Prefix
	for _, raw := range entries {
		entry := strings.TrimSpace(raw)
		if entry == "" {
			continue
		}
		prefix, err := netip.ParsePrefix(entry)
		if err != nil {
			return nil, fmt.Errorf("web: pprof_allow_cidr %q is not a CIDR network", entry)
		}
		out = append(out, prefix.Masked())
	}
	if len(out) == 0 {
		for _, entry := range defaultPprofAllowCIDR {
			prefix, err := netip.ParsePrefix(entry)
			if err != nil {
				return nil, err
			}
			out = append(out, prefix.Masked())
		}
	}
	return out, nil
}

// registerPprof монтирует net/http/pprof, если включено в flecta.http.
// Маршруты регистрируются в target, поэтому учитывается BasePath; доступ
// ограничен PprofAllowCIDR.
func (s *Server) registerPprof(target *Router) {
	if !s.cfg.Pprof {
		return
	}
	prefix := strings.TrimSuffix(s.cfg.PprofPrefix, "/")
	if prefix == "" {
		prefix = "/debug/pprof"
	}
	guard := func(h http.Handler) http.Handler { return s.pprofGuard(h) }
	target.GET(prefix+"/", Raw(guard(http.HandlerFunc(pprof.Index))))
	target.GET(prefix+"/cmdline", Raw(guard(http.HandlerFunc(pprof.Cmdline))))
	target.GET(prefix+"/profile", Raw(guard(http.HandlerFunc(pprof.Profile))))
	target.GET(prefix+"/symbol", Raw(guard(http.HandlerFunc(pprof.Symbol))))
	target.POST(prefix+"/symbol", Raw(guard(http.HandlerFunc(pprof.Symbol))))
	target.GET(prefix+"/trace", Raw(guard(http.HandlerFunc(pprof.Trace))))
	// Именованные профили: pprof.Index разбирает только корневой
	// /debug/pprof/, поэтому при BasePath имя берём из параметра маршрута.
	target.GET(prefix+"/{name...}", Raw(guard(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pprof.Handler(ParamsFrom(r.Context()).Get("name")).ServeHTTP(w, r)
	}))))
}

// pprofGuard отвечает 403 клиентам вне PprofAllowCIDR. Если IP клиента
// неизвестен, доступ запрещается (fail closed).
func (s *Server) pprofGuard(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip := ClientIP(r.Context())
		if ip == "" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		addr, err := netip.ParseAddr(ip)
		if err != nil {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		addr = addr.Unmap()
		for _, prefix := range s.pprofNets {
			if prefix.Contains(addr) {
				h.ServeHTTP(w, r)
				return
			}
		}
		http.Error(w, "forbidden", http.StatusForbidden)
	})
}
