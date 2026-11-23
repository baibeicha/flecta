# flecta — дизайн ядра

Версия: v0.1 (design freeze). Три подсистемы: `di`, `config`, `events`. Фасад — пакет `flecta`.

## 1. Границы

**Делаем:** DI-граф на reflect, децентрализованный конфиг, типизированная in-process шина событий.
**Не делаем в v1:** прокси/AOP (`@Transactional` невозможен), hot reload конфига, scopes (request/tenant), сканирование пакетов без кодогенерации, внешние брокеры, HTTP-слой, lifecycle-раннер.

**Зависимости:** `flecta`, `flecta/di`, `flecta/events` — только stdlib. `flecta/config` — stdlib + `encoding/json/v2`. YAML/TOML — отдельные подпакеты со своими зависимостями, регистрируются как драйверы (`import _ "flecta/config/yaml"`).

## 2. Принятые решения

| # | Решение | Обоснование |
|---|---|---|
| D1 | Поверхность: `Run(...)` в `main` + `Use(...)` в `init` | оба стиля, один реестр определений |
| D2 | Объявление компонента: конструктор (B1) + поля с тегами (B2) | минимум кода, но без потери инвариантов |
| D3 | Интерфейсы: авто-биндинг по единственному реализатору | `As[I]()` в 95% случаев не нужен |
| D4 | 2+ реализатора без `Primary()` → ошибка | никакой «угадайки» |
| D5 | `[]I` = все реализаторы в порядке регистрации | группы бесплатно |
| D6 | `Private()` = видимость внутри пакета регистрации | единственная граница, которую даёт Go |
| D7 | Глобальны только определения, инстансы — в контейнере | тесты изолированы |
| D8 | Пути конфига: `flecta.<модуль>.<дальше...>` | неймспейс фреймворка, вложенность любая |
| D9 | Плейсхолдеры в стиле Spring: `${path:default}` | env + дефолты без отдельных слоёв |
| D10 | Слои: defaults → файл → профиль → `Set` | один проход декодирования |
| D11 | strict по умолчанию, только под `flecta` | ловим опечатки, не мешаем чужим ключам |
| D12 | Секции по умолчанию публичны, `Private()` для секретов | предсказуемо |
| D13 | Публикация: `events.Emitter` авто-провайдится, `Publisher[E]` — явно | generic-метод не мокается, а инстанцировать дженерик в рантайме нельзя |
| D14 | Подписка авто по `Handle(ctx, E) error`, opt-out `NotListener()` | `@EventListener` без аннотаций |
| D15 | Async: job на событие, backpressure = `error` | порядок хендлеров сохраняется |
| D16 | Sync: fail-fast по умолчанию, `Join()` — сбор всех | транзакционная семантика |
| D17 | Хуки: `Init(ctx) error` / `Shutdown(ctx) error` | контракт для будущего lifecycle |
| D18 | `Mock(...)` вместо `Replace(...)` | подмена только в тестах по смыслу |
| D19 | Термин «component», не «bean» | не тащим Spring-лексику |

## 3. Пакеты

```
flecta/          фасад: Run/Use/New/Of/Auto/Value/Config/Mock, реестр определений
flecta/di/       движок графа: Key, Container, Resolver, диагностика
flecta/config/   Secret, Decoder, Props, плейсхолдеры, кодеки
flecta/events/   Bus, Event, Middleware, Publisher[E]
flecta/config/yaml, flecta/config/toml   опциональные драйверы
```

Зависимости строго вниз: `flecta` → `{di, config, events}`; движки не знают о фасаде и друг о друге (`flecta` их связывает).

## 4. di

### 4.1 Ключ

```go
type Key struct {
    Type  reflect.Type // конкретный тип, не интерфейс
    Name  string       // "" = без имени
    Group string       // "" = не в группе
}
```

Узел графа = провайдер одного ключа + метаданные: статические зависимости, `optional`, место регистрации (`file:line`), владелец (пакет), флаги `primary`/`private`, порядковый номер.

### 4.2 Поверхность

```go
func Run(items ...any) error        // New + Build + ожидание сигнала + Close
func Use(items ...any)              // глобальный реестр; ошибки копятся до Build
func New(items ...any) *App         // тесты и кастомный main

func Of(ctor any, opts ...Opt) Component
func Auto[T any](opts ...Opt) Component       // ключ *T, поля заполняются тегами
func Value[T any](v T, opts ...Opt) Component // ключ T
func Config[T any](opts ...Opt) Component     // ключ *T, путь flecta.<модуль>
func Mock[T any](v T, opts ...Opt) Component  // подмена по ключу или патч func(*T)
func Decorate(fn any, opts ...Opt) Component  // обёртка: func(T) T

func As[I any]() Opt
func Name(s string) Opt
func Primary() Opt
func Private() Opt
func Group(s string) Opt
func Path(s string) Opt      // для Config: явный путь вместо конвенции
func NotListener() Opt
func Scoped() Opt            // экземпляр на scope
```

Параметры и результаты конструктора:

- `func(deps...) (T, error)`, `func(deps...) (A, B, error)` — несколько результатов, ошибка последняя;
- `Out`-структуры (`di.Out`, теги `name`, `group`) — для именованных/групповых результатов;
- `In`-структуры (`di.In`, теги `name`, `group`, `optional`) — для именованных/групповых зависимостей;
- `context.Context` в параметрах — build-контекст, регистрировать не нужно;
- `*slog.Logger`, `*flecta.Props`, `*events.Bus` — встроенные компоненты, регистрировать не нужно;
- смешивать `Out` с другими результатами нельзя; `nil`-указатель из конструктора — ошибка (`AllowNil()` для осознанных случаев).

### 4.3 Резолв

Для зависимости `I` (интерфейс), если провайдера `I` нет:

1. собрать зарегистрированные конкретные типы, реализующие `I`;
2. ровно один → использовать его (авто-As), в том числе для `[]I`;
3. несколько → `Primary()` побеждает; без `Primary()` — ошибка `ErrAmbiguous` со списком и `file:line`;
4. ноль → `ErrNotFound`, а в подсказке — ближайшие зарегистрированные типы и подсказка про `As[I]()`.

`Name` участвует в ключе: `inject:"primary"` на поле ищет по имени, конструктор — через `di.In{Repo Repo `name:"primary"`}`.
`Group`: `[]I` без `Group` собирает все провайдеры `I`; `Group("x")` нужен, когда нужны два независимых набора одного типа.

### 4.4 Приватность

`Private()` — узел виден только компонентам, чьё место регистрации в том же пакете (пакет определяется через `runtime.FuncForPC` от кадра `init`/`Run`; проверено: символ `pkg.init.0`). Обращение из чужого пакета — `ErrPrivate` с указанием владельца. `Private()` на корневом пакете `main` — видно всем компонентам `main`.

### 4.5 Теги полей (B2)

```go
type Server struct {
    HTTP    *HTTPSection `inject:""`              // по типу
    Repo    Repo         `inject:"primary"`       // по имени
    Handler Handler      `inject:"optional"`      // может отсутствовать
    All     []Handler    `inject:""`              // все реализаторы
    Addr    string       `value:"${flecta.http.addr:localhost:8080}"`
    Debug   bool         `value:"${DEBUG:false}"`
}
```

Правила: `inject` — зависимость графа; `value` — свойство, резолвится тем же движком плейсхолдеров, применяется после конструктора; поле с двумя тегами — ошибка; неэкспортируемое поле с тегом — ошибка (reflect не пишет); `inject:"-"` — пропустить.

### 4.6 Жизненный цикл

`Init(ctx) error` вызывается после сборки всех компонентов в топологическом порядке; `Shutdown(ctx) error` — строго в обратном. Отсутствие метода — норма. Ошибка `Init` не откатывает уже поднятые компоненты автоматически: `Close` вызывается в любом случае, ошибки `Shutdown` объединяются через `errors.Join`.

### 4.7 Диагностика

У каждого провайдера захватывается `runtime.Caller` → `file:line`. Ошибки графа печатают цепочку и все места регистрации:

