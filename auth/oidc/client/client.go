// Package client — OAuth2 client credentials для flecta: пул именованных
// M2M-клиентов с discovery токен-эндпоинта и кэшем access-токенов.
//
// Клиенты описываются секцией flecta.oauthclients:
//
//	{
//	  "clients": {
//	    "billing": {
//	      "issuer": "https://idp.example.com",
//	      "client_id": "billing",
//	      "client_secret": "s3cret",
//	      "scopes": ["billing.read"],
//	      "audience": "https://api.example.com"
//	    }
//	  }
//	}
//
// Использование:
//
//	clients, err := client.New(ctx, section)
//	if err != nil {
//		return err
//	}
//	token, err := clients.Token(ctx, "billing")
//	httpClient := clients.HTTPClient("billing")
//
// DPoP (RFC 9449) для M2M включается опцией WithDPoP: запрос токена уходит с
// proof-заголовком, а ресурсные запросы — с Authorization: DPoP и proof,
// привязанным к методу, URL и access token.
//
//	key, err := dpop.GenerateKey()
//	clients, err := client.New(ctx, section, client.WithDPoP(key))
package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/clientcredentials"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/auth/oidc/dpop"
	"github.com/baibeicha/flecta/config"
)

const (
	// expiryDelta — запас до истечения токена, при котором кэш считается
	// протухшим: токен обновляется заранее, не дожидаясь 401.
	expiryDelta = 30 * time.Second

	// wellKnownPath — путь discovery-документа относительно issuer.
	wellKnownPath = "/.well-known/openid-configuration"

	// maxDiscoveryBody — предел размера читаемого discovery-документа.
	maxDiscoveryBody = 1 << 20

	// defaultHTTPTimeout — таймаут HTTP-запросов discovery и device flow.
	defaultHTTPTimeout = 15 * time.Second
)

// Ошибки пакета.
var (
	// ErrNilSection возвращается, если New получил nil вместо секции.
	ErrNilSection = errors.New("oidc/client: nil section")

	// ErrNoIssuer возвращается, если у клиента не задан issuer.
	ErrNoIssuer = errors.New("oidc/client: issuer is required")

	// ErrUnknownClient возвращается для незарегистрированного имени клиента.
	ErrUnknownClient = errors.New("oidc/client: unknown client")

	// ErrDiscovery возвращается, когда discovery-документ не удалось получить
	// или разобрать.
	ErrDiscovery = errors.New("oidc/client: discovery failed")

	// ErrNoTokenEndpoint возвращается, когда discovery-документ не содержит
	// token_endpoint.
	ErrNoTokenEndpoint = errors.New("oidc/client: discovery document has no token_endpoint")

	// ErrNoDeviceEndpoint возвращается, когда для device flow нужен
	// device_authorization_endpoint, а discovery-документ его не содержит.
	ErrNoDeviceEndpoint = errors.New("oidc/client: discovery document has no device_authorization_endpoint")
)

// Config — настройки одного client-credentials клиента.
type Config struct {
	Issuer       string        `json:"issuer" validate:"required"`
	ClientID     string        `json:"client_id" validate:"required"`
	ClientSecret config.Secret `json:"client_secret"`
	Scopes       []string      `json:"scopes"`
	DeviceScopes []string      `json:"device_scopes"` // scope device flow; fallback на Scopes
	Audience     string        `json:"audience"`      // optional extra param
}

// Section — секция конфига flecta.oauthclients.
type Section struct {
	Clients map[string]Config `json:"clients"`
}

// Option настраивает *Clients при создании (см. New).
type Option func(*Clients)

// WithDPoP включает DPoP (RFC 9449) для всех клиентов секции.
//
// Запрос client-credentials-токена уходит с заголовком DPoP (htu — token
// endpoint, без ath), а Transport на каждый ресурсный запрос подставляет
// Authorization: DPoP и proof с ath, привязанный к методу и URL запроса.
//
// Без этой опции (а также при key == nil) клиенты работают по Bearer, как
// раньше.
func WithDPoP(key *dpop.Key) Option {
	return func(c *Clients) {
		c.dpopKey = key
	}
}

