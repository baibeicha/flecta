# Пакет `auth`

Путь импорта: `github.com/baibeicha/flecta/auth`

Аутентификация и авторизация для `flecta/web`. Поддерживает stateless-режим (JWT) и stateful-режим (серверные сессии), ротацию ключей, кодирование паролей, double-submit CSRF-защиту для cookie, отзыв токенов и правила доступа в стиле Spring.

## Константы

Имена встроенных роутов для `WithoutRoute`:
- `RouteLogin = "login"`
- `RouteLogout = "logout"`
- `RouteRefresh = "refresh"`
- `RouteMe = "me"`
- `RouteCSRF = "csrf"`

Заголовок CSRF:
- `HeaderCSRF = "X-CSRF-Token"`

## Интерфейсы

### `Authorization`

Scoped-состояние авторизации текущего запроса.

```go
type Authorization interface {
    Authenticated() bool
    Subject() string
    Principal() *Principal
    Authorities() []string
    Has(authority string) bool
    Token() string
    Expires() time.Time
}
```

### `Revoker`

Потокобезопасный denylist отозванных идентификаторов токенов (`jti`).

```go
type Revoker interface {
    Revoke(ctx context.Context, jti string, until time.Time) error
    Revoked(ctx context.Context, jti string) (bool, error)
}
```

### `Store`

Хранилище сессий по идентификатору.

```go
type Store interface {
    Get(ctx context.Context, id string) (*Session, bool)
    Put(ctx context.Context, id string, s *Session) error
    Delete(ctx context.Context, id string) error
}
```

### `SubjectStore`

Расширение `Store`, позволяющее удалить все сессии субъекта (используется для OIDC back-channel logout и stateful logout).

```go
type SubjectStore interface {
    Store
    DeleteBySubject(ctx context.Context, subject string) error
}
```

## Структуры

### `Section`

Секция конфигурации `flecta.auth`.

```go
type Section struct {
    Mode                   string           `json:"mode" default:"stateless" validate:"oneof=stateless stateful"`
    Algorithm              string           `json:"alg" default:"HS256" validate:"oneof=HS256 HS384 HS512 RS256 RS384 RS512 ES256 ES384"`
    Issuer                 string           `json:"issuer" default:"flecta"`
    Audience               string           `json:"audience"`
    Secret                 config.Secret    `json:"secret"`
    PrivateKey             string           `json:"private_key"`
    PublicKey              string           `json:"public_key"`
    PrivateKeyFile         string           `json:"private_key_file"`
    PublicKeyFile          string           `json:"public_key_file"`
    KeyID                  string           `json:"key_id"`
    Keys                   []KeyConfig      `json:"keys"`
    TTL                    time.Duration    `json:"ttl" default:"15m"`
    RefreshTTL             time.Duration    `json:"refresh_ttl" default:"168h"`
    AbsoluteTTL            time.Duration    `json:"absolute_ttl" default:"720h"`
    Header                 string           `json:"header" default:"Authorization"`
    CSRF                   bool             `json:"csrf" default:"false"`
    AllowCookieWithoutCSRF bool             `json:"allow_cookie_without_csrf" default:"false"`
    TrustedOrigins         []string         `json:"trusted_origins"`
    Cookie                 *CookieSection   `json:"cookie"`
    Routes                 *RoutesSection   `json:"routes"`
    Store                  *StoreSection    `json:"store"`
    Password               *PasswordSection `json:"password"`
}
```

### `KeyConfig`

Элемент набора `Section.Keys` для ротации ключей.

```go
type KeyConfig struct {
    KeyID          string        `json:"key_id"`
    Algorithm      string        `json:"alg"`
    Secret         config.Secret `json:"secret"`
    PrivateKey     string        `json:"private_key"`
    PublicKey      string        `json:"public_key"`
    PrivateKeyFile string        `json:"private_key_file"`
    PublicKeyFile  string        `json:"public_key_file"`
}
```

### `CookieSection`

Параметры cookie сессии и токенов.

