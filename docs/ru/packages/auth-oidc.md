# Пакет `oidc`

Путь импорта: `github.com/baibeicha/flecta/auth/oidc`

Интеграция OAuth2/OIDC для `flecta`: resource server (JWT/introspection + DPoP), Authorization Code flow с PKCE и front-channel/back-channel logout.

## Константы

- `StateTTL = 10 * time.Minute`: Время жизни серверной записи незавершённой попытки входа.

## Переменные

- `ErrAudienceRequired`: Возвращается, если `ResourceServer` равен `true`, а `Audience` не задан.
- `ErrPublicURLRequired`: Возвращается, если `DPoP` равен `true`, а `PublicURL` не задан.
- `ErrReplayStoreRequired`: Возвращается, если `DPoP` равен `true` с Redis-хранилищем, `dpop.UseReplayStore` не настроен и `AllowInMemoryReplay` равен `false`.
- `ErrStateNotFound`: Возвращается, если запись `state` отсутствует, истекла или уже использована.

## Интерфейсы

### `StateStore`

Потокобезопасное одноразовое хранилище состояния попытки входа OIDC.

```go
type StateStore interface {
    Put(ctx context.Context, id string, st State, ttl time.Duration) error
    Take(ctx context.Context, id string) (State, error)
}
```

- `Put(ctx context.Context, id string, st State, ttl time.Duration) error`: Сохраняет `st` на время `ttl`.
- `Take(ctx context.Context, id string) (State, error)`: Атомарно извлекает и удаляет `st`, возвращая `ErrStateNotFound` при отсутствии или истечении.

## Структуры

### `Section`

Секция конфигурации `flecta.oidc`.

```go
type Section struct {
    Issuer              string         `json:"issuer" validate:"required"`
    Audience            string         `json:"audience"`
    ClientID            string         `json:"client_id"`
    ClientSecret        config.Secret  `json:"client_secret"`
    RedirectURL         string         `json:"redirect_url" default:"/auth/oidc/callback"`
    AfterLogin          string         `json:"after_login" default:"/"`
    Scopes              []string       `json:"scopes" default:"openid"`
    PublicURL           string         `json:"public_url"`
    ResourceServer      bool           `json:"resource_server" default:"true"`
    Login               bool           `json:"login" default:"false"`
    Introspection       bool           `json:"introspection" default:"false"`
    DPoP                bool           `json:"dpop" default:"false"`
    AllowInMemoryReplay bool           `json:"allow_in_memory_replay" default:"false"`
    FrontChannelLogout  bool           `json:"frontchannel_logout" default:"true"`
    BackChannelLogout   bool           `json:"backchannel_logout" default:"true"`
    RolesClaim          string         `json:"roles_claim" default:"roles"`
    ScopesClaim         string         `json:"scopes_claim" default:"scope"`
    AccessTokenTypes    []string       `json:"access_token_types"`
    HTTPTimeout         time.Duration  `json:"http_timeout" default:"10s"`
    StateCookie         string         `json:"state_cookie" default:"flecta_oidc_state"`
    CookieSecure        bool           `json:"cookie_secure" default:"true"`
    SessionTTL          time.Duration  `json:"session_ttl" default:"24h"`
    Routes              *RoutesSection `json:"routes"`
}
```

### `RoutesSection`

Пути встроенных OIDC-роутов.

```go
type RoutesSection struct {
    Login        string `json:"login" default:"/auth/oidc/login"`
    Callback     string `json:"callback" default:"/auth/oidc/callback"`
    Logout       string `json:"logout" default:"/auth/oidc/logout"`
    FrontChannel string `json:"front_channel" default:"/auth/oidc/frontchannel-logout"`
    BackChannel  string `json:"back_channel" default:"/auth/oidc/backchannel-logout"`
}
```

### `State`

Серверная запись попытки входа.

```go
type State struct {
    Nonce     string
    Verifier  string
    CreatedAt time.Time
}
```

- `Nonce`: Nonce из authorization request (сверяется с ID-токеном).
- `Verifier`: PKCE `code_verifier` (S256).
- `CreatedAt`: Время создания записи.

### `MemoryStateStore`

In-memory реализация `StateStore` для одного инстанса.

#### Функции

- `NewMemoryStateStore() *MemoryStateStore`: Создаёт процессное хранилище `StateStore`.

#### Методы `MemoryStateStore`

- `Put(_ context.Context, id string, st State, ttl time.Duration) error`: Сохраняет `st` на `ttl` (по умолчанию `StateTTL` при `ttl <= 0`).
- `Take(_ context.Context, id string) (State, error)`: Атомарно удаляет и возвращает `st` (`ErrStateNotFound` при отсутствии или истечении).

### `Provider`

Выполняет OIDC discovery, работу с JWKS, настройку OAuth2 и проверку ID-токенов.

#### Функции

- `NewProvider(ctx context.Context, cfg *Section) (*Provider, error)`: Выполняет discovery и подготавливает ключи и эндпоинты.

### `Service`

Resource server: проверяет access-токены провайдера и заполняет scoped-авторизацию `flecta/auth`. Реализует `web.MiddlewareProvider`.

#### Функции

- `NewService(p *Provider, cfg *Section, authCfg *auth.Section, store auth.Store) (*Service, error)`: Создаёт `Service`. Для режима `Login` требуется stateful `auth`.

#### Методы `Service`

- `Middleware() web.Middleware`: Проверяет Bearer/DPoP-токен провайдера.
- `MiddlewarePriority() int`: Возвращает приоритет middleware, размещающий OIDC раньше CORS, rate limit и `auth`.

### `Controller`

Встроенные OIDC-роуты (`login`, `callback`, `logout`, `frontchannel-logout`, `backchannel-logout`). Реализует `web.Routable`.

#### Функции

- `NewController(svc *Service, cfg *Section, authCfg *auth.Section, store auth.Store) *Controller`: Создаёт контроллер с `MemoryStateStore`.
- `NewControllerWithStateStore(svc *Service, cfg *Section, authCfg *auth.Section, store auth.Store, states StateStore) *Controller`: Создаёт контроллер с явным `StateStore` (или `MemoryStateStore`, если `states == nil`).

#### Методы `Controller`

- `Routes(r *web.Router)`: Регистрирует OIDC-роуты, если включён `cfg.Login`.

## Функции

- `Module() flecta.Component`: Возвращает stateless-компонент `flecta.Component`, объединяющий `Section` (`flecta.Path("oidc")`), `Provider`, `StateStore`, `Service` и `Controller`.
- `Enable()`: Регистрирует `Module()` однократно через `flecta.UseOnce`.