```
flecta: build: di: cycle: *db.DB -> *repo.Repo -> *db.DB
  *db.DB      db/db.go:14 (NewDB)
  *repo.Repo  repo/repo.go:22 (NewRepo)
```

`Container.Validate()` проходит весь граф (включая `In`/`Out`, группы, приватность, циклы) без вызова конструкторов. `Container.Graph()` — mermaid для ревью.

### 4.8 Декораторы

`flecta.Decorate(fn)` оборачивает уже зарегистрированный компонент, не заменяя провайдер. Цепочка `base → dec1 → dec2` строится в порядке регистрации: параметр декоратора резолвится в предыдущее звено (поле `dep.forced`), поэтому цикла нет. Для интерфейса создаётся отдельный узел под ключом интерфейса — `Decorate(func(r Repo) Repo)` декорирует `Repo`, конкретный `*Postgres` остаётся сырым. Правила: `fn` — `func(T) T` или `func(T) (T, error)`, результат присваиваем к `T`; область видимости — пакет регистрации (чужой `Private` → `ErrPrivate`); `Primary`/`Name` остаются на итоговом узле.

`flecta.Mock(func(*T))` — частный случай декоратора: патчит реальный инстанс через `reflect.MakeFunc` и возвращает его же. Порядок применения: провайдеры → override-моки → патчи → декораторы, то есть декоратор всегда внешний.

### 4.9 Scopes

`flecta.Scoped()` делает компонент экземпляром на scope. `app.NewScope(ctx)` создаёт дочерний контейнер с локальным кешем; резолв идёт «локальный кеш → контейнер». Scoped-компоненты строятся лениво при первом `Resolve`, получают `Init(ctx)` сразу, `Shutdown` — в `Scope.Close` в обратном порядке. Синглтон не может зависеть от scoped: `Validate` возвращает `ErrScopeViolation`. `Container.Resolve` scoped-ключа возвращает `ErrScopedLookup`. Scoped-провайдер обязан отдавать ровно один компонент; декоратор наследует scoped-ность базового.

## 5. config

### 5.1 Пути

Корень — `flecta`. Модуль — из имени типа секции (`HTTPSection` → `http`, `DBConfig` → `db`) либо `Path("...")`. Дальше — сколько угодно уровней по `json`-тегам полей.

```go
type HTTPSection struct {
    Addr   string `json:"addr" default:"${HOST:localhost}:${PORT:8080}"`
    TLS    *TLSSection `json:"tls"`
}
```

Полные пути: `flecta.http.addr`, `flecta.http.tls.cert`. В файле — та же иерархия:

```json
{ "flecta": { "http": { "addr": ":8080", "tls": { "cert": "..." } }, "db": { "dsn": "..." } } }
```

Секции уникальны по пути; дубль → ошибка с двумя `file:line`. Один тип на двух путях — отдельные инстансы, это разрешено.

### 5.2 Слои

```
default-теги → config.json → config.<profile>.json → Set(path, v)
```

- объекты мержатся по полям, срезы и мапы заменяются целиком;
- `null` = ноль значения, не «оставить предыдущий слой»;
- профилей может быть несколько (`dev,local`), применяются слева направо;
- `default` применяется только к отсутствующим ключам;
- после мержа — подстановка плейсхолдеров, затем декод в структуру, затем валидация.

### 5.3 Плейсхолдеры

```
${path}                 значение из дерева по dot-пути
${path:default}         то же, иначе default (всё после ПЕРВОГО ':')
${HOST:localhost}:${PORT:8080}
${A:${B:8080}}          вложенный default
$${                     литерал "${"
```

Порядок поиска для `${X}`: (1) дерево по `X`; (2) env-переменная `X`; (3) для путей `flecta.*` — env с именем `X` без префикса `flecta.`, в SCREAMING_SNAKE (`flecta.http.tls.cert` → `HTTP_TLS_CERT`); (4) default; (5) ошибка `unresolved placeholder` с путём владельца. Циклы обрываются по visited-сету с цепочкой в тексте ошибки. Значения плейсхолдеров никогда не печатаются в ошибках.

Плейсхолдеры видят дерево файлов и env, но **не** `default`-теги секций (как в Spring: поле-инициализатор не становится свойством). Нужен дефолт — пиши его в плейсхолдере.

### 5.4 Кодеки

Один реестр на все источники: `time.Duration` (`"5s"` или ns), `url.URL`, `netip.Addr`, `time.Time` (RFC3339), `float`, `bool`, срезы (запятая или JSON-массив), мапы (JSON), любой `encoding.TextUnmarshaler`, `config.Secret`. После подстановки строки коэрцятся в целевой тип по типу поля; финальный декод — `json/v2` с `RejectUnknownMembers`.

### 5.5 Secret

```go
type Secret string
func (s Secret) Reveal() string
func (s Secret) String() string                 // "[REDACTED]"
func (s Secret) LogValue() slog.Value           // "[REDACTED]"
func (s Secret) MarshalJSON() ([]byte, error)   // "[REDACTED]"
func (s Secret) MarshalText() ([]byte, error)   // "[REDACTED]"
```

Известная дырка: `%#v` печатает содержимое — документируется, закрывается линтером.

### 5.6 Props

```go
func (p *Props) Get[T any](path string) (T, error)
func (p *Props) GetOr[T any](path string, def T) (T, error)
func (p *Props) MustGet[T any](path string) T
func (p *Props) Sub(path string) *Props
func (p *Props) Bind(path string, dst any) error
func (p *Props) Has(path string) bool
func (p *Props) Keys(prefix string) []string
func (p *Props) Lookup(path string) (any, bool) // негенерик-граница для моков
func (p *Props) Dump(w io.Writer) error
```

Пути абсолютные (`flecta.http.addr`), относительные — через `Sub`. `Get[Struct]("flecta.http")` = `Bind`, тот же декодер, что у секций.

### 5.7 Валидация

`Validate() error` на секции (cross-field) + теги `validate:"required,min=1s,oneof=..."`. Мини-движок в ядре: `required`, `min`, `max`, `oneof`; расширение — интерфейс `Validator`. Ошибки агрегируются по всем секциям и фатальны до запуска конструкторов:

```
flecta: config:
  flecta.db.max_open: required
  flecta.http.read_timeout: invalid duration "5" (default tag)
```

### 5.8 DX

`flecta.WriteExample(w)` — шаблон из зарегистрированных секций с дефолтами (секреты — `[REDACTED]`).
`flecta.DumpConfig(w)` — эффективный конфиг после всех слоёв, детерминированный порядок ключей, маскировка. Оба без запуска приложения.

### 5.9 Декодеры

```go
type Decoder interface {
    Name() string
    Decode(data []byte) (any, error) // → generic-дерево
}
```

Дерево нормализуется в JSON и декодируется одним `json/v2`-путём → strict, типы и тексты ошибок идентичны для JSON/YAML/TOML. Авто-дискавери: `config.{json,yaml,yml,toml}` в cwd, `FLECTA_CONFIG`, `FLECTA_PROFILE`; `flecta.New()` файлы не читает — только явный `WithConfig`.

Драйверы реализованы отдельными пакетами: `flecta/config/yaml` (`gopkg.in/yaml.v3`, расширения `.yaml`/`.yml`) и `flecta/config/toml` (`pelletier/go-toml/v2`). Подключаются side-effect импортом, регистрируются через `config.RegisterDecoder`. Ядро `flecta/config` остаётся без внешних зависимостей; YAML-ключи `map[any]any` нормализуются в строковые, TOML-даты приходят как `time.Time`.

## 6. events

### 6.1 Модель

```go
type Event struct {
    Type  reflect.Type
    Value any
    ID    uuid.UUID
    Time  time.Time
}
type Handler func(ctx context.Context, e Event) error
type Middleware func(next Handler) Handler
```

Маршрутизация — по `reflect.TypeFor[E]()`, точное совпадение типа. Интерфейс-маркеры поддерживаются (`bus.Subscribe(func(ctx, e DomainEvent) error)`), `any` запрещён. Подписка на `*E` не получает `E` — при нуле подписчиков шина проверяет зеркальный тип и пишет в лог диагностику.

### 6.2 Публикация