```go
type CookieSection struct {
    Enabled     bool   `json:"enabled" default:"false"`
    Name        string `json:"name" default:"sid"`
    RefreshName string `json:"refresh_name" default:"sid_refresh"`
    CSRFName    string `json:"csrf_name" default:"csrf_token"`
    Secure      bool   `json:"secure" default:"true"`
    HTTPOnly    bool   `json:"http_only" default:"true"`
    SameSite    string `json:"same_site" default:"lax" validate:"oneof=lax strict none default"`
    Path        string `json:"path" default:"/"`
    Domain      string `json:"domain"`
}
```

### `RoutesSection`

Пути встроенных роутов `auth`.

```go
type RoutesSection struct {
    Login   string `json:"login" default:"/auth/login"`
    Logout  string `json:"logout" default:"/auth/logout"`
    Refresh string `json:"refresh" default:"/auth/refresh"`
    Me      string `json:"me" default:"/auth/me"`
    CSRF    string `json:"csrf" default:"/auth/csrf"`
}
```

### `StoreSection`

Настройки хранилища сессий.

```go
type StoreSection struct {
    Type  string        `json:"type" default:"memory"`
    Redis *RedisSection `json:"redis"`
}
```

### `RedisSection`

Параметры Redis-хранилища (драйвер `auth/storeredis`).

```go
type RedisSection struct {
    Addr     string        `json:"addr" default:"localhost:6379"`
    Username string        `json:"username"`
    Password config.Secret `json:"password"`
    DB       int           `json:"db" default:"0"`
    Prefix   string        `json:"prefix" default:"flecta:session:"`
    TTL      time.Duration `json:"ttl" default:"24h"`
    TLS      *TLSSection   `json:"tls"`
}
```

### `TLSSection`

Параметры TLS-подключения к Redis (`auth.RedisSection.TLS`).

```go
type TLSSection struct {
    CAFile             string `json:"ca_file"`
    CertFile           string `json:"cert_file"`
    KeyFile            string `json:"key_file"`
    ServerName         string `json:"server_name"`
    InsecureSkipVerify bool   `json:"insecure_skip_verify"`
    AllowInsecure      bool   `json:"allow_insecure"`
}
```

### `PasswordSection`

Настройки энкодера паролей.

```go
type PasswordSection struct {
    Encoder    string `json:"encoder" default:"bcrypt" validate:"oneof=pbkdf2 bcrypt argon2id"`
    Cost       int    `json:"cost" default:"12"`
    Iterations int    `json:"iterations" default:"600000"`
    Memory     uint32 `json:"memory" default:"65536"`
    Time       uint32 `json:"time" default:"3"`
    Threads    uint8  `json:"threads" default:"2"`
}
```

### `Credentials`

Логин и пароль по умолчанию.

```go
type Credentials struct {
    Username string `json:"username" validate:"required"`
    Password string `json:"password" validate:"required"`
}
```

### `Principal`

Аутентифицированный субъект.

```go
type Principal struct {
    Subject string
    Roles   []string
    Scopes  []string
    Extra   map[string]any
    Expires time.Time
}
```

#### Функции и методы

- `NewPrincipal(subject string) *Principal`: Создаёт субъекта.
- `Authorities() []string`: Возвращает роли и scopes в формате `role:<r>` и `scope:<s>`.
- `WithRoles(roles ...string) *Principal`: Добавляет роли.
- `WithScopes(scopes ...string) *Principal`: Добавляет scopes.

### `Session`

Серверная сессия (stateful).

```go
type Session struct {
    Subject string
    Roles   []string
    Scopes  []string
    Created time.Time
    Expires time.Time
    Refresh bool
}
```

### `Controller`

Контроллер встроенных роутов `auth`.

- `Encoder() password.Encoder`: Возвращает настроенный энкодер паролей.
- `Routes(r *web.Router)`: Регистрирует встроенные роуты.

### `MemoryRevoker`

In-memory реализация `Revoker` для одного инстанса.

- `NewMemoryRevoker() Revoker`: Создаёт in-memory denylist.
- `Revoke(_ context.Context, jti string, until time.Time) error`: Запоминает `jti` до `until`.
- `Revoked(_ context.Context, jti string) (bool, error)`: Проверяет, отозван ли `jti`.

