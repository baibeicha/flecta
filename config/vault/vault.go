package vault

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/baibeicha/flecta/config"
)

// Значения по умолчанию. Те же значения config.Loader подставляет по тегам
// default, поэтому секцию можно не описывать в файле целиком.
const (
	// DefaultMount — mount KV-движка по умолчанию.
	DefaultMount = "secret"
	// DefaultKVVersion — версия KV по умолчанию.
	DefaultKVVersion = 2
	// DefaultTimeout — таймаут одного запроса по умолчанию.
	DefaultTimeout = 5 * time.Second
	// DefaultWatchInterval — период опроса в Watch по умолчанию.
	DefaultWatchInterval = 30 * time.Second

	// maxResponseBytes ограничивает тело ответа: значения KV у Vault и так не
	// больше 1 MiB, а чтение без предела — способ съесть память.
	maxResponseBytes = 4 << 20
)

// Сентинельные ошибки. Сравниваются через errors.Is; для ответов Vault их
// выставляет *Error по HTTP-статусу.
var (
	// ErrNotFound — секрет отсутствует: 404 или null в data.
	ErrNotFound = errors.New("secret not found")
	// ErrForbidden — доступ запрещён (403).
	ErrForbidden = errors.New("permission denied")
	// ErrUnauthorized — токен не принят (401).
	ErrUnauthorized = errors.New("missing or invalid token")
	// ErrClosed — клиент закрыт Close.
	ErrClosed = errors.New("client is closed")
)

// Section — секция конфига flecta.vault.
type Section struct {
	// Addr — адрес Vault, например https://vault.internal:8200. Схема может
	// быть опущена — тогда используется https. http:// допускается только
	// для loopback или при AllowHTTP=true.
	Addr string `json:"addr" validate:"required"`
	// Token — токен Vault; уходит только в заголовке X-Vault-Token.
	Token config.Secret `json:"token"`
	// Mount — mount KV-движка.
	Mount string `json:"mount" default:"secret"`
	// Path — путь секрета по умолчанию: его читают Get и Watch с пустым path.
	Path string `json:"path" validate:"required"`
	// KVVersion — версия KV-движка: 1 или 2.
	KVVersion int `json:"kv_version" default:"2"`
	// Timeout — таймаут одного HTTP-запроса.
	Timeout time.Duration `json:"timeout" default:"5s"`
	// WatchInterval — период опроса в Watch.
	WatchInterval time.Duration `json:"watch_interval" default:"30s"`
	// AllowHTTP разрешает plaintext http:// вне loopback. Без него
	// незашифрованный адрес — ошибка: X-Vault-Token и сами секреты ушли бы
	// открытым текстом.
	AllowHTTP bool `json:"allow_http"`
}

// Validate проверяет поля, которые не выражаются тегами. Вызывается
// config.Loader при загрузке секции.
func (s *Section) Validate() error {
	switch s.KVVersion {
	case 0, 1, 2:
		return nil
	}
	return fmt.Errorf("kv_version: must be 1 or 2 (got %d)", s.KVVersion)
}

// Option настраивает Client поверх секции.
type Option func(*options)

// options — то, что можно переопределить опциями без правки секции.
type options struct {
	httpClient    *http.Client
	watchInterval time.Duration
}

// WithHTTPClient подменяет HTTP-клиент — например, для своего TLS, прокси или
// транспорта в тестах. Таймаут запроса всё равно задаётся секцией.
//
// Клиент копируется: CheckRedirect оборачивается запретом смены хоста
// (V-01), поэтому X-Vault-Token не уйдёт на чужой узел через редирект.
// Пользовательский CheckRedirect сохраняется и вызывается после проверки.
func WithHTTPClient(hc *http.Client) Option {
	return func(o *options) { o.httpClient = hc }
}

// WithWatchInterval задаёт период опроса Watch, перекрывая
// Section.WatchInterval.
func WithWatchInterval(d time.Duration) Option {
	return func(o *options) { o.watchInterval = d }
}

// Client — HTTP-клиент Vault KV.
//
// Безопасен для конкурентного использования: состояние меняет только Close
// (atomic), всё остальное — поля, заданные в конструкторе.
type Client struct {
	base          *url.URL
	token         config.Secret
	mount         string
	defaultPath   string
	kvVersion     int
	timeout       time.Duration
	watchInterval time.Duration
	http          *http.Client
	closed        atomic.Bool
}

// New создаёт клиента по секции. Сеть не трогается: первый запрос уходит из
// Get или Watch.
func New(cfg *Section) (*Client, error) { return NewWithOptions(cfg) }

