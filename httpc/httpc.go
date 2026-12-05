// Package httpc — типизированный HTTP-клиент для flecta.
//
// Клиенты описываются секцией конфига flecta.httpc и создаются Manager:
//
//	clients:
//	  default:
//	    base_url: https://api.example.com
//	    timeout: 10s
//	    retries: 2
//	    retry_wait: 100ms
//	    headers:
//	      X-Api-Key: secret
//
// Поверх клиента работают типизированные JSON-хелперы Get/Post/Put/Patch/Delete,
// а Do даёт полный контроль над запросом и ответом.
//
// Безопасность URL. base_url обязан использовать https; http:// разрешён
// только для loopback (localhost, 127.0.0.0/8, ::1) или при явном
// allow_http: true. Абсолютный URL запроса разрешён только со схемой http или
// https. Учётные данные клиента (TokenSource → Authorization, заголовки из
// Headers) добавляются, только если host абсолютного URL совпадает с host
// BaseURL; на чужой host уходят лишь безопасные заголовки User-Agent и
// X-Request-ID. Сегмент ".." в пути и путь вне base-префикса отклоняются с
// ErrPathEscape, поэтому нормализация url.JoinPath не позволяет выйти из
// /api в /admin.
//
// Секреты в логах. Debug-логи запросов печатают URL без userinfo и без
// значений чувствительных query-параметров (token, access_token, api_key,
// apikey, key, secret, password, signature, sig): они заменяются на ***.
// Тело ответа попадает в текст *Error только при Debug=true и после редакции
// по именам полей (см. Error).
package httpc

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

const (
	// DefaultClientName — имя клиента, который возвращает Manager.Default.
	DefaultClientName = "default"

	defaultTimeout   = 10 * time.Second
	defaultRetryWait = 100 * time.Millisecond

	// maxRetryWait — верхняя граница экспоненциальной паузы между попытками.
	maxRetryWait = 30 * time.Second

	// maxRetryAfterLimit — жёсткий предел Retry-After даже при явном
	// max_retry_after: клиент не должен спать сколько угодно по чужому
	// заголовку.
	maxRetryAfterLimit = 5 * time.Minute

	// maxResponseBytes — предел чтения тела ответа (10 MiB).
	maxResponseBytes int64 = 10 << 20
)

// ErrPathEscape возвращается Do, если путь запроса содержит сегмент ".." или
// после нормализации выходит за base-путь клиента. Так относительный путь
// "/../../admin" и абсолютный URL "/api/../admin" не превращаются в /admin.
var ErrPathEscape = errors.New("httpc: request URL escapes base path")

// ClientConfig — параметры одного именованного клиента.
type ClientConfig struct {
	// BaseURL — база для относительных путей. Только https; http://
	// допускается для loopback либо при AllowHTTP=true.
	BaseURL string        `json:"base_url" validate:"required"`
	Timeout time.Duration `json:"timeout" default:"10s"`
	Retries int           `json:"retries" default:"0"`
	// RetryWait — базовая пауза экспоненциального backoff.
	RetryWait time.Duration `json:"retry_wait" default:"100ms"`
	// MaxRetryAfter — предел паузы из заголовка Retry-After. Ноль означает
	// maxRetryWait (30s); значение всё равно ограничено maxRetryAfterLimit.
	MaxRetryAfter time.Duration `json:"max_retry_after"`
	// AllowHTTP разрешает base_url с http:// вне loopback. Без него
	// plaintext-адрес — ошибка конфигурации: API-ключи и токены не должны
	// уходить открытым текстом.
	AllowHTTP bool `json:"allow_http"`
	// AllowAbsoluteURLs разрешает передавать в Get/Post абсолютный URL.
	// По умолчанию false: абсолютный URL — ошибка ErrAbsoluteURL.
	AllowAbsoluteURLs bool `json:"allow_absolute_urls"`
	// AllowedHosts — allowlist хостов (host или host:port) для абсолютных
	// URL. Обязателен при AllowAbsoluteURLs=true; чужие хосты отклоняются.
	AllowedHosts []string `json:"allowed_hosts"`
	// Debug включает отредактированный сниппет тела ответа в текст
	// *Error. По умолчанию тело в ошибку не попадает.
	Debug bool `json:"debug"`
	// DisableProxy отключает использование системных/окружения HTTP-прокси
	// (Transport.Proxy = nil), чтобы локальный трафик не зацикливался.
	DisableProxy bool `json:"disable_proxy"`
	// Headers — заголовки клиента (API-ключи и т.п.). На чужой host
	// абсолютного URL они не отправляются.
	Headers map[string]string `json:"headers"`
}

// Section — секция конфига flecta.httpc.
type Section struct {
	Clients map[string]ClientConfig `json:"clients"`
}

// Manager — набор именованных клиентов, собранных из Section.
type Manager struct {
	clients map[string]*Client
}

