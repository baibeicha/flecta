// Package auth — аутентификация и авторизация для flecta/web.
package auth

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/auth/password"
	"github.com/baibeicha/flecta/config"
	"github.com/baibeicha/flecta/web"
)

// Section — секция конфига flecta.auth.
type Section struct {
	Mode      string `json:"mode" default:"stateless" validate:"oneof=stateless stateful"`
	Algorithm string `json:"alg" default:"HS256" validate:"oneof=HS256 HS384 HS512 RS256 RS384 RS512 ES256 ES384"`
	Issuer    string `json:"issuer" default:"flecta"`

	// Audience — ожидаемая audience (claim aud) собственных токенов.
	// Если не задана, используется Issuer: это сохраняет fail-closed
	// поведение (токен без aud отклоняется) и совместимость конфигов.
	// Проверка строгая: aud токена должен содержать это значение.
	Audience string `json:"audience"`

	Secret config.Secret `json:"secret"`

	PrivateKey     string `json:"private_key"`
	PublicKey      string `json:"public_key"`
	PrivateKeyFile string `json:"private_key_file"`
	PublicKeyFile  string `json:"public_key_file"`
	KeyID          string `json:"key_id"`

	// Keys — набор ключей для ротации (R-03). Первый ключ подписывает
	// новые токены, остальные принимаются при проверке по kid. Если
	// задан, поля Secret/PrivateKey/... уровня секции не используются.
	Keys []KeyConfig `json:"keys"`

	TTL        time.Duration `json:"ttl" default:"15m"`
	RefreshTTL time.Duration `json:"refresh_ttl" default:"168h"`
	// AbsoluteTTL — абсолютный срок жизни цепочки сессий, отсчитываемый от
	// логина (Session.Created / claim auth_time). Ротация refresh его не
	// продлевает. 720h по умолчанию; отрицательное значение отключает
	// проверку (не рекомендуется).
	AbsoluteTTL time.Duration `json:"absolute_ttl" default:"720h"`
	Header      string        `json:"header" default:"Authorization"`

	// CSRF включает double-submit проверку для cookie-аутентификации:
	// небезопасные методы (POST/PUT/PATCH/DELETE) обязаны присылать
	// заголовок X-CSRF-Token, равный значению cookie csrf_token.
	// По умолчанию выключено; cookie.enabled=true без csrf=true (и без
	// явного allow_cookie_without_csrf) — ошибка старта (A-02).
	CSRF bool `json:"csrf" default:"false"`

	// AllowCookieWithoutCSRF — явный opt-out из fail-closed проверки выше.
	// Оставлять false: cookie без CSRF открывает state-changing запросы
	// для CSRF. Значение true допустимо только для доверенного origin,
	// где браузерные cookie не используются.
	AllowCookieWithoutCSRF bool `json:"allow_cookie_without_csrf" default:"false"`

	// TrustedOrigins — дополнительные origin'ы (scheme://host[:port]) для
	// проверки Origin/Referer небезопасных cookie-запросов. Same-origin
	// (r.Host) разрешён всегда; список нужен за TLS-терминацией/прокси.
	TrustedOrigins []string `json:"trusted_origins"`

	Cookie   *CookieSection   `json:"cookie"`
	Routes   *RoutesSection   `json:"routes"`
	Store    *StoreSection    `json:"store"`
	Password *PasswordSection `json:"password"`
}

// KeyConfig — один ключ набора Section.Keys. Algorithm и ключевой материал
// наследуются от секции, если не заданы здесь. Первый ключ набора
// подписывает, все ключи проверяют (перекрытие при ротации).
type KeyConfig struct {
	KeyID          string        `json:"key_id"`
	Algorithm      string        `json:"alg"`
	Secret         config.Secret `json:"secret"`
	PrivateKey     string        `json:"private_key"`
	PublicKey      string        `json:"public_key"`
	PrivateKeyFile string        `json:"private_key_file"`
	PublicKeyFile  string        `json:"public_key_file"`
}