// NewWithOptions создаёт клиента по секции с опциями.
//
// Невалидная секция — ошибка: пустой Addr или Path, схема не http(s), нет
// хоста, kv_version вне {1, 2}. Нулевые Mount, KVVersion, Timeout и
// WatchInterval заменяются значениями по умолчанию.
func NewWithOptions(cfg *Section, opts ...Option) (*Client, error) {
	if cfg == nil {
		return nil, errors.New("vault: nil config")
	}
	var o options
	o.watchInterval = cfg.WatchInterval
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}

	base, err := parseAddr(cfg.Addr, cfg.AllowHTTP)
	if err != nil {
		return nil, err
	}
	mount := strings.Trim(strings.TrimSpace(cfg.Mount), "/")
	if mount == "" {
		mount = DefaultMount
	}
	path := strings.Trim(strings.TrimSpace(cfg.Path), "/")
	if path == "" {
		return nil, errors.New("vault: path is required")
	}
	kv := cfg.KVVersion
	if kv == 0 {
		kv = DefaultKVVersion
	}
	if kv != 1 && kv != 2 {
		return nil, fmt.Errorf("vault: unsupported kv_version %d (want 1 or 2)", kv)
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	watchInterval := o.watchInterval
	if watchInterval <= 0 {
		watchInterval = DefaultWatchInterval
	}
	hc := o.httpClient
	if hc == nil {
		hc = &http.Client{Transport: cloneDefaultTransport()}
	}
	// Редиректы не должны уносить X-Vault-Token на другой хост: Go снимает
	// Authorization/Cookie при смене хоста, но произвольные заголовки — нет.
	hc = guardedClient(hc)

	return &Client{
		base:          base,
		token:         cfg.Token,
		mount:         mount,
		defaultPath:   path,
		kvVersion:     kv,
		timeout:       timeout,
		watchInterval: watchInterval,
		http:          hc,
	}, nil
}

// parseAddr разбирает адрес Vault. Адрес без схемы считается https; путь в
// адресе сохраняется как префикс (Vault за обратным прокси). http:// допустим
// только для loopback или при allowHTTP: иначе токен и секреты ушли бы
// plaintext.
func parseAddr(addr string, allowHTTP bool) (*url.URL, error) {
	raw := strings.TrimSpace(addr)
	if raw == "" {
		return nil, errors.New("vault: addr is required")
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("vault: invalid addr: %w", err)
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !allowHTTP && !isLoopbackHost(u.Hostname()) {
			return nil, fmt.Errorf("vault: plaintext http is allowed only for loopback or with allow_http: true (addr %q)", addr)
		}
	default:
		return nil, fmt.Errorf("vault: unsupported scheme %q (want http or https)", u.Scheme)
	}
	if u.Host == "" {
		return nil, errors.New("vault: addr has no host")
	}
	u.Path = strings.TrimSuffix(u.Path, "/")
	return u, nil
}

