package consul

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	// DefaultAddr — адрес HTTP API Consul по умолчанию.
	DefaultAddr = "http://127.0.0.1:8500"
	// DefaultPrefix — префикс KV по умолчанию.
	DefaultPrefix = "flecta"
	// DefaultTimeout — таймаут одного запроса по умолчанию.
	DefaultTimeout = 5 * time.Second

	// maxResponseBytes ограничивает тело ответа: рекурсивный список KV может
	// быть большим, но чтение без предела — способ съесть память.
	maxResponseBytes = 16 << 20
)

// Сентинельные ошибки. Сравниваются через errors.Is; для ответов Consul их
// выставляет *Error по HTTP-статусу.
var (
	// ErrNotFound — ключ отсутствует (404) или список пуст.
	ErrNotFound = errors.New("key not found")
	// ErrForbidden — доступ запрещён (403, обычно ACL).
	ErrForbidden = errors.New("permission denied")
	// ErrUnauthorized — токен не принят (401).
	ErrUnauthorized = errors.New("missing or invalid token")
	// ErrClosed — клиент закрыт Close.
	ErrClosed = errors.New("client is closed")
)

// Section — секция конфига flecta.consul.
type Section struct {
	// Addr — адрес HTTP API Consul, например http://127.0.0.1:8500.
	// Схема http или https; без схемы подставляется http.
	Addr string `json:"addr" default:"http://127.0.0.1:8500"`
	// Token — ACL-токен Consul; уходит только в заголовке X-Consul-Token.
	Token config.Secret `json:"token"`
	// Prefix — корень KV, от которого считаются Get и List.
	Prefix string `json:"prefix" default:"flecta"`
	// Datacenter — датацентр Consul (параметр dc); пусто — датацентр агента.
	Datacenter string `json:"datacenter"`
	// Timeout — таймаут одного HTTP-запроса.
	Timeout time.Duration `json:"timeout" default:"5s"`
}

// Option настраивает Client поверх секции.
type Option func(*options)

// options — то, что можно переопределить опциями без правки секции.
type options struct {
	httpClient *http.Client
}

// WithHTTPClient подменяет HTTP-клиент — например, для своего TLS, прокси или
// транспорта в тестах. Таймаут запроса всё равно задаётся секцией.
func WithHTTPClient(hc *http.Client) Option {
	return func(o *options) { o.httpClient = hc }
}

// Client — HTTP-клиент Consul KV.
//
// Безопасен для конкурентного использования: состояние меняет только Close
// (atomic), всё остальное — поля, заданные в конструкторе.
type Client struct {
	base       *url.URL
	token      config.Secret
	prefix     string
	datacenter string
	timeout    time.Duration
	http       *http.Client
	closed     atomic.Bool
}

// New создаёт клиента по секции. Сеть не трогается: первый запрос уходит из
// Get или List.
func New(cfg *Section) (*Client, error) { return NewWithOptions(cfg) }

// NewWithOptions создаёт клиента по секции с опциями.
//
// Нулевые Addr, Prefix и Timeout заменяются значениями по умолчанию.
// Невалидный адрес (не http/https, без хоста) — ошибка.
func NewWithOptions(cfg *Section, opts ...Option) (*Client, error) {
	if cfg == nil {
		return nil, errors.New("consul: nil config")
	}
	var o options
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}

	addr := strings.TrimSpace(cfg.Addr)
	if addr == "" {
		addr = DefaultAddr
	}
	base, err := parseAddr(addr)
	if err != nil {
		return nil, err
	}

	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	hc := o.httpClient
	if hc == nil {
		hc = &http.Client{
			Transport:     cloneDefaultTransport(),
			CheckRedirect: sameHostRedirects,
		}
	}

	return &Client{
		base:       base,
		token:      cfg.Token,
		prefix:     normalizePrefix(cfg.Prefix),
		datacenter: strings.TrimSpace(cfg.Datacenter),
		timeout:    timeout,
		http:       hc,
	}, nil
}

// parseAddr разбирает адрес Consul. Адрес без схемы считается http; путь в
// адресе сохраняется как префикс (Consul за обратным прокси).
func parseAddr(addr string) (*url.URL, error) {
	raw := strings.TrimSpace(addr)
	if raw == "" {
		return nil, errors.New("consul: addr is required")
	}
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("consul: invalid addr: %w", err)
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
	default:
		return nil, fmt.Errorf("consul: unsupported scheme %q (want http or https)", u.Scheme)
	}
	if u.Host == "" {
		return nil, errors.New("consul: addr has no host")
	}
	u.Scheme = strings.ToLower(u.Scheme)
	u.Path = strings.TrimSuffix(u.Path, "/")
	u.RawPath = ""
	u.RawQuery = ""
	u.Fragment = ""
	return u, nil
}