// CookieSection — параметры cookie сессии/токена.
//
// Cookie-режим выключен по умолчанию: cookie сессии и refresh выдаются, а
// cookie запроса принимается как credentials, только при Enabled=true
// (cookie.enabled: true). Это fail-closed поведение (A-02): без явного
// согласия приложение не становится CSRF-целью, даже если секция cookie
// создана автоматически из default-тегов. Включение cookie требует
// CSRF=true — иначе newHandler возвращает ошибку старта: double-submit
// защита без неё не работает.
//
// Безопасные значения по умолчанию: Secure и HttpOnly включены. При
// same_site=none обязателен Secure (иначе браузер отбросит cookie, а
// проверка в newHandler вернёт ошибку старта). Префикс __Host- (например
// name "__Host-sid") не навязывается — это сломало бы существующие
// приложения, — но поддерживается и проверяется: такие cookie обязаны быть
// Secure, Path="/" и без Domain.
type CookieSection struct {
	// Enabled разрешает cookie-аутентификацию: login/refresh ставят cookie,
	// middleware читает из них токен. Требует CSRF=true.
	Enabled bool `json:"enabled" default:"false"`

	Name string `json:"name" default:"sid"`
	// RefreshName — имя отдельной HttpOnly cookie refresh-токена.
	RefreshName string `json:"refresh_name" default:"sid_refresh"`
	// CSRFName — имя cookie с double-submit CSRF-токеном (читается из JS,
	// поэтому HttpOnly=false).
	CSRFName string `json:"csrf_name" default:"csrf_token"`
	Secure   bool   `json:"secure" default:"true"`
	HTTPOnly bool   `json:"http_only" default:"true"`
	SameSite string `json:"same_site" default:"lax" validate:"oneof=lax strict none default"`
	Path     string `json:"path" default:"/"`
	// Domain делает cookie доступной поддоменам и отключает __Host-:
	// предпочтительна host-only cookie (domain пустой).
	Domain string `json:"domain"`
}

// Имена cookie по умолчанию.
const (
	defaultCookieName        = "sid"
	defaultRefreshCookieName = "sid_refresh"
	defaultCSRFCookieName    = "csrf_token"
)

// RoutesSection — пути встроенных auth-роутов.
type RoutesSection struct {
	Login   string `json:"login" default:"/auth/login"`
	Logout  string `json:"logout" default:"/auth/logout"`
	Refresh string `json:"refresh" default:"/auth/refresh"`
	Me      string `json:"me" default:"/auth/me"`
	CSRF    string `json:"csrf" default:"/auth/csrf"`
}

// StoreSection — хранилище сессий.
type StoreSection struct {
	Type  string        `json:"type" default:"memory"`
	Redis *RedisSection `json:"redis"`
}

// RedisSection — параметры Redis-хранилища (драйвер auth/storeredis).
type RedisSection struct {
	Addr     string        `json:"addr" default:"localhost:6379"`
	Username string        `json:"username"`
	Password config.Secret `json:"password"`
	DB       int           `json:"db" default:"0"`
	Prefix   string        `json:"prefix" default:"flecta:session:"`
	TTL      time.Duration `json:"ttl" default:"24h"`
	// TLS — параметры TLS-подключения к Redis (см. TLSSection). nil или
	// секция без TLS-параметров означают plaintext: он разрешён только для
	// loopback либо при явном allow_insecure.
	TLS *TLSSection `json:"tls"`
}

// TLSSection — параметры TLS-подключения к Redis (auth.RedisSection.TLS).
//
// Секция включает TLS, если задан хотя бы один её параметр, кроме
// AllowInsecure: параметры безопасности не игнорируются молча. Пустая
// не-nil секция тоже включает TLS с системными корневыми сертификатами;
// единственное поле allow_insecure — наоборот, разрешает plaintext вне
// loopback и TLS не включает. Без CAFile используются системные корневые
// сертификаты. CertFile/KeyFile задаются только парой и включают mTLS.
type TLSSection struct {
	// CAFile — PEM-файл доверенных корневых сертификатов; заменяет системные.
	CAFile string `json:"ca_file"`
	// CertFile и KeyFile — клиентский сертификат и ключ для mTLS.
	CertFile string `json:"cert_file"`
	KeyFile  string `json:"key_file"`
	// ServerName — имя, проверяемое в сертификате сервера; пустое — имя из
	// адреса подключения.
	ServerName string `json:"server_name"`
	// InsecureSkipVerify отключает проверку сертификата сервера (только для
	// разработки).
	InsecureSkipVerify bool `json:"insecure_skip_verify"`
	// AllowInsecure разрешает plaintext-подключение к Redis вне loopback,
	// когда TLS не настроен. Loopback разрешён без TLS всегда.
	AllowInsecure bool `json:"allow_insecure"`
}