// isLoopbackHost сообщает, что host — loopback: localhost, 127.0.0.0/8 или ::1.
func isLoopbackHost(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if host == "localhost" {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

// maxRedirects — сколько переходов допускает клиент Vault.
const maxRedirects = 10

// guardedClient отдаёт копию клиента с CheckRedirect, который запрещает смену
// хоста (и downgrade https→http): X-Vault-Token не должен утечь на чужой
// узел через 307/308 от Vault или балансировщика. Пользовательский
// CheckRedirect сохраняется и вызывается после проверки.
func guardedClient(hc *http.Client) *http.Client {
	if hc == nil {
		return nil
	}
	cp := *hc
	user := hc.CheckRedirect
	cp.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= maxRedirects {
			return http.ErrUseLastResponse
		}
		if len(via) > 0 {
			origin := via[0].URL
			if origin == nil || req.URL == nil || !sameVaultHost(origin, req.URL) {
				return http.ErrUseLastResponse
			}
			if origin.Scheme == "https" && req.URL.Scheme != "https" {
				return http.ErrUseLastResponse
			}
		}
		if user != nil {
			return user(req, via)
		}
		return nil
	}
	return &cp
}

// sameVaultHost сравнивает host (с портом) без учёта регистра.
func sameVaultHost(a, b *url.URL) bool {
	return a != nil && b != nil && strings.EqualFold(a.Host, b.Host)
}

// cloneDefaultTransport отдаёт копию стандартного транспорта, чтобы Close
// освобождал только свои idle-соединения.
func cloneDefaultTransport() http.RoundTripper {
	if t, ok := http.DefaultTransport.(*http.Transport); ok {
		return t.Clone()
	}
	return http.DefaultTransport
}

// Get читает секрет по пути внутри mount и возвращает его поля.
//
// KV v2: запрос идёт на <mount>/data/<path>, поля берутся из data.data.
// KV v1: запрос идёт на <mount>/<path>, поля берутся из data. Пустой path
// означает Section.Path. Ответ без данных (data = null) — ErrNotFound;
// пустой объект — пустой секрет.
func (c *Client) Get(ctx context.Context, path string) (map[string]any, error) {
	if c == nil {
		return nil, errors.New("vault: nil client")
	}
	if c.closed.Load() {
		return nil, fmt.Errorf("vault: get: %w", ErrClosed)
	}
	secretPath, err := c.secretPath(path)
	if err != nil {
		return nil, err
	}
	return c.get(ctx, secretPath)
}

// get выполняет один запрос за секретом.
func (c *Client) get(ctx context.Context, secretPath string) (map[string]any, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.secretURL(secretPath), nil)
	if err != nil {
		return nil, fmt.Errorf("vault: get %q: %w", secretPath, err)
	}
	req.Header.Set("Accept", "application/json")
	if token := c.token.Reveal(); token != "" {
		req.Header.Set("X-Vault-Token", token)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("vault: get %q: %w", secretPath, err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := readBody(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("vault: get %q: %w", secretPath, err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, &Error{
			StatusCode: resp.StatusCode,
			Method:     http.MethodGet,
			Path:       secretPath,
			Errors:     vaultErrors(body),
		}
	}
	return decodeSecret(body, c.kvVersion, secretPath)
}

// secretPath нормализует путь: пустой означает Section.Path, крайние слеши
// срезаются.
func (c *Client) secretPath(path string) (string, error) {
	p := strings.Trim(strings.TrimSpace(path), "/")
	if p == "" {
		p = c.defaultPath
	}
	if p == "" {
		return "", errors.New("vault: secret path is required")
	}
	return p, nil
}

// secretURL собирает URL запроса с учётом версии KV и префикса в Addr.
func (c *Client) secretURL(secretPath string) string {
	u := *c.base
	var b strings.Builder
	b.WriteString(strings.TrimSuffix(u.Path, "/"))
	b.WriteString("/v1/")
	b.WriteString(c.mount)
	b.WriteByte('/')
	if c.kvVersion == 2 {
		b.WriteString("data/")
	}
	b.WriteString(secretPath)
	u.Path = b.String()
	u.RawPath = ""
	return u.String()
}

// readBody читает тело ответа с ограничением размера.
func readBody(r io.Reader) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(r, maxResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}
	if len(body) > maxResponseBytes {
		return nil, fmt.Errorf("response exceeds %d bytes", maxResponseBytes)
	}
	return body, nil
}

// decodeSecret разбирает конверт Vault и достаёт поля секрета.
func decodeSecret(body []byte, kvVersion int, path string) (map[string]any, error) {
	var envelope struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return nil, fmt.Errorf("vault: get %q: decode response: %w", path, err)
	}

	data := envelope.Data
	if kvVersion == 2 {
		var payload struct {
			Data json.RawMessage `json:"data"`
		}
		if len(data) > 0 {
			if err := json.Unmarshal(data, &payload); err != nil {
				return nil, fmt.Errorf("vault: get %q: decode data: %w", path, err)
			}
		}
		data = payload.Data
	}

	if len(data) == 0 || string(data) == "null" {
		return nil, fmt.Errorf("vault: get %q: %w", path, ErrNotFound)
	}
	var secret map[string]any
	if err := json.Unmarshal(data, &secret); err != nil {
		return nil, fmt.Errorf("vault: get %q: decode secret: %w", path, err)
	}
	if secret == nil {
		return nil, fmt.Errorf("vault: get %q: %w", path, ErrNotFound)
	}
	return secret, nil
}

// vaultErrors вытаскивает массив errors из тела ответа. Тело целиком в
// ошибку не попадает: Vault может вернуть в нём значения секрета.
func vaultErrors(body []byte) []string {
	var envelope struct {
		Errors []string `json:"errors"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return nil
	}
	return envelope.Errors
}

// Close закрывает клиента: дальнейшие Get и Watch возвращают ErrClosed.
// Идемпотентен; освобождает idle-соединения HTTP-клиента.
func (c *Client) Close() error {
	if c == nil {
		return nil
	}
	if c.closed.Swap(true) {
		return nil
	}
	c.http.CloseIdleConnections()
	return nil
}

// Shutdown реализует lifecycle-контракт flecta: DI вызывает его при
// app.Close, поэтому клиент, зарегистрированный Enable, закрывается сам.
func (c *Client) Shutdown(context.Context) error { return c.Close() }

// Error — ответ Vault с ошибочным HTTP-статусом.
//
// Errors — разобранный массив errors из тела; сырое тело не сохраняется.
type Error struct {
	StatusCode int
	Method     string
	Path       string
	Errors     []string
}

// Error реализует error.
func (e *Error) Error() string {
	var b strings.Builder
	b.WriteString("vault: ")
	b.WriteString(e.Method)
	b.WriteString(" ")
	b.WriteString(e.Path)
	b.WriteString(": status ")
	b.WriteString(strconv.Itoa(e.StatusCode))
	if len(e.Errors) > 0 {
		b.WriteString(": ")
		b.WriteString(strings.Join(e.Errors, "; "))
	}
	return b.String()
}

// Is сопоставляет статус ответа с сентинельными ошибками.
func (e *Error) Is(target error) bool {
	switch target {
	case ErrNotFound:
		return e.StatusCode == http.StatusNotFound
	case ErrForbidden:
		return e.StatusCode == http.StatusForbidden
	case ErrUnauthorized:
		return e.StatusCode == http.StatusUnauthorized
	}
	return false
}
