# Пакет `client`

Путь импорта: `github.com/baibeicha/flecta/auth/oidc/client`

Пул именованных OAuth2-клиентов для `flecta`: client credentials, device authorization grant (RFC 8628) и token exchange (RFC 8693). Выполняет OIDC discovery (`/.well-known/openid-configuration`), кэширует access-токены для каждого клиента и опционально добавляет DPoP proof (RFC 9449).

## Переменные

- `ErrNilSection`: Возвращается, если `New` получил `nil` вместо `*Section`.
- `ErrNoIssuer`: Возвращается, если у клиента не задан `Issuer`.
- `ErrUnknownClient`: Возвращается при обращении к незарегистрированному имени клиента.
- `ErrDiscovery`: Возвращается при ошибке получения или разбора discovery-документа.
- `ErrNoTokenEndpoint`: Возвращается, если в discovery-документе отсутствует `token_endpoint`.
- `ErrNoDeviceEndpoint`: Возвращается, если в discovery-документе отсутствует `device_authorization_endpoint`.
- `ErrNoDeviceCode`: Возвращается, если ответ `device_authorization_endpoint` не содержит `device_code` или `WaitForToken` получил `nil`/пустой `DeviceCode`.
- `ErrNoSubjectToken`: Возвращается при вызове `Exchange` с пустым `SubjectToken`.

## Структуры

### `Config`

Настройки одного OAuth2-клиента.

```go
type Config struct {
    Issuer       string        `json:"issuer" validate:"required"`
    ClientID     string        `json:"client_id" validate:"required"`
    ClientSecret config.Secret `json:"client_secret"`
    Scopes       []string      `json:"scopes"`
    DeviceScopes []string      `json:"device_scopes"`
    Audience     string        `json:"audience"`
}
```

- `Issuer`: URL OIDC issuer.
- `ClientID`: OAuth2 `client_id`.
- `ClientSecret`: OAuth2 `client_secret`.
- `Scopes`: Запрашиваемые scopes для client credentials (и fallback для device flow).
- `DeviceScopes`: Scopes для device authorization flow.
- `Audience`: Необязательный параметр `audience`.

### `Section`

Секция конфигурации `flecta.oauthclients`.

```go
type Section struct {
    Clients map[string]Config `json:"clients"`
}
```

- `Clients`: Карта имени клиента в `Config`.

### `DeviceCode`

Ответ `device_authorization_endpoint` (RFC 8628 §3.2).

```go
type DeviceCode struct {
    DeviceCode              string
    UserCode                string
    VerificationURI         string
    VerificationURIComplete string
    ExpiresIn               time.Duration
    Interval                time.Duration
}
```

### `TokenExchange`

Параметры запроса token exchange (RFC 8693).

```go
type TokenExchange struct {
    SubjectToken       string
    SubjectTokenType   string
    Resource           string
    Audience           string
    Scopes             []string
    RequestedTokenType string
    ActorToken         string
    ActorTokenType     string
}
```

- `SubjectToken`: Обмениваемый токен (обязателен).
- `SubjectTokenType`: По умолчанию `urn:ietf:params:oauth:token-type:access_token`.
- `Resource`: Необязательный целевой ресурс.
- `Audience`: Необязательный `audience` выдаваемого токена.
- `Scopes`: Необязательные запрашиваемые scopes.
- `RequestedTokenType`: Необязательный тип запрашиваемого токена.
- `ActorToken`: Необязательный токен актора.
- `ActorTokenType`: Необязательный тип токена актора.

### `Clients`

Пул именованных OAuth2-клиентов с общим кэшем discovery и кэшем токенов на каждого клиента.

#### Функции

- `New(ctx context.Context, cfg *Section, opts ...Option) (*Clients, error)`: Создаёт клиентов из `cfg` и выполняет discovery для каждого уникального `Issuer`.

#### Методы `Clients`

- `Token(ctx context.Context, name string) (string, error)`: Возвращает закэшированный или новый access-токен клиента `name` (обновляется за 30с до истечения).
- `Transport(name string) http.RoundTripper`: Возвращает `http.RoundTripper`, подставляющий `Authorization: Bearer <token>` (или `Authorization: DPoP <token>` и заголовок `DPoP` при использовании `WithDPoP`). При `401 Unauthorized` сбрасывает кэш токена и повторяет запрос один раз.
- `HTTPClient(name string) *http.Client`: Возвращает `&http.Client{Transport: c.Transport(name)}`.
- `DeviceAuthorization(ctx context.Context, name string) (*DeviceCode, error)`: Запускает device authorization grant (RFC 8628).
- `WaitForToken(ctx context.Context, name string, dc *DeviceCode) (*oauth2.Token, error)`: Опрашивает token endpoint до подтверждения пользователем, истечения срока `dc` или отмены `ctx`. Обрабатывает `authorization_pending` и `slow_down`.
- `Exchange(ctx context.Context, name string, req TokenExchange) (*oauth2.Token, error)`: Выполняет обмен токена по RFC 8693.

## Типы

### `Option`

```go
type Option func(*Clients)
```

- `WithDPoP(key *dpop.Key) Option`: Включает DPoP (RFC 9449) для всех клиентов пула.

## Функции

- `Module() flecta.Component`: Возвращает stateless-компонент `flecta.Component`, объединяющий `Section` (`flecta.Path("oauthclients")`) и `*Clients`.
- `Enable()`: Регистрирует `Module()` однократно через `flecta.UseOnce`.