// normalizePrefix срезает пробелы и крайние слеши. Пустой префикс означает
// DefaultPrefix.
func normalizePrefix(prefix string) string {
	p := strings.Trim(strings.TrimSpace(prefix), "/")
	if p == "" {
		return DefaultPrefix
	}
	return p
}

// cloneDefaultTransport отдаёт копию стандартного транспорта, чтобы Close
// освобождал только свои idle-соединения.
func cloneDefaultTransport() http.RoundTripper {
	if t, ok := http.DefaultTransport.(*http.Transport); ok {
		return t.Clone()
	}
	return http.DefaultTransport
}

// sameHostRedirects не даёт увести X-Consul-Token на другой хост: stdlib
// копирует произвольные заголовки при редиректе, а токен — секрет.
func sameHostRedirects(req *http.Request, via []*http.Request) error {
	if len(via) == 0 {
		return nil
	}
	if !strings.EqualFold(req.URL.Host, via[0].URL.Host) {
		return fmt.Errorf("consul: refusing redirect to another host %q", req.URL.Host)
	}
	if len(via) >= 10 {
		return errors.New("consul: stopped after 10 redirects")
	}
	return nil
}

// Get читает ключ prefix+"/"+key и возвращает его как набор полей.
//
// Значение ключа — JSON или plain-строка. JSON-объект возвращается как есть,
// любое другое значение оборачивается в map под последним сегментом ключа:
//
//	Get(ctx, "db")     // flecta/db = {"host":"db.internal"} → {"host":"db.internal"}
//	Get(ctx, "db/dsn") // flecta/db/dsn = "postgres://..."  → {"dsn":"postgres://..."}
//
// Пустой key означает сам префикс. Пустое значение (Value = null или пустая
// base64-строка) — пустая строка; JSON null внутри значения остаётся nil.
// Ответ Consul без ключа — ErrNotFound.
func (c *Client) Get(ctx context.Context, key string) (map[string]any, error) {
	if err := c.ready("get"); err != nil {
		return nil, err
	}
	path := c.kvPath(key)
	pairs, err := c.request(ctx, "get", path, false)
	if err != nil {
		return nil, err
	}
	value, err := decodeValue(pairs[0])
	if err != nil {
		return nil, fmt.Errorf("consul: get %q: %w", path, err)
	}
	if obj, ok := value.(map[string]any); ok {
		return obj, nil
	}
	return map[string]any{leafName(path): value}, nil
}

// List читает все ключи под <Section.Prefix>/<prefix>/ рекурсивно.
//
// Ключи возвращаются относительно корня списка: List(ctx, "db") для
// flecta/db/host отдаёт map["host"]. Вложенность сохраняется в имени:
// flecta/db/pool/size → map["pool/size"]. Ключи-каталоги (имена с завершающим
// слешем) пропускаются. Точный ключ flecta/db в список не входит — его читает
// Get; завершающий слеш заодно отсекает соседей с общим строковым префиксом
// (flecta/db-extra). Пустой prefix означает весь Section.Prefix; пустой ответ —
// ErrNotFound.
func (c *Client) List(ctx context.Context, prefix string) (map[string]any, error) {
	if err := c.ready("list"); err != nil {
		return nil, err
	}
	root := c.listRoot(prefix)
	pairs, err := c.request(ctx, "list", root, true)
	if err != nil {
		return nil, err
	}

	out := make(map[string]any, len(pairs))
	for _, pair := range pairs {
		if strings.HasSuffix(pair.Key, "/") {
			continue
		}
		rel := strings.TrimPrefix(pair.Key, root)
		if rel == "" || rel == pair.Key {
			continue
		}
		value, err := decodeValue(pair)
		if err != nil {
			return nil, fmt.Errorf("consul: list %q: %q: %w", root, rel, err)
		}
		out[rel] = value
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("consul: list %q: %w", root, ErrNotFound)
	}
	return out, nil
}

// ready проверяет состояние клиента.
func (c *Client) ready(op string) error {
	if c == nil {
		return fmt.Errorf("consul: %s: nil client", op)
	}
	if c.closed.Load() {
		return fmt.Errorf("consul: %s: %w", op, ErrClosed)
	}
	if c.base == nil || c.http == nil {
		return fmt.Errorf("consul: %s: client is not initialized", op)
	}
	return nil
}

// kvPath собирает полный путь ключа: prefix+"/"+key. Пустой key — префикс.
func (c *Client) kvPath(key string) string {
	k := strings.Trim(strings.TrimSpace(key), "/")
	if k == "" {
		return c.prefix
	}
	return c.prefix + "/" + k
}

