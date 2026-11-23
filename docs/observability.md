# Наблюдаемость

Метрики, идентификаторы запросов, трейсинг, health-проверки, pprof и логи в flecta.
Всё перечисленное — обычные модули: подключаются `Enable()` и настраиваются секциями
конфига.

Оглавление:

- [Метрики](#метрики)
  - [Включение](#включение)
  - [Встроенные метрики](#встроенные-метрики)
  - [Runtime-метрики](#runtime-метрики)
  - [Метрики gRPC](#метрики-grpc)
  - [Свои метрики](#свои-метрики)
- [Request-ID](#request-id)
- [OpenTelemetry](#opentelemetry)
- [Health и readiness](#health-и-readiness)
- [pprof](#pprof)
- [Логи](#логи)
- [Минимальный набор для продакшена](#минимальный-набор-для-продакшена)

## Метрики

Модуль `flecta/web/metrics` — свой реестр (counter/gauge/histogram) и экспозиция в
формате Prometheus text 0.0.4 (`text/plain; version=0.0.4; charset=utf-8`), без
внешних зависимостей ([web/metrics/metrics.go](../web/metrics/metrics.go)).

### Включение

```go
import "github.com/baibeicha/flecta/web/metrics"

metrics.Enable()
```

`metrics.Enable()` идемпотентен: регистрирует секцию `flecta.metrics`, компоненты
`*metrics.Registry` и `*metrics.Endpoint`, а также подключает реестр как наблюдателя
`db.Observer`, `cache.Observer`, `httpc.Observer` и `broker.Observer`. Сам реестр
реализует `web.MiddlewareProvider`, поэтому его HTTP-middleware сервер вставляет
автоматически.

```yaml
flecta:
  metrics:
    path: /metrics   # по умолчанию /metrics
    enabled: true    # false — маршрут не регистрируется
```

`/metrics` монтируется через `web.Raw`, то есть пишет ответ самостоятельно, минуя
диспетчер хендлеров. Путь обязан начинаться с `/`, иначе конструктор вернёт
`metrics.ErrInvalidPath`.

### Встроенные метрики

| метрика | тип | метки | источник события |
| --- | --- | --- | --- |
| `flecta_http_requests_total` | counter | `method`, `route`, `status` | HTTP-middleware реестра |
| `flecta_http_request_duration_seconds` | histogram | `method`, `route`, `status` | там же |
| `flecta_db_queries_total` | counter | `db`, `op`, `status` | `db.Observer` |
| `flecta_db_query_duration_seconds` | histogram | `db`, `op` | `db.Observer` |
| `flecta_cache_requests_total` | counter | `namespace`, `op`, `result` | `cache.Observer` |
| `flecta_cache_load_duration_seconds` | histogram | `namespace` | `cache.Observer` (только `op=load`) |
| `flecta_http_client_requests_total` | counter | `client`, `method`, `status` | `httpc.Observer` |
| `flecta_http_client_request_duration_seconds` | histogram | `client`, `method` | `httpc.Observer` |
| `flecta_broker_operations_total` | counter | `broker`, `topic`, `op`, `result` | `broker.Observer` |
| `flecta_broker_operation_duration_seconds` | histogram | `broker`, `topic`, `op` | `broker.Observer` |
| `flecta_grpc_requests_total` | counter | `service`, `method`, `code` | `grpc.Observer` |
| `flecta_grpc_request_duration_seconds` | histogram | `service`, `method` | `grpc.Observer` |

Значения меток:

- `route` — шаблон маршрута (`/users/{id}`), а не конкретный URL; если шаблона нет
  (404/405), берётся `URL.Path`. Шаблон кладёт в контекст роутер, читается через
  `web.RoutePattern(ctx)`.
- `status` у HTTP — числовой код ответа; паника без записанного заголовка
  учитывается как 500. У HTTP-клиента `status` — это `ok`/`error`, а не код.
- `op` у БД — `query`/`exec`; у кэша — `get`/`set`/`delete`/`bump`/`load`; у
  брокера — `publish`/`handle`/`retry`/`dlq`.
- `result` у кэша — `hit`/`miss`/`ok`/`error`; у брокера и HTTP-клиента —
  `ok`/`error`.
- `db` — имя соединения (`default`, `analytics`…), `broker` — драйвер
  (`memory`, `kafka`, `nats`, `rabbitmq`).

Границы histogram одинаковы для всех duration-метрик:
`0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5` секунд; `+Inf` добавляется
при экспозиции.

Метрики gRPC пишет не `metrics.Enable()`, а наблюдатель gRPC-модуля: `web/metrics`
не импортирует `grpc`, иначе получился бы цикл импортов. Подключение — вручную
(см. [ниже](#метрики-grpc)).

### Runtime-метрики

К экспозиции всегда добавляются две gauge-метрики процесса, которые не хранятся в
реестре и пересчитываются на каждом скрейпе:

| метрика | смысл |
| --- | --- |
| `go_goroutines` | число горутин процесса |
| `go_memstats_alloc_bytes` | байты, занятые в куче |

Если пользовательская метрика названа так же, побеждает пользовательская: дублей
семейства в экспозиции не бывает.

### Метрики gRPC

```go
import (
	fgrpc "github.com/baibeicha/flecta/grpc"
	"github.com/baibeicha/flecta/web/metrics"
)

reg := metrics.NewRegistry()
fgrpc.RegisterObserver(fgrpc.MetricsObserver(reg))
```

`MetricsObserver(nil)` возвращает no-op наблюдатель, поэтому проверять nil не нужно.
События приходят и от сервера, и от клиента: вызов к самому себе учитывается дважды
(как входящий и исходящий) — разделять направления метрика не умеет.

### Свои метрики

```go
reg, err := app.Container().Resolve[*metrics.Registry]()
if err != nil {
	return err
}

reg.Inc("orders_created_total", "Created orders.", map[string]string{"region": "eu"})
reg.Set("orders_queue_depth", "Orders waiting in queue.", nil, 42)
reg.Observe("orders_handle_seconds", "Order handling latency.", nil, d)
```

`Registry.Handler() http.Handler` отдаёт экспозицию, если нужно смонтировать её
самому (например, на отдельном порту через `web.Raw`).

## Request-ID

Middleware `request-id` встроен в сервер и включён всегда
([web/middleware.go](../web/middleware.go)):

1. читает заголовок `X-Request-ID` входящего запроса;
2. если его нет — генерирует UUID;
3. возвращает значение в ответном заголовке `X-Request-ID`;
4. кладёт идентификатор в контекст двумя путями: `flectalog.WithID(ctx, id)` (ключ
   `log`) и `web.WithRequestID(ctx, id)`.

Достать идентификатор:

```go
func handler(ctx context.Context) error {
	id := web.RequestIDFrom(ctx) // "" если middleware не отработал
	slog.InfoContext(ctx, "handling", "id", id) // в текстовом логе будет request_id=...
	return nil
}
```

Где идентификатор используется дальше:

- **Логи.** `flecta/log` при непустом `log.WithID` добавляет атрибут `request_id`
  к каждой записи и подставляет его в токен `{id}` шаблона.
- **Access-log.** Пишет `method`, `path`, `route`, `status`, `dur`, `bytes`; сам
  `request_id` добавляет handler логов, читая его из контекста записи.
- **Метрики.** `route` берётся из `web.RoutePattern(ctx)`, поэтому кардинальность
  ограничена числом маршрутов.
- **Исходящий HTTP.** `httpc` копирует `X-Request-ID` из контекста в запрос, если
  заголовок ещё не задан явно, и делает это только для безопасных заголовков
  ([httpc/client.go](../httpc/client.go)).
- **gRPC.** Серверный интерсептор читает/генерирует `x-request-id`, кладёт в
  контекст (`grpc`-контекст) и возвращает в headers; клиентский интерсептор
  переносит его в исходящую metadata.

## OpenTelemetry

Модуль `flecta/otel` — отдельный Go-модуль (нужен `replace`).

```go
import "github.com/baibeicha/flecta/otel"

otel.Enable()
```

```yaml
flecta:
  otel:
    endpoint: localhost:4318      # OTLP/HTTP: host:port или полный URL
    insecure: true                # схема URL перекрывает флаг
    service_name: orders          # по умолчанию flecta
    service_version: 1.2.3
    sample_ratio: 0.1             # 0..1, по умолчанию 1
```

**No-op по умолчанию.** Пустой `endpoint` — валидная конфигурация: провайдер не
создаётся, сеть не используется, spans не пишутся, `Tracer()` отдаёт no-op трейсер.
Приложение собирается и работает как обычно. Пропагаторы (W3C TraceContext +
Baggage) выставляются глобально в обоих режимах.

Что инструментируется:

| что | как | имена и атрибуты |
| --- | --- | --- |
| входящий HTTP | middleware `Middleware()`, `MiddlewarePriority() == 15` (после CORS, до rate limit) | имя `<method> <route>`; `http.method`, `http.route`, `http.target` (404/405), `http.status_code`; 5xx и паника → статус Error |
| SQL | `DBObserver()` → `db.Observer` | `db.query`; `db.name`, `db.operation`, `db.statement` (нормализованный, ≤ 256 байт, с признаком секрета не пишется) |
| кэш | `CacheObserver()` → `cache.Observer` | `cache.<op>`; `cache.key`, `cache.namespace`, `cache.result` |
| исходящий HTTP | `HTTPClientObserver()` → `httpc.Observer` или `WrapRoundTripper(rt)` | имя — метод; `http.method`, `http.url` (пароль маскируется), `http.status_code` |

Начало client-span'а сдвигается на измеренную длительность операции, поэтому в
бэкенде видна реальная латентность, а не время работы экспортёра.

**Auto-instrument.** При непустом `endpoint` `New`/`Enable` сам подключает
наблюдателей DB, кэша и HTTP-клиента (`WithAutoInstrument(true)` — по умолчанию).
Отключить: `otel.New(ctx, cfg, otel.WithAutoInstrument(false))` — например, если
наблюдатели регистрируются вручную или несколько `*Telemetry` делят процесс.

**Ограничения, зафиксированные в коде:**

- ресурсные атрибуты — только `service.name`/`service.version`;
- `db.system` не заполняется (в `db.Event` нет диалекта), вместо него `db.name`;
- gRPC-модуль не инструментируется автоматически: у `grpc` есть свой `Observer`
  (метрики), OTel-обёртки для gRPC-вызовов нет — при необходимости span создаётся
  вручную через `Tracer()`;
- `Telemetry.Shutdown(ctx)` идемпотентен; на нулевом значении — no-op.

## Health и readiness

```go
import "github.com/baibeicha/flecta/web/health"

health.Enable()
```

```yaml
flecta:
  health:
    live_path: /healthz   # всегда 200, {"status":"ok"}
    ready_path: /readyz   # агрегирует проверки
```

> **Известное расхождение с DESIGN §15.** В текущих исходниках `health.Enable()`
> регистрирует `flecta.Config[Section]()` без `flecta.Path("health")`, поэтому путь
> секции выводится из имени типа (`flecta.section`), а ключи `flecta.health` из YAML
> пока не применяются: `/healthz` и `/readyz` работают с дефолтными путями. Поля
> `live_path`/`ready_path` в секции есть, и при появлении явного пути начнут
> действовать без изменений в коде приложения. Обход сегодня — не вызывать
> `health.Enable()`, а собрать контроллер явно:
> `reg := health.NewRegistry()`, затем компоненты `flecta.Value(reg)` и
> `flecta.Value(health.NewController(reg, &health.Section{LivePath: "/livez", ReadyPath: "/readyz"}))`.
> Оба вызова `Enable()` и ручная сборка одновременно не нужны: два `Controller`
> зарегистрируют один и тот же маршрут и получат конфликт на регистрации.

`/readyz` вызывает все зарегистрированные проверки и при ошибке отдаёт
`503 Service Unavailable` с телом `{"status":"unhealthy","error":"..."}`; при успехе —
`{"status":"ok"}`. Проверки регистрируются в реестре:

```go
func registerChecks(app *flecta.App, d *db.DB) error {
	reg, err := app.Container().Resolve[*health.Registry]()
	if err != nil {
		return err
	}
	reg.Add("orders-db", d.Health) // func(ctx context.Context) error
	return nil
}
```

`Registry.Check(ctx)` агрегирует ошибки через `errors.Join` и подписывает каждую
именем проверки.

Отдельно есть `lifecycle.Runner` — он собирает все компоненты с методом
`HealthCheck(ctx) error` (`lifecycle.Checker`) и отдаёт:

```go
r := lifecycle.New(app)
if err := r.Start(ctx); err != nil { return err }
defer r.Stop(ctx)

r.Ready()        // собран и не останавливается
if err := r.Health(ctx); err != nil {
	// "lifecycle: not started: ..." / "lifecycle: not ready" / ошибки Checker'ов
}
```

Собственный health-check есть у `*db.DB` (`Health(ctx)` = `PingContext`), у
`*db.Manager` (все соединения). gRPC-сервер поднимает стандартный gRPC health-сервис
при `flecta.grpc.health: true`.

## pprof

```yaml
flecta:
  http:
    pprof: true
    pprof_prefix: /debug/pprof   # значение по умолчанию
```

Монтируются (через `web.Raw`) маршруты
([web/server.go](../web/server.go)):

| метод | путь |
| --- | --- |
| GET | `/debug/pprof/` |
| GET | `/debug/pprof/cmdline` |
| GET | `/debug/pprof/profile` |
| GET | `/debug/pprof/symbol` |
| POST | `/debug/pprof/symbol` |
| GET | `/debug/pprof/trace` |
| GET | `/debug/pprof/{name...}` (catch-all по профилям) |

```sh
go tool pprof http://localhost:8080/debug/pprof/profile?seconds=30
curl -s http://localhost:8080/debug/pprof/goroutine?debug=1
```

pprof — это диагноз, а не продакшн-фича: включайте по требованию и закрывайте
сетевой периметр.

## Логи

Логгер собирает `flecta` при `Build`: если секция `flecta.log` зарегистрирована, она
используется; `flecta.WithLogger(l)` подменяет логгер целиком, а если компонент
`*slog.Logger` зарегистрирован вручную, компоненты получают его. Собранный логгер
становится `slog.SetDefault` и доступен компонентам как `*slog.Logger`.

Секция `flecta.log` (тип `log.LogSection`):

| поле | по умолчанию | смысл |
| --- | --- | --- |
| `level` | `info` | `debug`/`info`/`warn`/`error` |
| `format` | `text` | `text` (свой handler) или `json` (stdlib `slog.JSONHandler`) |
| `time_format` | `15:04:05.000` | формат времени в текстовом handler'е |
| `template` | `{time} {level} {module}{msg}{attrs}` | шаблон строки |
| `color` | авто | `false` отключает ANSI |
| `source` | `false` | добавлять `file:line` |
| `stdout` | `true` | писать в stdout |
| `modules` | — | порог уровня по модулям, например `{"http": "warn"}` |
| `file` | — | `path`, `max_size_mb` (100), `max_backups` (5), `compress` (true) |

Токены шаблона: `{time}`, `{level}`, `{module}`, `{msg}`, `{attrs}`, `{source}`,
`{id}`; `{{` — литерал `{`; неизвестный токен печатается как есть. `{id}` — это
`request_id` из контекста (`log.WithID`).

Уровни по модулям: `log.Module(l, "http")` добавляет атрибут `module`, а
`flecta.log.modules` задаёт порог; модуль без записи наследует общий уровень.

Цвета: `DEBUG` серый, `INFO` голубой, `WARN` жёлтый, `ERROR` красный;
авто-отключение при `NO_COLOR`, `TERM=dumb`, не-TTY или `color: false`.

Файловый вывод — с ротацией по размеру, нумерованными бэкапами и gzip; при
`format: json` фильтр по модулям сохраняется.

Access-log (middleware `access-log`, включён в сервер) пишет по строке на запрос:

```text
http: method=GET path=/users/42 route=/users/{id} status=200 dur=1.2ms bytes=57 request_id=...
```

## Минимальный набор для продакшена

```go
func main() {
	web.Enable()
	health.Enable()
	metrics.Enable()
	otel.Enable()

	app := flecta.New(/* компоненты */)
	if err := lifecycle.Run(app,
		lifecycle.WithBuildTimeout(30*time.Second),
		lifecycle.WithStopTimeout(15*time.Second),
	); err != nil {
		slog.Error("application stopped with error", "err", err)
	}
}
```

```yaml
flecta:
  http:
    addr: ":8080"
    pprof: false
  log:
    level: info
    format: json
    modules:
      http: warn
  metrics:
    path: /metrics
  health:
    live_path: /healthz   # см. примечание о секции health выше
    ready_path: /readyz
  otel:
    endpoint: ""          # пусто — no-op; адрес коллектора включает экспорт
    service_name: orders
    sample_ratio: 0.1
```

Чек-лист:

- `/healthz` — liveness (всегда 200), `/readyz` — readiness (503 при отказе
  зависимостей);
- `/metrics` не выставлен в интернет без авторизации;
- `pprof` выключен или закрыт периметром;
- логи в JSON, `request_id` присутствует в каждой записи;
- OTel no-op допустим: пустой `endpoint` не ломает сборку и не ходит в сеть.