// PasswordSection — энкодер паролей.
type PasswordSection struct {
	Encoder    string `json:"encoder" default:"bcrypt" validate:"oneof=pbkdf2 bcrypt argon2id"`
	Cost       int    `json:"cost" default:"12"`
	Iterations int    `json:"iterations" default:"600000"`
	Memory     uint32 `json:"memory" default:"65536"`
	Time       uint32 `json:"time" default:"3"`
	Threads    uint8  `json:"threads" default:"2"`
}

// Principal — аутентифицированный субъект.
type Principal struct {
	Subject string
	Roles   []string
	Scopes  []string
	Extra   map[string]any
	Expires time.Time
}

// NewPrincipal создаёт субъекта.
func NewPrincipal(subject string) *Principal { return &Principal{Subject: subject} }

// WithRoles добавляет роли.
func (p *Principal) WithRoles(roles ...string) *Principal {
	p.Roles = append(p.Roles, roles...)
	return p
}

// WithScopes добавляет scopes.
func (p *Principal) WithScopes(scopes ...string) *Principal {
	p.Scopes = append(p.Scopes, scopes...)
	return p
}

// Authorities возвращает роли и scopes в формате role:x / scope:y.
func (p *Principal) Authorities() []string {
	if p == nil {
		return nil
	}
	out := make([]string, 0, len(p.Roles)+len(p.Scopes))
	for _, r := range p.Roles {
		out = append(out, "role:"+r)
	}
	for _, s := range p.Scopes {
		out = append(out, "scope:"+s)
	}
	return out
}

// Authorization — scoped-состояние авторизации текущего запроса.
type Authorization interface {
	Authenticated() bool
	Subject() string
	Principal() *Principal
	Authorities() []string
	Has(authority string) bool
	Token() string
	Expires() time.Time
}

type authorization struct {
	p     *Principal
	token string
	exp   time.Time
}

func newAuthorization() *authorization { return &authorization{} }

func (a *authorization) Authenticated() bool { return a != nil && a.p != nil }

func (a *authorization) Subject() string {
	if a == nil || a.p == nil {
		return ""
	}
	return a.p.Subject
}

func (a *authorization) Principal() *Principal {
	if a == nil {
		return nil
	}
	return a.p
}

func (a *authorization) Authorities() []string {
	if a == nil {
		return nil
	}
	return a.p.Authorities()
}

func (a *authorization) Has(authority string) bool {
	if a == nil || a.p == nil {
		return false
	}
	for _, v := range a.p.Authorities() {
		if v == authority {
			return true
		}
	}
	return false
}

func (a *authorization) Token() string {
	if a == nil {
		return ""
	}
	return a.token
}

func (a *authorization) Expires() time.Time {
	if a == nil {
		return time.Time{}
	}
	return a.exp
}

func (a *authorization) fill(p *Principal, token string, exp time.Time) {
	a.p = p
	a.token = token
	a.exp = exp
}

type anonymousAuthorization struct{}

func (anonymousAuthorization) Authenticated() bool   { return false }
func (anonymousAuthorization) Subject() string       { return "" }
func (anonymousAuthorization) Principal() *Principal { return nil }
func (anonymousAuthorization) Authorities() []string { return nil }
func (anonymousAuthorization) Has(string) bool       { return false }
func (anonymousAuthorization) Token() string         { return "" }
func (anonymousAuthorization) Expires() time.Time    { return time.Time{} }