```go
bus.Publish(ctx, ev)                     // generic-метод, всегда доступен
events.Emitter                           // негенерик-интерфейс, авто-провайдится
events.Emit(ctx, em, ev)                 // типизированный сахар над Emitter
events.Publisher[E]                      // строгая граница для моков
events.PublisherFor[E](bus)              // адаптер, регистрируется явно:
flecta.Of(events.PublisherFor[*UserCreated])
```

Ограничение Go: `Publisher[E]` нельзя создать в рантайме — инстанцирование дженерика требует типа на компиляции, поэтому «авто-провайдинг для слушаемых E» невозможен. Вместо этого контейнер всегда отдаёт `*events.Bus` и `events.Emitter` (через `As`); строгий `Publisher[E]` регистрируется одной строкой там, где нужен, и мокается как обычный интерфейс.

### 6.3 Подписка

Ручная: `bus.Subscribe(fn, events.Async(), events.Priority(10))` → `*Subscription`.
Автоматическая: компонент с методом `Handle(ctx context.Context, e E) error` подписывается в фазе Attach; `NotListener()` отключает. Оба пути дают одинаковый план подписки, участвующий в `Validate`.

### 6.4 Sync / Async

- **Sync** (по умолчанию): тот же вызов и тот же ctx, хендлеры по порядку; ошибка — fail-fast, `events.Join()` собирает все через `errors.Join`.
- **Async**: bounded worker pool (по умолчанию `GOMAXPROCS`, очередь 1024), `context.WithoutCancel(ctx)`, job на событие (порядок хендлеров внутри события сохраняется), ошибки — в `WithErrorHandler` (дефолт slog), `Publish` их не возвращает.
- **Backpressure**: `ErrBackpressure` по умолчанию, `Drop()`/`Block()` — опции; `Block` из воркер-горутины запрещён (детект по маркеру в ctx).
- **Паника** в хендлере → `error` через `Recover()` в базовой цепочке.
- **Реентерабельность**: глубина 32 → `ErrPublishCycle`.
- **Shutdown**: закрыть приём → дренаж очереди → стоп воркеров; `Publish` после — `ErrClosed`.

### 6.5 Middleware

Одна цепочка на шину, одна на подписку: `Recover()`, `Log(l)`, `Trace()`, `Timeout(d)`. Middleware видит `Event` (тип, значение, ID, время), поэтому аудит и метрики пишутся один раз на все события.

## 7. Фазы сборки

`App.Build(ctx)` — фазы 1–5, `App.Start` вызывается внутри `Build` после `Attach`, `App.Close(ctx)` — фазы 7–8.

1. **Collect** — глобальный реестр + аргументы `Run`/`New` + встроенные компоненты (`*slog.Logger`, `*events.Bus`, `events.Emitter`); применяются `Mock`.
2. **Validate** — ключи, дубли, топосорт, циклы, видимость, авто-As, подсказки. Конструкторы не вызываются.
3. **Config** — файл → профиль → `Set` → плейсхолдеры → декод и валидация **всех** секций агрегированно.
4. **Construct** — по топопорядку: конструктор → `inject`-поля → `value`-поля → проверка `nil`.
5. **Attach** — шина, подписки по `Handle(ctx, E) error`, агрегированные ошибки.
6. **Init** — `Init(ctx)` в топопорядке (часть `Build`).
7. **Run** — ожидание SIGINT/SIGTERM (`flecta.Run`).
8. **Close** — `Shutdown(ctx)` в обратном порядке, затем дренаж шины.

Любая ошибка фаз 1–6 отменяет сборку; `Close` вызывается для уже поднятых компонентов.

## 8. Логирование (flecta/log)

Обёртка над `log/slog` без внешних зависимостей (цвета и ротация реализованы локально вместо `tint` и `lumberjack`):

- текстовый handler с шаблоном, по умолчанию `"{time} {level} {module}{msg}{attrs}"`; токены `{time}`, `{level}`, `{module}`, `{msg}`, `{attrs}`, `{source}`, `{id}`; `{{` — литерал `{`; неизвестный токен печатается как есть;
- цвета ANSI: `DEBUG` серый, `INFO` голубой, `WARN` жёлтый, `ERROR` красный; авто-отключение при `NO_COLOR`, `TERM=dumb`, не-TTY или `color: false`;
- уровни по модулям: `log.Module(l, "http")` добавляет атрибут `module`, а `flecta.log.modules: {"http": "error"}` задаёт порог; модуль без записи наследует общий уровень;
- `request_id`: `log.WithID(ctx, id)` → атрибут `request_id` и токен `{id}`;
- файловый вывод с ротацией по размеру, нумерованными бэкапами и gzip (`FileSection`);
- формат `json` — stdlib `slog.JSONHandler` с тем же фильтром по модулям.

Секция конфига — `flecta.log` (тип `log.LogSection`), регистрируется как обычная секция:

```go
flecta.Run(flecta.Config[log.LogSection]())
```

`App.Build` собирает логгер после загрузки конфига, вызывает `slog.SetDefault` и регистрирует `*slog.Logger` в DI; `flecta.WithLogger(l)` подменяет его целиком, а если компонент `*slog.Logger` зарегистрирован вручную — используется он.

## 9. Тесты

- `di`: табличные тесты графа, golden-ошибки (пути нормализуются), стабильность топопорядка, `Validate` без конструкторов.
- `config`: матрица приоритетов слоёв, strict-ошибки, сетка плейсхолдеров (default, вложенность, цикл, `$${`), маскировка `Secret` в fmt/slog/json, round-trip кодеков.
- `events`: `testing/synctest` для таймаутов, дренажа и graceful shutdown без `time.Sleep`; `runtime/pprof` goroutineleak-профиль; `-race`; паника и backpressure.

## 10. Lifecycle

`flecta/lifecycle` — раннер поверх `App`:

```go
r := lifecycle.New(app,
    lifecycle.WithBuildTimeout(30*time.Second),
    lifecycle.WithStopTimeout(15*time.Second),
    lifecycle.WithSignals(os.Interrupt, syscall.SIGTERM),
)
if err := r.Run(ctx); err != nil { ... } // Start → Wait → Stop
r.Ready()                                // собран и не останавливается
r.Health(ctx)                            // ошибки всех Checker'ов
```

`Start` собирает граф с таймаутом и объявляет готовность; `Wait` ловит сигнал или отмену ctx; `Stop` закрывает приложение с таймаутом и идемпотентен. Компоненты с методом `HealthCheck(ctx) error` собираются автоматически; `Health` возвращает `not started`/`not ready`, пока приложение не поднято.

## 11. Состояние реализации (v0.4)

`go build ./...`, `go vet ./...`, `gofmt -l .` — чисто; `go test -race ./...` — зелёный.

| Пакет | Покрытие | Что покрыто |
|---|---|---|
| `flecta/di` | 75.0% | ключи, топосорт, циклы, авто-As, Primary, группы, приватность, In/Out, inject-поля, Init/Shutdown, Mock/Override, декораторы, scopes |
| `flecta/config` | 64.8% | слои, профили, strict, плейсхолдеры, кодеки (Duration/URL/netip/TextUnmarshaler), Secret, Props, example/dump, кастомные декодеры |
| `flecta/config/yaml` | 89.5% | YAML-драйвер: вложенность, `map[any]any`, `.yml`, strict, автодискавери |
| `flecta/config/toml` | 66.7% | TOML-драйвер: таблицы, даты `time.Time`, strict |
| `flecta/events` | 77.7% | sync/async, приоритеты, fail-fast/Join, backpressure, shutdown-дренаж, panic-recovery, маркер-интерфейсы, циклы, утечки |
| `flecta/log` | 71.2% | шаблон, цвета, уровни по модулям, request_id, JSON-формат, ротация файлов |
| `flecta/lifecycle` | 82.4% | Start/Stop с таймаутами, Ready/Health, Checker-компоненты, отмена ctx |
| `flecta` | 67.3% | сквозной e2e: секции → value/inject → Init → подписка → публикация → Shutdown, секция `flecta.log`, Decorate, Mock-патч, scoped-компоненты |

