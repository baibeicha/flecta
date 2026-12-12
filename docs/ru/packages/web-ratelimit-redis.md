# Пакет `web/ratelimit/redis`

Путь импорта: `github.com/baibeicha/flecta/web/ratelimit/redis`

Распределённый token-bucket rate limiter на базе Redis для `flecta/web`.

## Константы

- `DefaultAddr = "localhost:6379"`
- `DefaultPrefix = "flecta:rl:"`
- `DefaultRPS = 10.0`
- `DefaultBurst = 20`
- `DefaultKeyBy = "ip"`

## Конфигурация

### `Section`

Секция конфигурации, привязанная к `flecta.ratelimit.redis`.

```go
type Section struct {
    Addr       string        `json:"addr" default:"localhost:6379"`
    Username   string        `json:"username"`
    Password   config.Secret `json:"password"`
    DB         int           `json:"db" default:"0"`
    Prefix     string        `json:"prefix" default:"flecta:rl:"`
    RPS        float64       `json:"rps" default:"10"`
    Burst      int           `json:"burst" default:"20"`
    KeyBy      string        `json:"key_by" default:"ip"`
    SkipPaths  []string      `json:"skip_paths"`
    FailClosed bool          `json:"fail_closed" default:"false"`
    TLS        *TLSSection   `json:"tls"`
}
```

- `Addr`, `Username`, `Password`, `DB`: Параметры подключения к Redis.
- `Prefix`: Префикс ключей хешей в Redis (по умолчанию `"flecta:rl:"`).
- `RPS`, `Burst`: Скорость пополнения и ёмкость бакета.
- `KeyBy`: `"ip"` или `"subject"`. При `"subject"` идентификатор берётся из метода `Subject() string` (или поля `Subject`) на `web.Principal` с откатом на IP, если субъект недоступен.
- `SkipPaths`: Точные пути `URL.Path`, исключённые из ограничения.
- `FailClosed`: При `true` ошибки Redis возвращают `503 Service Unavailable`; при `false` (по умолчанию) запросы пропускаются (fail-open).
- `TLS`: Параметры TLS (`nil` допускает plaintext только на loopback-адресах, если не задан `AllowInsecure`).

### `TLSSection`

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

- `CAFile`: PEM-файл доверенных корневых сертификатов (заменяет системные).
- `CertFile`, `KeyFile`: Клиентский сертификат и ключ для mTLS.
- `ServerName`: Ожидаемое имя сервера при проверке сертификата.
- `InsecureSkipVerify`: Отключает проверку сертификата сервера (только для разработки).
- `AllowInsecure`: Разрешает plaintext-подключение вне loopback, если TLS не настроен.

## Типы и функции

### `Limiter`

Неизменяемый потокобезопасный распределённый token-bucket лимитер на атомарном Lua-скрипте (`EVALSHA` с откатом на `EVAL`).

#### `New(client redis.UniversalClient, cfg *Section) (*Limiter, error)`

Создаёт `*Limiter` с часами `time.Now`.

#### `NewWithClock(client redis.UniversalClient, cfg *Section, now func() time.Time) (*Limiter, error)`

Создаёт `*Limiter` с подменяемыми часами.

#### `(l *Limiter) Allow(ctx context.Context, key string) (bool, time.Duration, error)`

Списывает один токен для `key`. Возвращает `(allowed, retryAfter, err)`.

#### `(l *Limiter) MiddlewarePriority() int`

Возвращает `20`.

#### `(l *Limiter) MiddlewareAfterAuth() bool`

Возвращает `true`, если `l != nil && l.keyBy == "subject"`, сообщая серверу `web`, что middleware должен выполняться после `MWAuth`, чтобы аутентифицированный principal уже находился в контексте.

#### `(l *Limiter) Middleware() web.Middleware`

Возвращает `web.Middleware`. При превышении лимита отвечает `429 Too Many Requests` с заголовком `Retry-After` (в целых секундах, минимум `1`).

#### `(l *Limiter) Close() error`

Закрывает собственный клиент Redis (если создан через `Module`/`Enable`).

#### `(l *Limiter) Shutdown(ctx context.Context) error`

Вызывает `l.Close()`.

### `Connect(ctx context.Context, cfg *Section) (*redis.Client, error)`

Подключается к Redis по `cfg` (с проверкой TLS) и выполняет ping с таймаутом 2 секунды.

### `Module() flecta.Component`

Возвращает stateless-бандл `flecta.Component`, регистрирующий `Section` по пути `flecta.ratelimit.redis` и `*Limiter`.

### `Enable()`

Идемпотентно регистрирует `Module()` через `flecta.UseOnce` (до вызова `flecta.ResetRegistry`).