// Clients — набор именованных client-credentials клиентов.
//
// Кэш discovery (endpoints) заполняется в New и дальше переиспользуется всеми
// запросами; мьютекс epMu защищает этот кэш, мьютексы клиентов — их токены.
type Clients struct {
	// now — источник времени; в тестах подменяется.
	now func() time.Time

	// dpopKey — ключ DPoP; nil — Bearer.
	dpopKey *dpop.Key

	// httpClient — выделенный HTTP-клиент для discovery и device flow (без редиректов).
	httpClient *http.Client

	epMu      sync.Mutex
	endpoints map[string]endpointSet // issuer → эндпоинты из discovery
	clients   map[string]*clientEntry
}

// endpointSet — эндпоинты одного issuer из discovery-документа.
type endpointSet struct {
	token  string // token_endpoint; обязателен
	device string // device_authorization_endpoint; пусто, если не поддержан
}

// clientEntry — один именованный клиент с собственным кэшем токена.
type clientEntry struct {
	name         string
	issuer       string
	deviceScopes []string // scope device flow из конфига
	conf         *clientcredentials.Config

	// tokenClient — HTTP-клиент запроса токена с DPoP-proof; nil — Bearer.
	tokenClient *http.Client

	mu    sync.Mutex
	token *oauth2.Token
}

// New создаёт клиентов из секции. Для каждого уникального issuer выполняется
// один discovery-запрос; ошибка любого клиента прерывает создание.
//
// Опции применяются до создания клиентов; WithDPoP включает DPoP для всех
// клиентов секции. nil-секция и пустой issuer считаются ошибкой.
func New(ctx context.Context, cfg *Section, opts ...Option) (*Clients, error) {
	if cfg == nil {
		return nil, ErrNilSection
	}

	c := &Clients{
		now:        time.Now,
		httpClient: newDefaultHTTPClient(),
		endpoints:  make(map[string]endpointSet, len(cfg.Clients)),
		clients:    make(map[string]*clientEntry, len(cfg.Clients)),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}

	// Обходим имена по алфавиту, чтобы ошибка была детерминированной.
	names := make([]string, 0, len(cfg.Clients))
	for name := range cfg.Clients {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		cc := cfg.Clients[name]
		issuer := strings.TrimRight(strings.TrimSpace(cc.Issuer), "/")
		if issuer == "" {
			return nil, fmt.Errorf("%w: client %q", ErrNoIssuer, name)
		}

		tokenURL, err := c.tokenEndpoint(ctx, issuer)
		if err != nil {
			return nil, fmt.Errorf("client %q: %w", name, err)
		}

		conf := &clientcredentials.Config{
			ClientID:     cc.ClientID,
			ClientSecret: cc.ClientSecret.Reveal(),
			TokenURL:     tokenURL,
			Scopes:       append([]string(nil), cc.Scopes...),
		}
		if cc.Audience != "" {
			conf.EndpointParams = url.Values{"audience": {cc.Audience}}
		}

		entry := &clientEntry{
			name:         name,
			issuer:       issuer,
			deviceScopes: append([]string(nil), cc.DeviceScopes...),
			conf:         conf,
		}
		if c.dpopKey != nil {
			entry.tokenClient = c.tokenHTTPClient(tokenURL)
		}
		c.clients[name] = entry
	}
	return c, nil
}

// tokenHTTPClient возвращает HTTP-клиент для запроса client-credentials-токена:
// его транспорт добавляет DPoP-proof, но только к запросам на token endpoint.
// addDPoP добавляет proof к form-запросу (device flow, token exchange).
func (c *Clients) addDPoP(ctx context.Context, req *http.Request, endpoint string) error {
	if c.dpopKey == nil {
		return nil
	}
	proof, err := c.dpopKey.Proof(ctx, req.Method, endpoint, "")
	if err != nil {
		return fmt.Errorf("oidc/client: dpop proof: %w", err)
	}
	req.Header.Set("DPoP", proof)
	return nil
}

func (c *Clients) tokenHTTPClient(tokenURL string) *http.Client {
	return &http.Client{Transport: &dpopTokenTransport{
		key:      c.dpopKey,
		endpoint: tokenURL,
		base:     http.DefaultTransport,
	}}
}