Проверено на тулчейне `go1.27.4`: generic-методы и их method value, `reflect`-итераторы, `encoding/json/v2` (`RejectUnknownMembers`, `Deterministic`, `WithUnmarshalers`), `testing/synctest`, профиль `goroutineleak`.

Вне рамок v0.4: горячая перезагрузка конфига (сознательно), декораторы групп (`func([]T) []T`), scoped-провайдеры с несколькими результатами.

## 12. flecta/web

```go
web.Enable() // регистрирует flecta.http и сервер; идемпотентен

r.GET("/users/{id}", c.Get)              // 4 формы хендлера
r.POST("/users", c.Create, web.HasRole("admin"))
r.Group("/api", mw).GET("/users", c.List)
r.UseAfter(web.MWScope, myTracing)       // вставка по id
```

- **Роутер** собственный trie: `{id}`, `{path...}`, приоритет статика → параметр → catch-all, бэктрекинг, 405 с `Allow`, HEAD→GET, конфликты на регистрации с `file:line`. Матчинг: ~25 ns статика, ~26 ns параметр, 0 аллокаций; полный запрос с JSON ~1.6 µs.
- **Хендлеры:** `func(ctx[, *In]) ([Out,] error)`; `error`-only → 204, значение → 200 JSON, `web.ResponseBody`/`web.Result` — статус и заголовки.
- **Биндинг:** `path`, `query`, `header`, `cookie`, `body:""`; конверсии через `config.ConvertString` (Duration, URL, netip, TextUnmarshaler), `default:"..."`, repeated query, strict JSON-тело.
- **Ошибки:** `web.Error` + `NotFound/BadRequest/Unauthorized/Forbidden/Conflict`, `ErrorMapper`, валидация → 400 с полями, паника → 500 через `Recover`.
- **Middleware:** stdlib-совместимые, id-имена: `recover`, `request-id`, `access-log`, `scope`, `body-limit`, `auth`; глобальный реестр `web.RegisterMiddleware(id, mw, web.After(...))`.
- **Scope:** `web.Scope(ctx)` — per-request `*di.Scope`, закрывается после ответа; `web.WithRequest/Request`, `web.Subject`, `RequestIDFrom`.
- **Гейты:** `HasAuthority`, `HasAnyAuthority`, `HasRole`, `HasAnyRole`, `HasScope`; anonymous → 401, нехватка прав → 403.
- **Сервер:** `flecta.http` (`addr`, таймауты, `max_body_bytes` 1 MiB, `base_path`, `log_routes`), авто-поиск `Routes(*web.Router)`, graceful shutdown.

## 13. flecta/auth

```go
auth.Enable(
    auth.WithAuthenticator(checkPassword),
    auth.WithRules(auth.Match("/admin/**").HasRole("admin"), auth.AnyRequest().Authenticated()),
)
```

- **Секция `flecta.auth`:** mode `stateless|stateful`, 8 алгоритмов JWT, issuer, TTL/refresh TTL, заголовок, cookie, пути роутов, store, энкодер.
- **Stateless:** JWT HS/RS/ES, проверка подписи/exp/iss, Bearer > cookie; logout — no-op; refresh — новый токен в пределах `refresh_ttl`.
- **Stateful:** session id в cookie, `Store` (memory в v1), logout удаляет, refresh ротирует.
- **Authorization:** scoped-интерфейс (`Authenticated/Subject/Principal/Authorities/Has/Token/Expires`), заполняется middleware, `auth.From(ctx)`; principal кладётся в ctx для web-гейтов.
- **Роуты:** `/auth/login`, `/auth/logout`, `/auth/refresh`, `/auth/me`; переопределение `WithLogin/...`, отключение `WithoutRoute`, пути из конфига.
- **Энкодеры:** bcrypt (72-байтовый лимит), pbkdf2-sha256 (stdlib), argon2id; параметры в хэше.
- **Пароли:** `WithEncoder`, `auth/password`; bcrypt/argon2 — `x/crypto`, pbkdf2 — stdlib.

## 14. Состояние v0.5

Модули: `flecta` (ядро + web), `flecta/auth`, `flecta/config/yaml`, `flecta/config/toml`; `go.work` + `scripts/test.ps1` (vet + race по каждому модулю).

| Пакет | Покрытие |
|---|---|
| `flecta/web` | 72.7% |
| `flecta/auth` | 72.8% |
| `flecta/auth/jwt` | 77.2% |
| `flecta/auth/password` | 78.9% |

Все модули: `go vet` + `go test -race` зелёные. Вне рамок: SSE/upload, Redis-store (только интерфейс), hot reload (сознательно).

## 15. Прикладные модули web

- **`flecta/web/health`** — `health.Enable()`, секция `flecta.health` (`live_path`/`ready_path`), `Registry.Add(name, check)`; `/healthz` всегда 200, `/readyz` агрегирует проверки и отдаёт 503 с деталями.
- **`flecta/web/cors`** — `cors.Enable()`, секция `flecta.cors`; preflight, wildcard `*` и `https://*.example.com`, `Vary: Origin`, `Allow-Credentials` (несовместим с `*`), `Expose-Headers`. Секция верхнего уровня, потому что `flecta.http` декодируется строго и не принимает незнакомые вложенные ключи.
- **`flecta/web/ratelimit`** — `ratelimit.Enable()`, секция `flecta.ratelimit`; token bucket на IP или subject (`interface{ Subject() string }`), `Retry-After`, `SkipPaths`, JSON 429, ленивая чистка бакетов без фоновых горутин.
- **`flecta/web/openapi`** — `openapi.Generate(routes, info)` и `openapi.Handler(routes, info)`; OpenAPI 3.1 из `Route.InType/OutType`: path/query/header/cookie-параметры, `requestBody` из `body:""`, required из `validate`, схемы из reflect.
- **`lifecycle.Run(app, opts...)`** — SIGINT/SIGTERM + таймауты сборки/остановки; пример полного приложения: `auth/examples/webapp` (web + auth + health + cors + ratelimit + openapi).
- Глобальные middleware теперь оборачивают и 404/405, иначе CORS-preflight на несуществующий OPTIONS-маршрут не доходил бы до middleware.

Покрытие новых пакетов: `web/cors` 90.9%, `web/ratelimit` 81.1%, `web/health` 80.6%, `web/openapi` 80.5%.

## 16. Полный web-слой (v0.7)

- **SSE** (`flecta/web/sse`): `sse.Stream(ctx, fn, opts...)`, `sse.Event`, `Writer.Send/SendJSON/Comment`, `WithHeartbeat(d)`. Заголовки `text/event-stream`, flush после каждого события; heartbeat-горутина останавливается и дожидается выхода, поэтому поток не пишет в ответ после возврата. Ошибка после начала потока не превращается в JSON-ответ (committed writer).
- **Upload** (`web.Upload`): тег `file:"name"` в In-структуре, поддерживаются `web.Upload`, `*web.Upload` и их срезы; `ReadAll`/`Open`. Тело читается multipart-парсером с лимитом, `http.MaxBytesError` → 413, обязательность через `validate:"required"`. Смешивать `body` и `file` в одной структуре нельзя — ошибка на регистрации.
- **CORS на уровне сервера**: компоненты, реализующие `web.MiddlewareProvider` (`Middleware() Middleware`), сервер сам вставляет в глобальную цепочку в `Init` — отсортированными по `MiddlewarePriority`, перед `auth`. CORS имеет приоритет 10, rate limit 20; `cors.Enable()`/`ratelimit.Enable()` больше не требуют ручной вставки в контроллер.
- **pprof**: `flecta.http.pprof: true` + `pprof_prefix` (по умолчанию `/debug/pprof`); `net/http/pprof` монтируется через `web.Raw`, включая catch-all по профилям.
- **Метрики** (`flecta/web/metrics`): `metrics.Enable()`, секция `flecta.metrics`; реестр counter/gauge/histogram, Prometheus text 0.0.4, `flecta_http_requests_total`/`flecta_http_request_duration_seconds`, runtime-метрики (`go_goroutines`, `go_memstats_alloc_bytes`). `Registry` реализует `MiddlewareProvider` и подключается автоматически; `/metrics` — через `web.Raw`.
- **OpenAPI**: `components/schemas` + `$ref` для именованных структур (вложенные тоже попадают в компоненты, дублей нет), глубина ≤ 4; `MarshalYAML` и `HandlerYAML` без сторонних зависимостей.
- **Dispatching**: `responseWriter` отслеживает committed-состояние; хендлеры SSE/raw/metrics могут писать в `web.Response(ctx)` сами, диспетчер не добавляет статус/тело.

