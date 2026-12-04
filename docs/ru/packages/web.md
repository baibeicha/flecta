# Пакет `web`

Путь импорта: `github.com/baibeicha/flecta/web`

HTTP-сервер, radix-tree маршрутизатор, типизированный биндинг запросов/ответов, цепочка middleware, проверки безопасности и загрузка файлов для `flecta`.

## Конфигурация

### `HTTPSection`

Секция конфигурации, привязанная к `flecta.http`. Включает адрес прослушивания, параметры TLS, таймауты, доверенные прокси, лимиты тела, заголовки безопасности, доверенные хосты, лимиты загрузки и pprof.

### `Module() flecta.Component`

Возвращает stateless-бандл `flecta.Component`, регистрирующий `HTTPSection` по пути `flecta.http` и `NewServer`.

### `Enable()`

Идемпотентно регистрирует `Module()` через `flecta.UseOnce` (до вызова `flecta.ResetRegistry`).

## Сервер

### `Server`

#### `NewServer(c *di.Container, cfg *HTTPSection, l *slog.Logger) *Server`

Создаёт `*Server` с `*Router` и регистрирует провайдеры middleware.

#### `(s *Server) Router() *Router`

Возвращает `*Router`.

#### `(s *Server) Init(ctx context.Context) error`

Замораживает маршрутизатор и запускает HTTP/HTTPS-сервер.

#### `(s *Server) Shutdown(ctx context.Context) error`

Корректно останавливает HTTP-сервер.

#### `(s *Server) Addr() string`

Возвращает адрес, на котором слушает сервер.

## Маршрутизатор и Middleware

### `Router`

Radix-tree HTTP-маршрутизатор с поддержкой групп маршрутов, локальных и глобальных middleware и раздачи статики.

- `NewRouter() *Router`
- `(r *Router) GET(pattern string, h any, mw ...Middleware)`
- `(r *Router) POST(pattern string, h any, mw ...Middleware)`
- `(r *Router) PUT(pattern string, h any, mw ...Middleware)`
- `(r *Router) PATCH(pattern string, h any, mw ...Middleware)`
- `(r *Router) DELETE(pattern string, h any, mw ...Middleware)`
- `(r *Router) Static(prefix, dir string)` / `(r *Router) StaticE(prefix, dir string) error`: Безопасная раздача статических файлов (отклоняет симлинки и выход за пределы каталога).
- `(r *Router) RegisterMiddleware(id string, mw Middleware)`
- `(r *Router) Use(mw ...Middleware)`
- `(r *Router) UseBefore(id string, mw ...Middleware)` / `(r *Router) UseAfter(id string, mw ...Middleware)`
- `(r *Router) RegisterMiddlewareBefore(target, id string, mw Middleware)` / `(r *Router) RegisterMiddlewareAfter(target, id string, mw Middleware)`
- `(r *Router) Replace(id string, mw Middleware)`
- `(r *Router) Middlewares() []string` / `(r *Router) HasMiddleware(id string) bool`
- `(r *Router) Routes() []*Route`
- `(r *Router) SetNotFound(h http.Handler)`
- `(r *Router) SetMethodNotAllowed(h func(w http.ResponseWriter, req *http.Request, allowed []string))`
- `(r *Router) SetUploadConfig(cfg UploadConfig)`
- `(r *Router) SetErrorMapper(m ErrorMapper)`
- `(r *Router) Freeze(dispatch func(*Route) http.Handler) error` / `(r *Router) FreezeDefault() error`
- `(r *Router) ServeHTTP(w http.ResponseWriter, req *http.Request)`

### Встроенные константы и интерфейсы Middleware

- `MWClientIP = "client-ip"`
- `MWBodyLimit = "body-limit"`
- `MWSecurityHeaders = "security-headers"`
- `MWTrustedHosts = "trusted-hosts"`
- `MiddlewareProvider`: Интерфейс для DI-компонентов, автоматически регистрирующих глобальные middleware.
- `ScopeFactory`: Интерфейс создания DI-scope на каждый запрос.
- `TrustedProxies(cidrs []string) (Middleware, error)`

## Запросы, ответы, контекст и безопасность

- Хелперы контекста: `WithScope`, `Scope`, `WithRequest`, `Request`, `WithResponse`, `Response`, `WithRequestID`, `RequestIDFrom`, `ClientIP`, `RoutePattern`.
- `Raw(h http.Handler) any`: Оборачивает стандартный `http.Handler` для использования в `web`.
- `FieldError`: Ошибка валидации/биндинга конкретного поля ввода.
- `ResponseBody`, `JSON(status int, body any) ResponseBody`, `StatusError(status int, msg string) error`, `ErrorMapper`, `WriteError(w http.ResponseWriter, req *http.Request, err error)`.
- Проверки доступа:
  - Интерфейс `Principal`, `WithPrincipal`, `PrincipalFrom`
  - `HasAuthority(authority string) Middleware`
  - `HasAnyAuthority(authorities ...string) Middleware`
  - `HasRole(role string) Middleware`
  - `HasAnyRole(roles ...string) Middleware`
  - `HasScope(scope string) Middleware`

## Загрузка файлов (Multipart)

- `DefaultMaxUploadBytes int64 = 32 << 20` (32 МиБ)
- `DefaultMaxUploadFiles = 10`
- `Upload`: Загруженный файл с методами `Open() (multipart.File, error)`, `ReadAll() ([]byte, error)`, `Header() *multipart.FileHeader`, `SafeName() string`.
- `UploadConfig` / `DefaultUploadConfig() UploadConfig`: Ограничения размера, количества файлов и допустимых MIME-типов.