// listRoot собирает корень рекурсивного списка. Завершающий слеш обязателен:
// он отсекает точный ключ, равный корню.
func (c *Client) listRoot(prefix string) string {
	p := strings.Trim(strings.TrimSpace(prefix), "/")
	if p == "" {
		return c.prefix + "/"
	}
	return c.prefix + "/" + p + "/"
}

// request выполняет один GET к /v1/kv и разбирает конверт Consul.
func (c *Client) request(ctx context.Context, op, path string, recurse bool) ([]kvPair, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.kvURL(path, recurse), nil)
	if err != nil {
		return nil, fmt.Errorf("consul: %s %q: %w", op, path, err)
	}
	req.Header.Set("Accept", "application/json")
	if token := c.token.Reveal(); token != "" {
		req.Header.Set("X-Consul-Token", token)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("consul: %s %q: %w", op, path, err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := readBody(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("consul: %s %q: %w", op, path, err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, &Error{
			StatusCode: resp.StatusCode,
			Method:     http.MethodGet,
			Path:       path,
		}
	}

	pairs, err := decodePairs(body)
	if err != nil {
		return nil, fmt.Errorf("consul: %s %q: %w", op, path, err)
	}
	if len(pairs) == 0 {
		return nil, fmt.Errorf("consul: %s %q: %w", op, path, ErrNotFound)
	}
	return pairs, nil
}

// kvURL собирает URL запроса с учётом префикса в Addr и датацентра.
func (c *Client) kvURL(path string, recurse bool) string {
	u := *c.base
	u.Path = strings.TrimSuffix(u.Path, "/") + "/v1/kv/" + path
	u.RawPath = ""

	parts := make([]string, 0, 2)
	if c.datacenter != "" {
		parts = append(parts, "dc="+url.QueryEscape(c.datacenter))
	}
	if recurse {
		parts = append(parts, "recurse")
	}
	u.RawQuery = strings.Join(parts, "&")
	return u.String()
}

// kvPair — элемент ответа Consul KV. Нужны только Key и Value: остальные поля
// (Flags, индексы, Session) для конфига не важны.
type kvPair struct {
	Key   string  `json:"Key"`
	Value *string `json:"Value"`
}

// decodePairs разбирает JSON-массив ответа Consul.
func decodePairs(body []byte) ([]kvPair, error) {
	var pairs []kvPair
	if err := json.Unmarshal(body, &pairs); err != nil {
		return nil, fmt.Errorf("decode response: %w", err)
	}
	return pairs, nil
}

// decodeValue декодирует base64-значение ключа.
//
// Пустое или null-значение — пустая строка. Валидный JSON (объект, массив,
// строка, число, bool, null) разбирается как JSON; всё остальное считается
// plain-строкой и возвращается как есть.
func decodeValue(pair kvPair) (any, error) {
	if pair.Value == nil {
		return "", nil
	}
	raw, err := base64.StdEncoding.DecodeString(*pair.Value)
	if err != nil {
		return nil, fmt.Errorf("decode value: %w", err)
	}
	if len(raw) == 0 {
		return "", nil
	}
	var v any
	if err := json.Unmarshal(raw, &v); err == nil {
		return v, nil
	}
	return string(raw), nil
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

// leafName возвращает последний сегмент пути ключа.
func leafName(path string) string {
	if i := strings.LastIndexByte(path, '/'); i >= 0 {
		path = path[i+1:]
	}
	if path == "" {
		return "value"
	}
	return path
}

// Close закрывает клиента: дальнейшие Get и List возвращают ErrClosed.
// Идемпотентен; освобождает idle-соединения HTTP-клиента.
func (c *Client) Close() error {
	if c == nil {
		return nil
	}
	if c.closed.Swap(true) {
		return nil
	}
	if c.http != nil {
		c.http.CloseIdleConnections()
	}
	return nil
}

// Shutdown реализует lifecycle-контракт flecta: DI вызывает его при
// app.Close, поэтому клиент, зарегистрированный Enable, закрывается сам.
func (c *Client) Shutdown(context.Context) error { return c.Close() }

// Error — ответ Consul с ошибочным HTTP-статусом.
//
// Тело ответа в ошибку не попадает: Consul умеет возвращать в нём подробности
// ACL, а они не должны оседать в логах вместе с путями конфига.
type Error struct {
	StatusCode int
	Method     string
	Path       string
}

// Error реализует error.
func (e *Error) Error() string {
	msg := "consul: " + e.Method + " " + e.Path + ": status " + strconv.Itoa(e.StatusCode)
	if text := http.StatusText(e.StatusCode); text != "" {
		msg += " " + text
	}
	return msg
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