Покрытие: `web` 72.9%, `cors` 90.1%, `metrics` 90.6%, `sse` 91.2%, `health` 80.6%, `ratelimit` 80.2%, `openapi` 75.9%. Все модули: `go vet` + `go test -race` зелёные. Пример: `auth/examples/webapp` + `config.example.json` (metrics, pprof, cors, ratelimit).

## 17. Redis-store, route-pattern метрики, OpenAPI security (v0.8)

- **Redis-store** — отдельный Go-модуль `flecta/auth/storeredis` (go-redis v9), поэтому `flecta/auth` остаётся без лишних зависимостей. Драйвер регистрируется через `auth.RegisterStore("redis", factory)` и активируется конфигом:

```yaml
flecta:
  auth:
    mode: stateful
    store:
      type: redis
      redis:
        addr: localhost:6379
        password: ${REDIS_PASSWORD}
        db: 0
        prefix: "flecta:session:"
        ttl: 24h
```

  Ключ — `prefix + sessionID`, значение — JSON сессии (`encoding/json/v2`), TTL = остаток до `Session.Expires` (иначе настройка `ttl`). Фабрика делает `Ping` с таймаутом 2с и падает на старте, если Redis недоступен. Пакет тестируется без сервера через узкий `Client`-интерфейс (фейк на `redis.New*Result`), покрытие 93.8%.

- **Шаблон маршрута в контексте** — `web.RoutePattern(ctx)` возвращает `rt.Pattern` (например `/users/{id}`); роутер кладёт его в контекст до вызова цепочки. Метрики теперь пишут `route="/users/{id}"` вместо конкретного пути (fallback на `URL.Path`, если шаблона нет); `AccessLog` также логирует `route`.

- **OpenAPI security** — `openapi.WithBearerAuth(description)` добавляет `components.securitySchemes.bearerAuth` (`http`/`bearer`/`JWT`) и глобальный `security` каждому operation; также доступны `WithSecurityScheme(name, scheme)` и `WithSecurityRequirement(name, scopes...)`. `Generate/Handler/HandlerYAML` принимают опции variadic, старые вызовы совместимы.

Все пять модулей (`flecta`, `flecta/auth`, `flecta/auth/storeredis`, `flecta/config/yaml`, `flecta/config/toml`) проходят `go vet` + `go test -race`; `gofmt` чистый.

## 18. OAuth2/OIDC (v0.9)

Отдельный модуль `flecta/auth/oidc` (зависимости только здесь: `coreos/go-oidc/v3`, `golang.org/x/oauth2`):

- **Resource server** — одна секция, ноль кода:

```yaml
flecta:
  oidc:
    issuer: https://accounts.google.com
    audience: my-api
    roles_claim: realm_access.roles
```

  На старте discovery + JWKS (кэш и ротация внутри go-oidc), проверка подписи/`iss`/`aud`/`exp`, маппинг `sub`/ролей/scopes в `auth.Principal`. Middleware сам встаёт перед auth (`MiddlewarePriority 5`) и заполняет scoped-авторизацию через `auth.Set`; для opaque-токенов — introspection с client credentials.

- **Code flow + PKCE** — `login: true`, `client_id`, `client_secret`, `redirect_url`; `state`/`nonce`/`verifier` в HttpOnly-cookie, callback обменивает код, проверяет ID token и создаёт сессию через `auth.Store` (требуется `flecta.auth.mode: stateful`), затем работают `/auth/me` и гейты. `logout` удаляет сессию и уводит на `end_session_endpoint`.

- **Client credentials** — пакет `client`, секция `flecta.oauthclients`:

```yaml
flecta:
  oauthclients:
    billing:
      issuer: https://keycloak/realms/main
      client_id: orders
      client_secret: ${BILLING_SECRET}
      scopes: [billing:write]
```

  `client.Token(ctx, "billing")`, `client.Transport("billing")`, `client.HTTPClient("billing")`; discovery токен-эндпоинта кэшируется, токен кэшируется с запасом 30с, на 401 — один повтор с инвалидацией.

- **Добавлено в auth**: `auth.Set`, `auth.NewSessionID`, `auth.SessionCookie`, `auth.CookieName`; auth-middleware пропускает собственную проверку, если авторизацию уже заполнил внешний аутентификатор.

- **Попутные исправления**: config теперь маршалит `time.Duration`/`url.URL` (раньше duration в JSON-файле падал), фасад сам регистрирует секцию `flecta.log`, если её нет, и молча игнорирует дубли `Config[T]`.

Тесты: фейковый OIDC-провайдер на `httptest` (discovery, JWKS, token, introspection), e2e resource server (валидный/неверный aud/аноним), e2e code flow (PKCE, nonce, сессия, logout) и state mismatch; для client — 13 тестов (кэш, конкуренция, refresh, 401-повтор, ошибки discovery). Покрытие: `oidc` 74.3%, `oidc/client` 88.2%. Все шесть модулей зелёные под `-race`.

## 19. Полный OAuth2/OIDC (v1.0)

- **GitHub** (`auth/oidc/github`) — OAuth2 без OIDC: `flecta.github` (client_id/secret, scopes, api_base), `/auth/github/{login,callback,logout}`, `/user` + `/user/emails`, subject `github:<id>`, сессия через `auth.Store`; требует `flecta.auth.mode: stateful`.
- **Device Authorization Grant** (RFC 8628) — `client.DeviceAuthorization` + `client.WaitForToken`: интервал, `slow_down` (+5s), `authorization_pending`, `access_denied`/`expired_token`, общий дедлайн, отмена через контекст.
- **Token Exchange** (RFC 8693) — `client.Exchange`: `grant_type=...token-exchange`, `subject_token[_type]`, `audience`, `scope`, client auth.
- **Front/back-channel logout** — `frontchannel_logout`/`backchannel_logout` (по умолчанию включены): logout_token проверяется по JWKS (iss/aud/events/iat, nonce запрещён), сессии субъекта удаляются через `auth.SubjectStore` (`MemoryStore` реализует; Redis-драйвер пока нет → 501), front-channel чистит cookie и отдаёт пустую HTML-страницу.
- **DPoP** (RFC 9449) — пакет `dpop`: ES256 proof с `jwk`, `htm`/`htu`/`iat`/`jti`/`ath`, replay-кэш, RFC 7638 thumbprint; в `flecta.oidc` флаг `dpop: true`: middleware требует `Authorization: DPoP <token>` + `DPoP` proof и проверяет привязку `cnf.jkt`. Клиентская часть — `dpop.GenerateKey()` + `Key.Proof(...)`.
- Тесты: фейковый GitHub (логин/callback/me/logout, ошибки), device flow (pending/slow_down/denied/expiry/отмена), token exchange, back/front-channel e2e, DPoP e2e (валидная привязка, без proof, чужой ключ). Покрытие: `oidc` 73.6%, `client` 92.6%, `dpop` 88.2%, `github` 88.7%. Все шесть модулей — `go vet` + `go test -race` зелёные, `gofmt` чистый.

## 20. Redis-индекс, общий replay-кэш и DPoP-транспорт (v1.1)

- **`storeredis` + `DeleteBySubject`**: `Client` расширен `SAdd`/`SRem`/`SMembers`/`Expire`; `Put` пишет `prefix+"sub:"+subject` (SET + SADD + EXPIRE с тем же TTL), `Delete` снимает член индекса, `DeleteBySubject` делает `SMEMBERS` → батчевый `DEL` → `DEL` индекса. Ошибка индекса не теряет сессию и возвращается как `ErrIndex` (обёрнута дважды, `errors.Is` работает); `Delete` при ошибке `GET` не удаляет запись, чтобы не осиротить индекс. Покрытие 97.3%.
- **Общий replay-кэш DPoP**: в `dpop` появился `ReplayStore` (`Seen(ctx, jti, ttl)`), `WithReplayStore`, `UseReplayStore` (глобальный дефолт для новых `Verifier`) и `VerifyContext`/`VerifyWithTokenContext`; OIDC-middleware передаёт контекст. Redis-реализация — `storeredis.NewReplayCache(client)` (`SET NX` + TTL). Подключение до сборки приложения:

```go
dpop.UseReplayStore(storeredis.NewReplayCache(redisClient)) // Redis
// или ничего — останется in-memory кэш процесса
```

- **DPoP для M2M**: `client.WithDPoP(key)`; proof добавляется к token-запросу client credentials, к device authorization и поллингу device flow, к token exchange, а также к ресурсным запросам — `Authorization: DPoP <token>` + proof с `ath` по конкретному URL/методу; на 401 кэш инвалидируется, берётся новый токен и **новый** proof. Без опции — прежний Bearer. `Enable()` регистрирует не variadic `New`, а обёртку `newDefault(ctx, *Section)` (DI не поддерживает variadic-конструкторы).
- GitHub без PKCE оставлен осознанно: GitHub OAuth Apps PKCE не поддерживают, а GitHub Apps — другой протокол.

Покрытие: `storeredis` 97.3%, `client` 91.3%, `dpop` 87.7%. Все шесть модулей — `go vet` + `go test -race` зелёные, `gofmt` чистый.

## 21. Доступ к базам данных (v1.2)

Ядро `flecta/db` (stdlib `database/sql`, ноль зависимостей) + драйверы отдельными модулями:

```
flecta/db/               DB, Query[T]/QueryOne[T]/QueryUsing[T], RowMapper, Named, Tx/savepoints
flecta/db/migrate/       embed-миграции, checksums, advisory lock / BEGIN IMMEDIATE
flecta/db/sqlite/        modernc.org/sqlite (без cgo)
flecta/db/postgres/      jackc/pgx/v5/stdlib
```

- **Конфиг** `flecta.db`: `driver`, `dsn`, `max_open` (20), `max_idle` (10), `conn_max_lifetime` (30m), `slow_query`. `db.Enable()` даёт компонент `*db.DB` (Ping на старте, `Close` при остановке, `Health(ctx)` для readiness).
- **Запросы**: `d.Query[T](ctx, sql, args...)`, `d.QueryOne[T]`, `d.Exec`, скаляры (`QueryOne[int64]`), `QueryUsing[T](ctx, mapper, ...)` для точечного маппера.
- **Маппинг**: `RowMapper[T]` + `MapperFunc[T]`; `db.RegisterMapper[User](m)` регистрирует маппер по типу, и `Query[User]` использует его автоматически (реестр приоритетнее автогенерации, `QueryUsing` приоритетнее реестра). Без регистрации — авто-план по тегам `db:"col"`: строится один раз на тип, кэшируется, на строку остаются только `Scan` и присваивание. Неизвестные колонки игнорируются, `db.StrictColumns()` включает ошибку.
- **Параметры**: `db.Named{"id": 1}` → `$1`/`?` по диалекту; `::cast` не трогается, литералы/комментарии/dollar-quote пропускаются; смешивать `:name` и `?`/`$1` нельзя (ошибка); лишние/недостающие имена — ошибка.
- **Транзакции**: `d.Tx(ctx, fn)`; `tx.Nested(ctx, fn)` — `SAVEPOINT`/`ROLLBACK TO`/`RELEASE`, ошибка внутреннего блока откатывает только его. SQLite и Postgres.
- **Миграции** `db/migrate`: `migrate.New(fsys, dir, db, log)` + `Init` (вызывается контейнером при Build) и `Enable(fsys, dir)`; файлы `0001_init.sql` (+ `.down.sql` игнорируются), sha256-checksum, таблица `flecta_schema_migrations`, повторный запуск — no-op, изменённый checksum — ошибка. Postgres — `pg_advisory_lock` на выделенном соединении, SQLite — `BEGIN IMMEDIATE`; SQL-сплиттер понимает строки, комментарии, кавычки и dollar-quote.
- **Драйверы**: SQLite — `sqlite.Enable()`, Postgres — `postgres.Enable()`; Postgres-интеграционные тесты гоняются только при `FLECTA_TEST_POSTGRES_DSN`, иначе skip.
- Пример: `db/sqlite/examples/todo` (миграции + зарегистрированный маппер + `QueryUsing`).

Состояние: 8 модулей, `go vet` + `go test -race` зелёные, `gofmt` чистый; `db/sqlite`-бенчмарки: ~7.7 µs на запрос с двумя строками (включая пул и сканирование).

## 22. Multi-DB, метрики, MySQL, query builder, Mongo (v1.3)

- **Несколько БД**: `db.Enable()` (одиночное соединение + `*db.DB`) и `db.EnableMulti()` (только `*db.Manager`). Конфиг:

```yaml
flecta:
  db:
    connections:
      default:   {driver: postgres, dsn: ${DATABASE_URL}}
      analytics: {driver: mysql, dsn: ${MYSQL_URL}}
```

  `Manager.DB(name)`, `Default()`, `Names()`, `Health()` (все), `Close()` (все, идемпотентно). `*db.DB` получил `Name()`, `Close()` стал идемпотентным. Соединения изолированы и открываются eagerly с Ping.
- **Диалекты**: `Dialect` теперь отдаёт `SupportsReturning()`/`SupportsLastInsertID()`; драйверам достаточно `db.QuestionDialect(name, returning, lastInsert)` или `db.DollarDialect(name)` — новый SQL-драйвер это ~20 строк.
- **MySQL**: `db/mysql` (go-sql-driver v1.9.3), `?`, savepoints, LastInsertId, без RETURNING; интеграционные тесты под `FLECTA_TEST_MYSQL_DSN`.
- **Метрики БД**: `db.Observer` + `db.RegisterObserver`; `web/metrics.Enable()` подключает observer и отдаёт `flecta_db_queries_total{db,op,status}` и `flecta_db_query_duration_seconds{db,op}`. Никакой связи db → web/metrics.
- **Query builder** (`db/qb`, отдельный модуль, squirrel v1.5.4): `qb.Select/Insert/Update/Delete`, условия `Eq/Ne/Gt/In/Like/IsNull/And/Or/Not`, `Build(dialect)` → SQL+args с `$n`/`?`; `Returning` проверяет возможности диалекта.
- **Репозиторий и пагинация** (`db/qb/repo`): `repo.New[T](d, "users", repo.WithPK("id"))`, `ByID/All/Insert/Update/Delete`, `Page` с keyset (`After`) и offset; PK/колонки — из `db`-тегов; Insert через RETURNING или LastInsertId.
- **MongoDB** (`db/mongo`, mongo-driver/v2): `Section{uri, database, timeout}`, `New` с Ping, typed `Collection[T]` — `Insert/Find/FindOne/UpdateByID/DeleteByID/Count`, `ErrNotFound`, опции `Limit/Skip/Sort`. Общий SQL-интерфейс с Mongo сознательно не делался: унифицирован только management-слой.

Проверка: 11 модулей (`flecta`, `auth`, `auth/storeredis`, `auth/oidc`, `config/yaml`, `config/toml`, `db/{sqlite,postgres,mysql,mongo,qb}`), `go vet` + `go test -race` зелёные, `gofmt` чистый. Интеграционные тесты Postgres/MySQL/Mongo пропускаются без `FLECTA_TEST_*_DSN/URI`; живой сервер не поднимался. Покрытие: `db/qb` 86.2%, `db/qb/repo` 81.3%, `storeredis` 97.3%.

## 23. Кэш (v1.4)