### `MemoryStore`

In-memory реализация `Store` с ленивой очисткой истёкших сессий.

- `NewMemoryStore() *MemoryStore`: Создаёт in-memory хранилище.
- `Get(_ context.Context, id string) (*Session, bool)`
- `Put(_ context.Context, id string, sess *Session) error`
- `Delete(_ context.Context, id string) error`
- `DeleteBySubject(_ context.Context, subject string) error`

### `Rule` и `RuleBuilder`

Правила доступа в стиле Spring.

- `AnyRequest() RuleBuilder`: Правило для любого пути.
- `Match(pattern string) RuleBuilder`: Правило для шаблона пути (`*` — сегмент, `**` — хвост; шаблон без wildcard'ов покрывает и подпути).
- `(b RuleBuilder) Authenticated() Rule`: Требует любой аутентификации.
- `(b RuleBuilder) HasAnyAuthority(authorities ...string) Rule`: Требует любое из указанных прав.
- `(b RuleBuilder) HasAnyRole(roles ...string) Rule`: Требует любую из указанных ролей.
- `(b RuleBuilder) HasAuthority(authority string) Rule`: Требует указанное право.
- `(b RuleBuilder) HasRole(role string) Rule`: Требует указанную роль.
- `(b RuleBuilder) PermitAll() Rule`: Разрешает доступ всем.

## Типы

### `Option`

```go
type Option func(*options)
```

- `WithAuthenticator(fn func(ctx context.Context, c Credentials) (*Principal, error)) Option`
- `WithEncoder(e password.Encoder) Option`
- `WithLogin(h any) Option`
- `WithLogout(h any) Option`
- `WithMe(h any) Option`
- `WithRefresh(h any) Option`
- `WithRevoker(r Revoker) Option`
- `WithRules(r ...Rule) Option`
- `WithStore(s Store) Option`
- `WithoutRoute(name string) Option`

### `StoreFactory`

```go
type StoreFactory func(cfg *Section) (Store, error)
```

## Функции

- `Enable(opts ...Option)`: Однократно регистрирует модуль `auth` через `flecta.UseOnce`.
- `Module(opts ...Option) flecta.Component`: Возвращает stateless-компонент `flecta.Component` для `auth`.
- `Middleware() web.Middleware`: Проверяет токен, заполняет scoped `Authorization` и применяет `Rule`.
- `From(ctx context.Context) Authorization`: Возвращает `Authorization` запроса (анонимную, если `auth` не подключён).
- `Set(ctx context.Context, p *Principal, token string, exp time.Time) error`: Заполняет scoped-авторизацию для внешних аутентификаторов (OIDC, API-ключи).
- `Verify(ctx context.Context, token string) (*Principal, error)`: Проверяет Bearer-токен вне HTTP-обработчиков в рамках текущего scope запроса.
- `NewEncoder(cfg *Section) (password.Encoder, error)`: Создаёт `password.Encoder` из конфига.
- `NewSigner(cfg *Section) (*jwt.Signer, error)`: Создаёт `*jwt.Signer` из конфига (поддерживает `Section.Keys` для ротации).
- `NewStore(cfg *Section) (Store, error)`: Создаёт `Store` из конфига.
- `RegisterStore(name string, f StoreFactory)`: Регистрирует именованный драйвер хранилища (например, `"redis"`).
- `NewSessionID() (string, error)`: Генерирует случайный идентификатор серверной сессии.
- `CookieName(cfg *Section) string`: Возвращает имя cookie сессии.
- `RefreshCookieName(cfg *Section) string`: Возвращает имя cookie refresh-токена.
- `CSRFCookieName(cfg *Section) string`: Возвращает имя cookie CSRF-токена.
- `SessionCookie(cfg *Section, value string, maxAge int) string`: Формирует значение заголовка `Set-Cookie` для сессии.
- `AddPublicPath(paths ...string)`: Помечает точные пути как публичные для middleware `auth`.
- `IsPublicPath(path string) bool`: Сообщает, зарегистрирован ли путь как публичный.