// Token возвращает access-токен клиента name.
//
// Токен кэшируется на клиента: пока до истечения больше expiryDelta,
// запросов к token endpoint нет.
func (c *Clients) Token(ctx context.Context, name string) (string, error) {
	cl, err := c.lookup(name)
	if err != nil {
		return "", err
	}
	return c.token(ctx, cl)
}

// Transport возвращает RoundTripper, который подставляет access-токен клиента
// name: Bearer, а с WithDPoP — Authorization: DPoP и proof текущего запроса.
// На 401 транспорт один раз сбрасывает кэш токена и повторяет запрос.
//
// Для неизвестного имени возвращается RoundTripper, который всегда отдаёт
// ErrUnknownClient.
func (c *Clients) Transport(name string) http.RoundTripper {
	cl, err := c.lookup(name)
	if err != nil {
		return &errorTransport{err: err}
	}
	return &transport{clients: c, client: cl, base: http.DefaultTransport}
}

// HTTPClient возвращает http.Client с Transport(name).
func (c *Clients) HTTPClient(name string) *http.Client {
	return &http.Client{Transport: c.Transport(name)}
}

// lookup находит клиента по имени.
func (c *Clients) lookup(name string) (*clientEntry, error) {
	cl, ok := c.clients[name]
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrUnknownClient, name)
	}
	return cl, nil
}

// token возвращает закэшированный токен или запрашивает новый.
//
// Мьютекс держится и на время запроса: параллельные вызовы не устраивают
// гонку за токеном и получают один и тот же результат.
func (c *Clients) token(ctx context.Context, cl *clientEntry) (string, error) {
	cl.mu.Lock()
	defer cl.mu.Unlock()

	if cl.token != nil && cl.token.AccessToken != "" && c.fresh(cl.token) {
		return cl.token.AccessToken, nil
	}

	// TokenSource создаётся на каждый запрос: clientcredentials запоминает
	// переданный контекст, и сохранённый в New контекст приложения мог бы
	// оказаться уже отменённым.
	//
	// DPoP-proof добавляет транспорт HTTP-клиента, положенного в контекст:
	// oauth2 достаёт его по ключу oauth2.HTTPClient.
	tsCtx := ctx
	if cl.tokenClient != nil {
		tsCtx = context.WithValue(ctx, oauth2.HTTPClient, cl.tokenClient)
	}
	tok, err := cl.conf.TokenSource(tsCtx).Token()
	if err != nil {
		return "", fmt.Errorf("oidc/client: token for client %q: %w", cl.name, err)
	}
	cl.token = tok
	return tok.AccessToken, nil
}

// fresh сообщает, что до истечения токена осталось больше expiryDelta.
// Токен без Expiry считается бессрочным.
func (c *Clients) fresh(t *oauth2.Token) bool {
	if t.Expiry.IsZero() {
		return true
	}
	return t.Expiry.Sub(c.currentTime()) > expiryDelta
}

// currentTime возвращает текущее время с учётом тестовой подмены.
func (c *Clients) currentTime() time.Time {
	if c.now == nil {
		return time.Now()
	}
	return c.now()
}

// invalidate сбрасывает закэшированный токен клиента.
func (c *Clients) invalidate(cl *clientEntry) {
	cl.mu.Lock()
	cl.token = nil
	cl.mu.Unlock()
}

// tokenEndpoint отдаёт token_endpoint для issuer из кэша, при промахе
// выполняет discovery.
func (c *Clients) tokenEndpoint(ctx context.Context, issuer string) (string, error) {
	eps, err := c.discovered(ctx, issuer)
	if err != nil {
		return "", err
	}
	return eps.token, nil
}

// deviceEndpoint отдаёт device_authorization_endpoint для issuer из кэша, при
// промахе выполняет discovery.
func (c *Clients) deviceEndpoint(ctx context.Context, issuer string) (string, error) {
	eps, err := c.discovered(ctx, issuer)
	if err != nil {
		return "", err
	}
	if eps.device == "" {
		return "", fmt.Errorf("%w: %s", ErrNoDeviceEndpoint, issuer)
	}
	return eps.device, nil
}