- **Ядро `flecta/cache`** (без зависимостей): `Cache` (`Get/Set/Delete/Version/Bump`), `Key`, `HashKey` (sha256 от SQL+JSON-args, детерминированно), `GetJSON/SetJSON`, `VersionedKey`, `GetOrLoad[T]` с собственным singleflight (один load на ключ в процессе), `VersionCache` (локальный кэш версий с TTL 1s), `Observer`.
- **Пространства версий** — основная инвалидация: ключ содержит `tag:vN`, запись делает `Bump` → новые чтения строят новый ключ, старые умирают по TTL. O(1) на запись, без перебора ключей. Точечный `Delete` — для известных ключей.
- **Драйверы**: `cache/memory` (`flecta.cache.memory`, LRU + TTL, версии в процессе) и `cache/redis` (`flecta.cache.redis`, префикс ключей, версии через `INCR` без TTL, чтобы не «воскресить» старые ключи). Redis даёт общее пространство версий между инстансами, но не push-инвалидацию; memory — пер-процессный.
- **Интеграция `cache/cached`**: `cached.New(repo, cache, "users", 5*time.Minute)` — декоратор с `ByID/Insert/Update/Delete`; запись → `Bump(table)` best-effort после успешной операции, чтение — `VersionedKey` + `GetOrLoad`; ошибки кэша fail-open (идём в БД). Плюс `cached.Query[T](ctx, c, d, tags, ttl, sql, args...)` — кэш произвольного SELECT с хэшем запроса.
- **Метрики**: `metrics.Enable()` подключает `cache.Observer`; `flecta_cache_requests_total{namespace,op,result}`, `flecta_cache_load_duration_seconds{namespace}`.
- **Границы**: нет кэша внутри `db.DB`, кэширования транзакций, прогрева, pub/sub-инвалидации и отрицательного кэша (по умолчанию).

Покрытие: `cache` 86.7%, `cache/memory` 99.0%, `cache/redis` 89.4%, `cache/cached` 93.1%. Все 14 модулей — `go vet` + `go test -race` зелёные, `gofmt` чистый; интеграционные тесты Redis пропускаются без `FLECTA_TEST_REDIS_ADDR`.

## 24. Stream API (v1.5)

`flecta/stream` — ленивые fluent-цепочки на `iter.Seq` (Go 1.27, generic-методы):

```go
emails := stream.Of(users...).
    Filter(func(u User) bool { return u.Active }).
    Map(func(u User) string { return u.Email }).
    Distinct().
    Sorted(strings.Compare).
    Limit(100).
    Collect()
```

- конструкторы `Of`, `From(iter.Seq)`, `Range`;
- промежуточные: `Filter`, `Map`, `MapErr`, `FlatMap`, `DistinctBy`, `Sorted`, `Limit`, `Skip`, `Peek`, `TakeWhile`, `DropWhile`;
- терминалы: `Collect`, `CollectErr`, `ForEach`, `ForEachErr`, `Count`, `Any`, `All`, `First`, `Reduce`, `ToMap`, `GroupBy`, `Err`;
- free-функции там, где нужен constraint на `T`: `Distinct[T comparable]`, `Join`, `Sum[T Number]`;
- **reusable** по умолчанию (каждый терминал заново запускает цепочку), `SingleUse()` делает поток одноразовым (повторный терминал паникует);
- **MapErr** останавливает цепочку на первой ошибке; ошибка доступна через `Err()`/`CollectErr()`, при повторном запуске сбрасывается;
- **Parallel(n)** включает ordered map/filter (результат в исходном порядке) и `ForEach` без гарантии порядка; параллельные операторы материализуют вход, поэтому короткое замыкание после них не работает;
- `Limit` может запросить у источника n+1 элемент (push-модель iter.Seq) — задокументировано тестом.

Ограничения Go, зафиксированные сознательно: generic-методы не реализуют интерфейсы (Stream нельзя абстрагировать), нет лямбд, `Distinct` без параметра невозможен как метод (только free-функция), нет variance.

Бенчмарк: 1000 элементов `Filter+Map+Collect` — 6.8 µs / 15 allocs против 515 ns / 0 allocs у ручного цикла (~13×), т.е. Stream — про читаемость сервисного кода, не про горячие циклы.

### Коллекторы

`Collector[T, A, R]` (`Init/Accumulate/Combine/Finish`) + `Stream.CollectWith`; `Combine` включает параллельный сбор (ordered chunks), без него — последовательно.

- базовые: `ToList`, `ToSet`, `ToMap`, `Joining(sep, prefix, suffix)`, `JoiningBy`, `Counting`, `Summing`, `Averaging`, `Reducing`;
- группировка: `GroupingBy`, `GroupingByWith(key, downstream)`, `PartitioningBy`, `PartitioningByWith` (тип `Partition[A]{True,False}`);
- адаптеры: `Mapping(f, downstream)`, `Filtering(pred, downstream)`, `CollectingAndThen(downstream, after)`, `Teeing(first, second, merge)`.

```go
byCity := stream.Of(people...).CollectWith(
    stream.GroupingByWith(
        func(p Person) string { return p.City },
        stream.Summing(func(p Person) int { return p.Age }),
    ))
```

Покрытие `stream` 87.5%. Попутно исправлен флейк auth: в выдаваемые JWT добавлен `jti` — refresh в ту же секунду больше не возвращает идентичный токен.

Все 14 модулей — `go vet` + `go test -race` зелёные, `gofmt` чистый.

## 25. Микросервисная экосистема (v1.6)

- **`flecta/resilience`**: `Policy` с `Retry/Backoff`, `Timeout`, `CircuitBreaker`, `Bulkhead`; `Permanent(err)` отключает повторы; breaker с half-open пробой. Протокол-независим, используется клиентами и брокерами.
- **`flecta/broker`**: `Broker` (`Publish/Subscribe/Close`), `Message` (`Topic/Key/Headers/Body/Attempt`), `SubOptions` (`Workers/MaxRetries/RetryDelay/DLQTopic/Buffer`), `RetryMessage`/`DLQMessage`, JSON-хелперы `PublishJSON`/`SubscribeJSON`. In-memory драйвер `broker.NewMemory()` — fan-out по группам, competing consumers внутри группы, retry и DLQ.
- **`flecta/outbox`**: транзакционный outbox поверх `db` и `broker.Publisher`: `Add(ctx, tx, msgs...)` в той же транзакции, `Migrate` под диалект (Postgres/SQLite/MySQL), `RunOnce`/`Start`/`Stop`, at-least-once; неудачная публикация увеличивает `attempts` и оставляет запись.
- Дальше (эта же версия): `httpc`, `grpc`, `broker/{kafka,nats,rabbitmq}`, `otel` — см. §26.

## 26. Транспорты и наблюдаемость (v1.6)

- **`flecta/httpc`** (core): менеджер клиентов из `flecta.httpc.clients` (`base_url`, `timeout`, `retries`, `retry_wait`, headers), `Get/Post/Put/Patch/Delete[T]`, `Do`. Ретраи только для идемпотентных методов и только на сетевые ошибки/5xx/429, `Retry-After` уважается, тело перематывается через `GetBody`; `4xx` — `*httpc.Error` без повторов. Проброс `X-Request-ID` из ctx и Bearer через `WithTokenSource`; `httpc.Observer` → метрики `flecta_http_client_requests_total` + histogram.
- **`flecta/grpc`** (модуль): сервер с авто-регистрацией `Routable` (`Register(*grpc.Server)`), health/reflection по флагам, интерсепторы в порядке `recover → request-id → access-log → metrics → auth → user`; auth включается `grpc.WithVerifier(auth.Verify)` и создаёт DI-scope на RPC (поэтому `auth.From`/`auth.Set` работают). Клиент: пул соединений по имени, timeout, retry через `resilience` (только `Unavailable`/`DeadlineExceeded`), проброс request-id и Bearer.
- **Брокеры** (единый `broker.Broker` + опции):
  - `broker/kafka` (franz-go): consumer groups, retry через `<topic>.retry` с `flecta-attempt`, DLQ `<topic>.dlq` с `flecta-error`/`flecta-original-topic`, коммит только после успеха; kfake в тестах.
  - `broker/nats` (JetStream): durable на группу, `NakWithDelay`, DLQ после `MaxRetries`, дедуп по `Nats-Msg-Id`, embedded NATS в тестах.
  - `broker/rabbitmq` (amqp091): topic-exchange, DLX + alternate-exchange изолирует DLQ, retry через отложенную публикацию, ack/nack; интеграционные тесты под `FLECTA_TEST_RABBITMQ_URL`.
  - `broker.NewMemory()` — fan-out по группам, competing consumers, retry и DLQ.