// NewManager проверяет base_url каждого клиента, применяет дефолты
// (timeout 10s, retry_wait 100ms) и создаёт клиентов.
//
// Пустая или nil секция допустима: Manager создаётся без клиентов, а
// Client/Default вернут ошибку. Это позволяет включать httpc.Enable даже
// без секции flecta.httpc в конфиге.
func NewManager(cfg *Section, log *slog.Logger) (*Manager, error) {
	if log == nil {
		log = slog.Default()
	}
	m := &Manager{clients: make(map[string]*Client)}
	if cfg == nil {
		return m, nil
	}

	names := make([]string, 0, len(cfg.Clients))
	for name := range cfg.Clients {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		if strings.TrimSpace(name) == "" {
			return nil, errors.New("httpc: client name must not be empty")
		}
		c, err := newClient(name, cfg.Clients[name], log)
		if err != nil {
			return nil, err
		}
		m.clients[name] = c
	}
	return m, nil
}

// Client возвращает копию именованного клиента. Копия нужна, чтобы
// WithHeader/WithTokenSource не меняли общий клиент менеджера.
func (m *Manager) Client(name string) (*Client, error) {
	if m == nil {
		return nil, errors.New("httpc: nil manager")
	}
	tpl, ok := m.clients[name]
	if !ok {
		return nil, fmt.Errorf("httpc: unknown client %q%s", name, m.known())
	}
	return tpl.clone(), nil
}

// Default возвращает клиент "default".
func (m *Manager) Default() (*Client, error) {
	return m.Client(DefaultClientName)
}

// known перечисляет настроенные имена клиентов для текста ошибки.
func (m *Manager) known() string {
	if len(m.clients) == 0 {
		return " (no clients configured)"
	}
	names := make([]string, 0, len(m.clients))
	for name := range m.clients {
		names = append(names, name)
	}
	sort.Strings(names)
	return " (configured: " + strings.Join(names, ", ") + ")"
}

// NewClient создаёт отдельного именованного клиента без Manager.
func NewClient(cfg ClientConfig, log *slog.Logger) (*Client, error) {
	return newClient(DefaultClientName, cfg, log)
}

// newClient собирает клиента и применяет дефолты конфига.
func newClient(name string, cfg ClientConfig, log *slog.Logger) (*Client, error) {
	base, err := parseBaseURL(cfg.BaseURL, cfg.AllowHTTP)
	if err != nil {
		return nil, fmt.Errorf("httpc: client %q: %w", name, err)
	}
	if cfg.AllowAbsoluteURLs && len(cfg.AllowedHosts) == 0 {
		return nil, fmt.Errorf("httpc: client %q: allow_absolute_urls requires a non-empty allowed_hosts allowlist", name)
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = defaultTimeout
	}
	if cfg.RetryWait <= 0 {
		cfg.RetryWait = defaultRetryWait
	}
	if cfg.Retries < 0 {
		cfg.Retries = 0
	}
	if cfg.MaxRetryAfter <= 0 {
		cfg.MaxRetryAfter = maxRetryWait
	}
	if cfg.MaxRetryAfter > maxRetryAfterLimit {
		cfg.MaxRetryAfter = maxRetryAfterLimit
	}
	if log == nil {
		log = slog.Default()
	}

	headers := make(http.Header, len(cfg.Headers))
	for key, value := range cfg.Headers {
		headers.Set(key, value)
	}

	var transport http.RoundTripper
	if cfg.DisableProxy {
		if baseTr, ok := http.DefaultTransport.(*http.Transport); ok {
			tr := baseTr.Clone()
			tr.Proxy = nil
			transport = tr
		} else {
			transport = &http.Transport{Proxy: nil}
		}
	}

	return &Client{
		name:       name,
		cfg:        cfg,
		base:       base,
		headers:    headers,
		http:       &http.Client{Timeout: cfg.Timeout, Transport: transport},
		streamHTTP: &http.Client{Transport: transport},
		log:        log,
	}, nil
}

// parseBaseURL проверяет, что base_url — абсолютный URL и что схема безопасна:
// https, либо http только для loopback или при allowHTTP.
func parseBaseURL(raw string, allowHTTP bool) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, errors.New("base_url is required")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid base_url %q: %w", raw, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" &&
		u.Scheme != "HTTP" && u.Scheme != "HTTPS" {
		return nil, fmt.Errorf("base_url must use https (or http for loopback/allow_http), got %q", raw)
	}
	if u.Host == "" {
		return nil, fmt.Errorf("base_url must be absolute, got %q", raw)
	}
	u.Scheme = strings.ToLower(u.Scheme)
	if u.Scheme == "http" && !allowHTTP && !isLoopbackURL(u) {
		return nil, fmt.Errorf("base_url %q uses plaintext http: use https or set allow_http: true (http is allowed for loopback only)", raw)
	}
	return u, nil
}

// isLoopbackURL сообщает, что host URL — loopback: localhost, 127.0.0.0/8 или
// ::1. Для таких адресов http:// не выходит за пределы машины, поэтому
// разработка и тесты не требуют allow_http.
func isLoopbackURL(u *url.URL) bool {
	if u == nil {
		return false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "localhost" {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback()
	}
	return false
}