// discovered отдаёт закэшированные эндпоинты issuer, при промахе выполняет
// discovery и заполняет кэш.
func (c *Clients) discovered(ctx context.Context, issuer string) (endpointSet, error) {
	c.epMu.Lock()
	eps, ok := c.endpoints[issuer]
	c.epMu.Unlock()
	if ok {
		return eps, nil
	}

	doc, err := discover(ctx, c.oidcHTTPClient(), issuer)
	if err != nil {
		return endpointSet{}, err
	}
	eps = endpointSet{token: doc.TokenEndpoint, device: doc.DeviceAuthorizationEndpoint}

	c.epMu.Lock()
	c.endpoints[issuer] = eps
	c.epMu.Unlock()
	return eps, nil
}

// discoveryDocument — нужные поля OpenID Connect Discovery.
type discoveryDocument struct {
	Issuer                      string `json:"issuer"`
	TokenEndpoint               string `json:"token_endpoint"`
	DeviceAuthorizationEndpoint string `json:"device_authorization_endpoint"`
}

func newDefaultHTTPClient() *http.Client {
	return &http.Client{
		Timeout: defaultHTTPTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func (c *Clients) oidcHTTPClient() *http.Client {
	if c != nil && c.httpClient != nil {
		return c.httpClient
	}
	return newDefaultHTTPClient()
}

// discover запрашивает <issuer>/.well-known/openid-configuration.
func discover(ctx context.Context, httpClient *http.Client, issuer string) (discoveryDocument, error) {
	if httpClient == nil {
		httpClient = newDefaultHTTPClient()
	}
	discURL := issuer + wellKnownPath
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, discURL, nil)
	if err != nil {
		return discoveryDocument{}, fmt.Errorf("%w: GET %s: %w", ErrDiscovery, discURL, err)
	}
	req.Header.Set("Accept", "application/json")

	resp, err := httpClient.Do(req)
	if err != nil {
		return discoveryDocument{}, fmt.Errorf("%w: GET %s: %w", ErrDiscovery, discURL, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxDiscoveryBody))
	if err != nil {
		return discoveryDocument{}, fmt.Errorf("%w: GET %s: %w", ErrDiscovery, discURL, err)
	}
	if resp.StatusCode != http.StatusOK {
		return discoveryDocument{}, fmt.Errorf("%w: GET %s: status %d", ErrDiscovery, discURL, resp.StatusCode)
	}

	var doc discoveryDocument
	if err := json.Unmarshal(body, &doc); err != nil {
		return discoveryDocument{}, fmt.Errorf("%w: GET %s: %w", ErrDiscovery, discURL, err)
	}
	if strings.TrimRight(doc.Issuer, "/") != issuer {
		return discoveryDocument{}, fmt.Errorf("%w: issuer mismatch: got %q, want %q", ErrDiscovery, doc.Issuer, issuer)
	}
	if doc.TokenEndpoint == "" {
		return discoveryDocument{}, fmt.Errorf("%w: %s", ErrNoTokenEndpoint, discURL)
	}
	if err := validateEndpointURL(doc.TokenEndpoint, issuer); err != nil {
		return discoveryDocument{}, fmt.Errorf("%w: invalid token_endpoint: %w", ErrDiscovery, err)
	}
	if doc.DeviceAuthorizationEndpoint != "" {
		if err := validateEndpointURL(doc.DeviceAuthorizationEndpoint, issuer); err != nil {
			return discoveryDocument{}, fmt.Errorf("%w: invalid device_authorization_endpoint: %w", ErrDiscovery, err)
		}
	}
	return doc, nil
}

func validateEndpointURL(rawURL, issuer string) error {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return fmt.Errorf("malformed url %q", rawURL)
	}
	if strings.EqualFold(u.Scheme, "https") {
		return nil
	}
	if strings.EqualFold(u.Scheme, "http") && isLocalHTTP(issuer) && isLocalHTTP(rawURL) {
		return nil
	}
	return fmt.Errorf("scheme %q must be https", u.Scheme)
}

func isLocalHTTP(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil || !strings.EqualFold(u.Scheme, "http") {
		return false
	}
	host := u.Hostname()
	return host == "127.0.0.1" || strings.EqualFold(host, "localhost") || host == "::1"
}

// transport — RoundTripper с Bearer- или DPoP-токеном клиента.
type transport struct {
	clients *Clients
	client  *clientEntry
	base    http.RoundTripper
}

