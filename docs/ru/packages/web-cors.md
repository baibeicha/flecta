# Пакет `web/cors`

Путь импорта: `github.com/baibeicha/flecta/web/cors`

CORS-middleware для `flecta/web`.

## Конфигурация

### `Section`

Секция конфигурации, привязанная к `flecta.cors`.

```go
type Section struct {
    AllowedOrigins   []string      `json:"allowed_origins"`
    AllowedMethods   []string      `json:"allowed_methods" default:"GET,POST,PUT,PATCH,DELETE,HEAD,OPTIONS"`
    AllowedHeaders   []string      `json:"allowed_headers" default:"Content-Type,Authorization"`
    ExposedHeaders   []string      `json:"exposed_headers"`
    AllowCredentials bool          `json:"allow_credentials" default:"false"`
    MaxAge           time.Duration `json:"max_age" default:"5m"`
}
```

- `AllowedOrigins`: Список разрешённых origin. По умолчанию пуст (CORS выключен). Поддерживает:
  - `"*"` — разрешён любой origin (в ответе выставляется `Access-Control-Allow-Origin: *`).
  - `"https://app.example.com"` — точное совпадение без учёта регистра.
  - `"https://*.example.com"` — wildcard-шаблон для поддоменов любого уровня; пустой поддомен (`"https://.example.com"`) отклоняется.
- `AllowedMethods`: Разрешённые HTTP-методы. Приводятся к верхнему регистру, дубли удаляются.
- `AllowedHeaders`: Разрешённые заголовки запроса в preflight. Приводятся к каноническому виду, дубли удаляются.
- `ExposedHeaders`: Заголовки ответа, доступные браузеру. Приводятся к каноническому виду, дубли удаляются.
- `AllowCredentials`: Включает `Access-Control-Allow-Credentials: true`. Нельзя сочетать с `"*"` или пустым `AllowedOrigins`.
- `MaxAge`: Время кэширования preflight-ответа (`Access-Control-Max-Age` в секундах).

## Ошибки

- `ErrWildcardCredentials`: Возвращается из `New`, если `AllowCredentials == true` и в `AllowedOrigins` есть `"*"`.
- `ErrCredentialsWithoutOrigins`: Возвращается из `New`, если `AllowCredentials == true` и не задано ни одного явного или шаблонного origin.
- `ErrInvalidOriginPattern`: Возвращается из `New`, если шаблон origin содержит более одного `"*"`.

## Типы и функции

### `CORS`

Скомпилированная конфигурация CORS.

#### `New(cfg *Section) (*CORS, error)`

Компилирует `Section` в `*CORS`. При `cfg == nil` используются методы по умолчанию (`GET`, `POST`, `PUT`, `PATCH`, `DELETE`, `HEAD`, `OPTIONS`), заголовки по умолчанию (`Content-Type`, `Authorization`), `MaxAge` `5m` и пустой `AllowedOrigins` (CORS выключен).

#### `(c *CORS) MiddlewarePriority() int`

Возвращает `10`, чтобы CORS выполнялся раньше остальных глобальных middleware.

#### `(c *CORS) Middleware() web.Middleware`

Возвращает `web.Middleware`. При `c == nil` возвращает no-op middleware.

Поведение:
- Всегда добавляет `Vary: Origin` в каждый ответ.
- Запросы без заголовка `Origin` пропускаются без изменений.
- Неразрешённый `Origin`: preflight (`OPTIONS` с `Access-Control-Request-Method`) возвращает `204 No Content` без CORS-заголовков; обычные запросы проходят дальше без CORS-заголовков.
- Разрешённый `Origin` (валидируется как `http` или `https` `scheme://host[:port]` без userinfo, пути, query и fragment):
  - Preflight возвращает `204 No Content` с `Access-Control-Allow-Origin`, `Access-Control-Allow-Methods`, `Access-Control-Allow-Headers`, опциональными `Access-Control-Allow-Credentials` и `Access-Control-Max-Age`.
  - Обычный запрос выставляет `Access-Control-Allow-Origin`, опциональные `Access-Control-Allow-Credentials` и `Access-Control-Expose-Headers`, затем вызывает `next`.

### `Module() flecta.Component`

Возвращает stateless-бандл `flecta.Component`, регистрирующий `Section` по пути `flecta.cors` и `New` (`*CORS`).

### `Enable()`

Идемпотентно регистрирует `Module()` через `flecta.UseOnce` (до вызова `flecta.ResetRegistry`).