// From возвращает авторизацию запроса (анонимную, если auth не подключён).
func From(ctx context.Context) Authorization {
	sc := web.Scope(ctx)
	if sc == nil {
		return anonymousAuthorization{}
	}
	az, err := sc.Resolve[Authorization]()
	if err != nil || az == nil {
		return anonymousAuthorization{}
	}
	return az
}

// Set заполняет scoped-авторизацию текущего запроса. Используется внешними
// аутентификаторами (OIDC, API gateway), чтобы дальше работали auth.From,
// web.Principal и гейты.
func Set(ctx context.Context, p *Principal, token string, exp time.Time) error {
	sc := web.Scope(ctx)
	if sc == nil {
		return errors.New("auth: request scope is not available")
	}
	az, err := sc.Resolve[*authorization]()
	if err != nil || az == nil {
		return errors.New("auth: authorization component is not registered (call auth.Enable)")
	}
	az.fill(p, token, exp)
	return nil
}

// NewSessionID генерирует идентификатор серверной сессии.
func NewSessionID() (string, error) { return newSessionID() }

// CookieName возвращает имя cookie сессии из конфига.
func CookieName(cfg *Section) string {
	if cfg != nil && cfg.Cookie != nil && cfg.Cookie.Name != "" {
		return cfg.Cookie.Name
	}
	return defaultCookieName
}

// RefreshCookieName возвращает имя cookie refresh-токена из конфига.
func RefreshCookieName(cfg *Section) string {
	name := defaultRefreshCookieName
	if cfg != nil && cfg.Cookie != nil && cfg.Cookie.RefreshName != "" {
		name = cfg.Cookie.RefreshName
	}
	if name == CookieName(cfg) {
		return defaultRefreshCookieName
	}
	return name
}

// CSRFCookieName возвращает имя cookie CSRF-токена из конфига.
func CSRFCookieName(cfg *Section) string {
	name := defaultCSRFCookieName
	if cfg != nil && cfg.Cookie != nil && cfg.Cookie.CSRFName != "" {
		name = cfg.Cookie.CSRFName
	}
	if name == CookieName(cfg) || name == RefreshCookieName(cfg) {
		return defaultCSRFCookieName
	}
	return name
}

// SessionCookie формирует Set-Cookie для сессии по конфигу flecta.auth.
//
// Это низкоуровневый форматтер: он не проверяет CookieSection.Enabled и не
// решает, нужно ли вообще ставить cookie. Встроенные роуты auth (login/
// refresh) вызывают его только при cookie.enabled=true; внешние модули
// (например auth/oidc), ведущие собственную cookie-сессию, обязаны сами
// включить cookie.enabled и csrf, иначе их cookie не будет приниматься
// auth-middleware.
//
// Если задано same_site=none, а secure=false, атрибут Secure выставляется
// принудительно: браузеры отбрасывают SameSite=None без Secure, а молчаливая
// потеря cookie хуже, чем принудительный флаг (A-10). Валидация конфига при
// старте (newHandler) считает такую комбинацию ошибкой.
func SessionCookie(cfg *Section, value string, maxAge int) string {
	c := CookieSection{Name: defaultCookieName, Path: "/", HTTPOnly: true, Secure: true, SameSite: "lax"}
	if cfg != nil && cfg.Cookie != nil {
		c = *cfg.Cookie
	}
	if c.Name == "" {
		c.Name = defaultCookieName
	}
	if c.Path == "" {
		c.Path = "/"
	}
	var same http.SameSite
	switch strings.ToLower(c.SameSite) {
	case "strict":
		same = http.SameSiteStrictMode
	case "none":
		same = http.SameSiteNoneMode
		c.Secure = true
	case "default":
		same = http.SameSiteDefaultMode
	default:
		same = http.SameSiteLaxMode
	}
	return (&http.Cookie{
		Name:     c.Name,
		Value:    value,
		Path:     c.Path,
		Domain:   c.Domain,
		MaxAge:   maxAge,
		Secure:   c.Secure,
		HttpOnly: c.HTTPOnly,
		SameSite: same,
	}).String()
}

// ─── опции Enable ──────────────────────────────────────────────────────────