// RoundTrip добавляет заголовки авторизации (Bearer или DPoP) и на 401 один
// раз сбрасывает кэш токена и повторяет запрос.
func (t *transport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.send(req, false)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusUnauthorized {
		return resp, nil
	}

	t.clients.invalidate(t.client)
	if req.Body != nil && req.GetBody == nil {
		// Тело уже прочитано транспортом: повтор отправил бы другой запрос.
		// Отдаём 401 как есть, но кэш токена уже сброшен.
		return resp, nil
	}
	_ = resp.Body.Close()
	return t.send(req, true)
}

// send выполняет один запрос с актуальным токеном. rewind указывает, что
// тело запроса нужно перемотать через GetBody (повтор после 401).
func (t *transport) send(req *http.Request, rewind bool) (*http.Response, error) {
	token, err := t.clients.token(req.Context(), t.client)
	if err != nil {
		return nil, err
	}

	r := req.Clone(req.Context())
	if rewind && req.GetBody != nil {
		body, err := req.GetBody()
		if err != nil {
			return nil, fmt.Errorf("oidc/client: replay request body: %w", err)
		}
		r.Body = body
	}

	if key := t.clients.dpopKey; key != nil {
		// Proof привязан к текущему запросу: htm, htu и ath нового токена.
		proof, err := key.Proof(r.Context(), r.Method, r.URL.String(), token)
		if err != nil {
			return nil, fmt.Errorf("oidc/client: dpop proof for client %q: %w", t.client.name, err)
		}
		r.Header.Set("Authorization", "DPoP "+token)
		r.Header.Set("DPoP", proof)
	} else {
		r.Header.Set("Authorization", "Bearer "+token)
	}

	return t.base.RoundTrip(r)
}

// dpopTokenTransport — RoundTripper запроса client-credentials-токена:
// добавляет DPoP-proof, но только к запросам на token endpoint.
type dpopTokenTransport struct {
	key      *dpop.Key
	endpoint string // token endpoint, для которого выпускается proof
	base     http.RoundTripper
}

// RoundTrip добавляет заголовок DPoP с proof для token endpoint.
// Запросы на другие адреса (например, редиректы) проходят без proof.
func (t *dpopTokenTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if !sameEndpoint(req.URL, t.endpoint) {
		return t.base.RoundTrip(req)
	}

	// htu — token endpoint, ath не нужен: токена ещё нет.
	proof, err := t.key.Proof(req.Context(), req.Method, t.endpoint, "")
	if err != nil {
		return nil, fmt.Errorf("oidc/client: dpop proof for token endpoint: %w", err)
	}

	r := req.Clone(req.Context())
	r.Header.Set("DPoP", proof)
	return t.base.RoundTrip(r)
}

// sameEndpoint сообщает, что u указывает на endpoint: совпадают scheme, host
// и path. Query и fragment во внимание не принимаются.
func sameEndpoint(u *url.URL, endpoint string) bool {
	if u == nil {
		return false
	}
	want, err := url.Parse(endpoint)
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Scheme, want.Scheme) &&
		strings.EqualFold(u.Host, want.Host) &&
		u.EscapedPath() == want.EscapedPath()
}

// errorTransport возвращает фиксированную ошибку на любой запрос.
type errorTransport struct{ err error }

// RoundTrip возвращает ошибку.
func (t *errorTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, t.err
}

type moduleKey struct{}

// Module возвращает stateless-бандл oauthclients (секция flecta.oauthclients и *Clients).
func Module() flecta.Component {
	return flecta.Module(
		flecta.Config[Section](flecta.Path("oauthclients")),
		flecta.Of(newDefault),
	)
}

// Enable регистрирует секцию flecta.oauthclients и компонент *Clients.
// Идемпотентен до вызова flecta.ResetRegistry; вызывается приложением после импорта пакета.
func Enable() {
	flecta.UseOnce(moduleKey{}, Module())
}

// newDefault — конструктор без опций для DI: контейнер flecta не поддерживает
// variadic-конструкторы.
func newDefault(ctx context.Context, cfg *Section) (*Clients, error) {
	return New(ctx, cfg)
}
