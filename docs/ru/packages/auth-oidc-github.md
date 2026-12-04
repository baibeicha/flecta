# Пакет `github`

Путь импорта: `github.com/baibeicha/flecta/auth/oidc/github`

Вход через GitHub OAuth2 (Authorization Code + PKCE S256) для `flecta/auth`. Регистрирует секцию конфигурации `flecta.github` и встроенные роуты `login`, `callback` и `logout`. Поскольку GitHub не поддерживает OIDC, профиль и основной подтверждённый email запрашиваются из REST API GitHub (`/user`, `/user/emails`), а аутентификация сохраняется в stateful-сессии `flecta/auth` (`auth.Store`).

## Интерфейсы

### `StateStore`

Одноразовое серверное хранилище для OAuth2 state и PKCE verifier.

```go
type StateStore interface {
    Put(ctx context.Context, id string, st State) error
    Take(ctx context.Context, id string) (State, bool, error)
}
```

- `Put(ctx context.Context, id string, st State) error`: Сохраняет `st` по ключу `id`.
- `Take(ctx context.Context, id string) (State, bool, error)`: Атомарно извлекает и удаляет `st`.

## Структуры

### `Section`

Секция конфигурации `flecta.github`.

```go
type Section struct {
    ClientID     string         `json:"client_id" validate:"required"`
    ClientSecret config.Secret  `json:"client_secret"`
    RedirectURL  string         `json:"redirect_url" default:"/auth/github/callback"`
    AfterLogin   string         `json:"after_login" default:"/"`
    Scopes       []string       `json:"scopes" default:"read:user,user:email"`
    AuthURL      string         `json:"auth_url" default:"https://github.com/login/oauth/authorize"`
    TokenURL     string         `json:"token_url" default:"https://github.com/login/oauth/access_token"`
    APIBase      string         `json:"api_base" default:"https://api.github.com"`
    SessionTTL   time.Duration  `json:"session_ttl" default:"24h"`
    CookieSecure bool           `json:"cookie_secure" default:"true"`
    StateCookie  string         `json:"state_cookie" default:"flecta_github_state"`
    Routes       *RoutesSection `json:"routes"`
}
```

### `RoutesSection`

Пути встроенных роутов GitHub.

```go
type RoutesSection struct {
    Login    string `json:"login" default:"/auth/github/login"`
    Callback string `json:"callback" default:"/auth/github/callback"`
    Logout   string `json:"logout" default:"/auth/github/logout"`
}
```

### `State`

Серверная запись OAuth2 state.

```go
type State struct {
    State     string
    Verifier  string
    ExpiresAt time.Time
}
```

- `State`: CSRF state-токен.
- `Verifier`: PKCE code verifier.
- `ExpiresAt`: Время истечения.

### `MemoryStateStore`

Потокобезопасная in-memory реализация `StateStore` для одного инстанса (лимит 10 000 записей).

#### Функции

- `NewMemoryStateStore() *MemoryStateStore`: Создаёт новое хранилище `MemoryStateStore`.

#### Методы `MemoryStateStore`

- `Put(ctx context.Context, id string, st State) error`: Сохраняет `st` и лениво очищает просроченные записи при переполнении.
- `Take(ctx context.Context, id string) (State, bool, error)`: Атомарно забирает и удаляет `st`, возвращая `false`, если запись отсутствует или просрочена.

### `Controller`

Контроллер встроенных роутов GitHub OAuth2 (`login`, `callback`, `logout`). Реализует `web.Routable`.

#### Функции

- `NewController(cfg *Section, store auth.Store, authCfg *auth.Section) (*Controller, error)`: Создаёт `Controller`. Требует `authCfg.Mode == "stateful"`, непустой `cfg.ClientID`, HTTPS для `cfg.APIBase` (HTTP разрешён только для localhost) и ненулевой `store`.
- `NewControllerWithOptions(cfg *Section, store auth.Store, authCfg *auth.Section, opts ...Option) (*Controller, error)`: Аналогичен `NewController`, но принимает дополнительные `Option`.

#### Методы `Controller`

- `WithLogger(l *slog.Logger) *Controller`: Задаёт логгер контроллера (по умолчанию `slog.Default()`).
- `Routes(r *web.Router)`: Регистрирует `GET` для `Login` и `Callback` и `POST` для `Logout`.

## Типы

### `Option`

```go
type Option func(*Controller)
```

- `WithStateStore(s StateStore) Option`: Задаёт пользовательское хранилище `StateStore` (например, Redis).

## Функции

- `Module() flecta.Component`: Возвращает stateless-компонент `flecta.Component`, объединяющий `Section` (`flecta.Path("github")`) и `NewController`.
- `Enable()`: Регистрирует `Module()` однократно через `flecta.UseOnce`. Требует подключённых `web.Enable` и `auth.Enable` (в режиме stateful).