// Имена встроенных роутов для WithoutRoute/With*.
const (
	RouteLogin   = "login"
	RouteLogout  = "logout"
	RouteRefresh = "refresh"
	RouteMe      = "me"
	RouteCSRF    = "csrf"
)

// Credentials — логин/пароль по умолчанию.
type Credentials struct {
	Username string `json:"username" validate:"required"`
	Password string `json:"password" validate:"required"`
}

type options struct {
	encoder      password.Encoder
	authenticate func(ctx context.Context, c Credentials) (*Principal, error)
	store        Store
	revoker      Revoker
	overrides    map[string]any
	disabled     map[string]bool
	rules        []Rule
}

// Option настраивает auth.Enable.
type Option func(*options)

// WithEncoder задаёт энкодер паролей.
func WithEncoder(e password.Encoder) Option {
	return func(o *options) { o.encoder = e }
}

// WithAuthenticator задаёт проверку логина/пароля.
func WithAuthenticator(fn func(ctx context.Context, c Credentials) (*Principal, error)) Option {
	return func(o *options) { o.authenticate = fn }
}

// WithStore задаёт хранилище сессий (stateful).
func WithStore(s Store) Option { return func(o *options) { o.store = s } }

// WithRevoker задаёт хранилище отозванных jti (stateless logout и ротация
// refresh). По умолчанию — процессный NewMemoryRevoker; в HA-конфигурации
// нужен общий Revoker (Redis и т.п.), иначе отзыв не виден другим репликам.
func WithRevoker(r Revoker) Option { return func(o *options) { o.revoker = r } }

// WithLogin заменяет встроенный обработчик логина.
func WithLogin(h any) Option { return func(o *options) { o.overrides[RouteLogin] = h } }

// WithLogout заменяет встроенный обработчик логаута.
func WithLogout(h any) Option { return func(o *options) { o.overrides[RouteLogout] = h } }

// WithRefresh заменяет встроенный обработчик refresh.
func WithRefresh(h any) Option { return func(o *options) { o.overrides[RouteRefresh] = h } }

// WithMe заменяет встроенный обработчик me.
func WithMe(h any) Option { return func(o *options) { o.overrides[RouteMe] = h } }

// WithoutRoute отключает встроенный роут.
func WithoutRoute(name string) Option {
	return func(o *options) { o.disabled[name] = true }
}

// WithRules задаёт Spring-стиль правила доступа.
func WithRules(r ...Rule) Option { return func(o *options) { o.rules = append(o.rules, r...) } }

type moduleKey struct{}

func buildOptions(opts []Option) *options {
	o := &options{
		overrides: map[string]any{},
		disabled:  map[string]bool{},
	}
	for _, opt := range opts {
		if opt != nil {
			opt(o)
		}
	}
	return o
}

// authMiddlewareProvider встраивает Middleware auth в слот web.MWAuth без
// глобальной регистрации в web.RegisterMiddleware.
type authMiddlewareProvider struct{}

func (authMiddlewareProvider) Middleware() web.Middleware { return Middleware() }
func (authMiddlewareProvider) MiddlewareID() string       { return web.MWAuth }

// Module возвращает stateless-бандл auth-модуля (секция flecta.auth, signer,
// store, scoped Authorization, auth-middleware и встроенные роуты) без
// глобального состояния.
func Module(opts ...Option) flecta.Component {
	o := buildOptions(opts)
	return flecta.Module(
		flecta.Config[Section](flecta.Path("auth")),
		flecta.Value(o, flecta.Private()),
		flecta.Of(NewSigner),
		flecta.Of(newStoreWithOptions),
		flecta.Of(newEncoderWithOptions),
		flecta.Of(newHandlerWithOptions),
		flecta.Of(newAuthorization, flecta.Scoped()),
		flecta.Of(newControllerWithOptions),
		flecta.Value(authMiddlewareProvider{}),
	)
}

// Enable регистрирует auth-модуль: секцию flecta.auth, signer, store,
// scoped Authorization, auth-middleware и встроенные роуты.
// Идемпотентен до вызова flecta.ResetRegistry.
func Enable(opts ...Option) {
	flecta.UseOnce(moduleKey{}, Module(opts...))
}