- **`flecta/outbox`**: `Migrate` под диалект, `Add(ctx, tx, msgs...)` в бизнес-транзакции, `RunOnce`/`Start`/`Stop`, at-least-once; неудачная публикация увеличивает `attempts` и оставляет запись.
- **`flecta/otel`** (модуль): пустой `Endpoint` → no-op (сеть не нужна), иначе OTLP/HTTP + `ParentBased` sampler; HTTP-server middleware (`MiddlewarePriority 15`), `DBObserver`, `CacheObserver`, `WrapRoundTripper`; spans `db.query`, `cache.<op>`, `http.client`; `Shutdown` идемпотентен.
- **`flecta/resilience`**: `Retry/Backoff`, `Timeout`, `CircuitBreaker` (half-open), `Bulkhead`, `Permanent(err)`.

Проверка: 19 модулей (`flecta`, `auth`, `auth/storeredis`, `auth/oidc`, `cache/{cached,memory,redis}`, `config/{yaml,toml}`, `db/{sqlite,postgres,mysql,mongo,qb}`, `grpc`, `otel`, `broker/{kafka,nats,rabbitmq}`) — `go vet` + `go test -race` зелёные, `gofmt` чистый. Внешние интеграции (Kafka/NATS/RabbitMQ/Postgres/MySQL/Mongo/Redis) гоняются только при `FLECTA_TEST_*`; NATS и Kafka дополнительно покрыты embedded/kfake.

## 27. P1/P2 и security-проход (v1.7)

**Наблюдаемость и транспорт:**
- `broker.Observer` + метрики `flecta_broker_operations_total{broker,topic,op,result}` / histogram; эмитится memory/kafka/nats/rabbitmq.
- `grpc.MetricsObserver(reg)` → `flecta_grpc_requests_total{service,method,code}`, histogram; TLS/mTLS-конфиг сервера и клиента (`ca_file`, `client_auth`, `server_name`).
- OTel auto-wiring: при непустом endpoint `New` сам вешает DB/cache/httpc-наблюдателей; `WithAutoInstrument(false)` отключает; no-op без endpoint.
- `httpc`: SSRF-защита (абсолютный URL только http/https, чужие host без токенов и заголовков, `ErrPathEscape` против `..`), метрики клиента.
- `web/metrics`: route-шаблон + `unmatched`, лимит серий `max_series` (1000) со свёрткой в `other`.

**Данные и кэш:**
- `db.QueryIter[T]`, `QueryTimeout`, `InsertBatch`, `db/drivertest`; outbox `Purge`, Postgres `SKIP LOCKED`; пакет `inbox` (дедупликация по ключу).
- `cache.LockedGetOrLoad` + `Locker`, Redis Lua-lock, Redis pub/sub инвалидация (`Bump` → `Watch` → `VersionCache.Invalidate`).
- Redis распределённый rate limit (`web/ratelimit/redis`, Lua token bucket).

**Web и DX:**
- TLS/HTTP2, статика (запрет симлинков), trusted proxies (`ClientIP`), security headers, серверные таймауты, санитизация upload + 413/415, CORS без отражения чужих origin.
- `web/websocket` (coder/websocket, `Handle` + Conn).
- CLI `flecta new/version/doctor` со скаффолдом проекта.
- `openapi/clientgen`: генерация типизированного клиента (структуры, path/query, requestBody, ответы) с `go/format` и тестом `go build`.
- `broker/events`: мост bus↔broker (`ToBroker`/`FromBroker`), `discovery` (static/DNS SRV, round-robin/weighted, manager), `config/vault` и `config/consul`.
- Документация: `README.md`, `docs/quickstart.md`, `docs/modules.md`, `docs/observability.md`, `BENCHMARKS.md`.

**Security-проход** (по `SECURITY_AUDIT.md`, 81 находка, 8 High — все закрыты):
- refresh-токены с `tok`-claim, ротация и отзыв (`Revoker`, memory), access нельзя использовать для refresh, logout отзывает пару;
- CSRF double-submit (opt-in) для cookie-аутентификации;
- OIDC audience обязателен для resource server; Kafka TLS/SASL в конфиге; NATS не светит пароль; SQL-идентификаторы валидируются; `health`-секция исправлена на `flecta.health`.

Итог: 23 модуля — `go vet` + `go test -race` зелёные, `gofmt` чистый. Осталось: P0 (CI, release-теги, удаление `replace`), Medium/Low из аудита, живые интеграционные прогоны (Postgres/MySQL/Mongo/Redis/RabbitMQ), SPIFFE/hot-reload/grpc-gateway.

## 28. Закрытие Medium/Low, живые интеграции и оптимизация (v1.9)

- **Security:** все 8 High закрыты; из 73 Medium/Low — 67 Fixed (аудит §7), плюс A-02, C-01, H-01, H-04, P-01..P-03, S-02, R-01 добиты в v1.9 (cookie off by default, Kafka `allow_plaintext`, httpc `allow_absolute_urls`, gRPC `allow_anonymous`, клампы паролей, редакция URL, Redis TLS). Остались 5 задокументированных Partial (A-10, C-07, D-01, G-01, W-05) — все Low/Medium.
- **Живые интеграции:** Docker (postgres:16, mysql:8, mongo:7, redis:7, rabbitmq:3) — 190/190 PASS, 27 интеграционных тестов, контейнеры очищены.
- **Оптимизация:** `db.record` больше не нормализует SQL, если нет наблюдателей и slow-log (fast-path без аллокаций на каждый запрос); бенчмарки в `BENCHMARKS.md`, медиана покрытия 81.8%.
- **Сканеры:** govulncheck по 24 модулям — 0 достижимых уязвимостей; gosec — 17 срабатываний, все триажированы (реальное — клампы паролей, закрыто).

Итог: **24 модуля**, `go vet` + `go test -race` зелёные, `gofmt` чистый.
## 29. Прикладные фичи v2.0

- **API keys** (`auth/apikey`): ключи `flk_<id>_<secret>`, хранится только sha256(secret), constant-time; `Store` (memory), `Issue`, `Revoke`, TTL; middleware `X-API-Key` через `web.MiddlewareProvider` (до auth) и `auth.Set`; scopes/roles работают в gates.
- **WebSocket hub** (`web/websocket`): `Hub.Handle(ctx, room, fn)`, `Broadcast/Members/Count`, per-client очередь с drop при переполнении, ping, `SendJSON`, `Close`; presence.
- **SSE resume** (`web/sse`): `Broker` с ring buffer на stream, монотонные ID, `Handler(stream)` читает `Last-Event-ID` (header/query), досылает пропущенные и переходит в live; медленный подписчик отключается; `Last-Event-ID: 0` — весь буфер.
- **Outbox v3**: `Stats`, `ListDead`, `ReplayDead`, `PurgeDead`, `WithShard(index,total)` (`id % total`, MySQL `MOD`); dead-letter/backoff уже были.
- **CLI generators**: `flecta gen module`, `gen client --spec openapi.json` (через `openapi/clientgen`), `gen migration` (нумерация, `--down`).
- **OTel logs/metrics** (`otel`): `LogHandler(next)` экспортирует slog через OTLP logs; `MeterProvider`/`Meter` с periodic reader; `RegisterMetrics(reg)` через `metrics.Registry.Snapshot` экспортирует observable gauge; `Section.Logs/Metrics/MetricInterval`.
- **Audit log** (`audit`): `Event`, `Sink`, slog/broker sinks, `Logger.Log` (actor/request-id/IP из ctx), `Middleware` (method/path/status, без тел).
- **Feature flags** (`flags`): `Provider` (config snapshot/env), приоритет последнего провайдера, `Set` поверх, `Subscribe`, `Enable` через секцию `flecta.flags`.

Проверка: 24 модуля, `go vet` + `go test -race` зелёные, `gofmt` чистый; новые пакеты покрыты тестами (SSE 93.7%, WS hub 84.0%, flags 88.7%).