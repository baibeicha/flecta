# 01. Архитектура и инварианты flecta

## 1. Что такое flecta

Модульный Go-фреймворк: `main` описывает компоненты, flecta собирает граф DI, читает конфиг под неймспейсом `flecta.*`, поднимает HTTP/брокеры/БД и вызывает `Init`/`Shutdown` в топологическом порядке. Дизайн ядра — `DESIGN.md` (§1–§28), модули — `docs/modules.md`, аудит — `SECURITY_AUDIT.md`.

**Факты проекта (проверять перед анализом, дерево активно меняется):**

| Параметр | Значение на 2026-11-23 |
|---|---|
| Go | 1.27.4, `go.work` → `go 1.27` |
| Модуль | `github.com/baibeicha/flecta` |
| Go-файлов / LOC | ~355 / ~88 600 (дерево активно меняется) |
| Модулей в `go.work` | 24 (root + 23 подмодуля) |
| Test-файлов / Bench-файлов / Fuzz | ~160 / 8 / **0** |
| Ядро | zero-dep: root `go.mod` без `require` |
| Статус | pre-1.0, публичных тегов нет, git-репозитория/License/CI в каталоге нет |

## 2. Модульная карта

**Ядро (root-модуль, только stdlib + `encoding/json/v2`):** `flecta` (фасад), `di`, `config`, `events`, `log`, `lifecycle`, `web` (+ `web/health`, `web/cors`, `web/ratelimit`, `web/metrics`, `web/openapi`, `web/openapi/clientgen`, `web/sse`), `db` (+ `db/migrate`, `db/drivertest`), `db/qb` (+ `db/qb/repo`), `cache`, `broker` (+ `broker/events`), `httpc`, `resilience`, `stream`, `outbox`, `inbox`, `discovery`, `internal/cli`, `cmd/flecta`.

**Подмодули (`go.work`):**

| Модуль | Импорт | Роль |
|---|---|---|
| `auth` | `.../auth` | JWT, сессии, cookie/CSRF, gates/rules, routes |
| `auth/oidc` | `.../auth/oidc` | OIDC/OAuth2 (в т.ч. GitHub, DPoP, logout, state) |
| `auth/storeredis` | `.../auth/storeredis` | Redis-сторы сессий/replay |
| `cache/cached` | `.../cache/cached` | кэширующий декоратор репозитория |
| `cache/memory` | `.../cache/memory` | in-memory кэш |
| `cache/redis` | `.../cache/redis` | Redis-кэш |
| `config/yaml`, `config/toml` | `.../config/yaml`, `.../config/toml` | кодеки конфига |
| `config/vault`, `config/consul` | `.../config/vault`, `.../config/consul` | внешние источники конфига/секретов |
| `db/sqlite`, `db/postgres`, `db/mysql`, `db/mongo` | `.../db/*` | SQL/NoSQL драйверы |
| `db/qb` | `.../db/qb` | fluent SQL-билдер (+`repo`) |
| `otel` | `.../otel` | OpenTelemetry-интеграция |
| `grpc` | `.../grpc` | gRPC-сервер/клиент, interceptors, gates |
| `broker/kafka`, `broker/nats`, `broker/rabbitmq` | `.../broker/*` | брокеры |
| `web/websocket` | `.../web/websocket` | WebSocket-хендлеры |
| `web/ratelimit/redis` | `.../web/ratelimit/redis` | распределённый rate limit |
| `examples/microservices` | — | пример (не библиотечный код) |

## 3. Инварианты (нарушение = блокер)

1. **Zero-dep core.** Root `go.mod` содержит только `module` и `go 1.27`; ни одного `require`. Ядро собирается на stdlib (+ `encoding/json/v2`). Внешние зависимости — только в подмодулях-драйверах. Проверка: `Select-String -Path $Root\go.mod -Pattern 'require'` → пусто.
2. **Workspace-консистентность.** Множество каталогов с `go.mod` == множество `use` в `go.work`. Каждый подмодуль имеет `replace github.com/baibeicha/flecta => ../..` (у `grpc` — ещё `.../auth => ../auth`); у модулей с зависимостями есть `go.sum`. Проверка — `doctor.ps1`/`release-gate.ps1`.
3. **Все модули требуют Go 1.27**; generic-методы и `encoding/json/v2` — часть контракта. Более старый тулчейн не соберёт.
4. **Регистрация через `Enable()`/`Register`.** Драйвер не патчит ядро, а регистрирует секцию конфига и реализацию. Новый драйвер добавляется по правилам `docs/modules.md` (Register → dialect → Section → Enable).
5. **Фазы сборки неизменны:** `Collect → Validate → Config → Construct → Attach → Init → Run → Close` (DESIGN §7). Ошибка до `Init` отменяет сборку; `Close` — для уже поднятых.
6. **Публичный API — контракт.** Pre-1.0 допускает breaking changes, но каждое — классифицируется и документируется (см. `06-api-docs-compat.md`).
7. **Конфиг — fail-closed.** Незнакомые ключи отвергаются strict-декодированием; секреты — `config.Secret`; плейсхолдеры `${path:default}`; дефолты безопасности не должны быть «небезопасными и молчаливыми».
8. **Никаких циклов импортов** между пакетами; `go vet ./...` и `go build ./...` чистые.
9. **Ошибки контекста/жизненного цикла** — через `context.Context`; никаких «голых» горутин без владельца; scope закрывается в middleware/раннере.
10. **`go.work` — только для разработки репозитория.** Приложению он не нужен; подмодули подключаются `replace`-ами приложения.

## 4. Ключевые команды (Windows PowerShell 5.1)

```powershell
$Root = 'D:\go\flecta'
Push-Location $Root

go version                                  # 1.27.x
go work edit -json                          # список модулей
go build ./...                              # ядро
go vet ./...
go test -count=1 ./...                      # ядро
powershell -NoProfile -ExecutionPolicy Bypass -File "$Root\scripts\test.ps1"   # vet+race по всем модулям

# точечно по модулю
Push-Location "$Root\web"; go test -count=1 ./...; Pop-Location

Pop-Location
```

Интеграционные тесты — только при заданных `FLECTA_TEST_*`: `FLECTA_TEST_POSTGRES_DSN`, `FLECTA_TEST_MYSQL_DSN`, `FLECTA_TEST_REDIS_ADDR`, `FLECTA_TEST_RABBITMQ_URL`, `FLECTA_TEST_MONGO_URI`, `FLECTA_TEST_KAFKA_BROKERS`, `FLECTA_TEST_NATS_URL`. Compose-файла в репозитории нет — сервисы поднимаются отдельно.

## 5. Известные архитектурные расхождения (на 2026-11-23)

- `docs/modules.md` §«Версионирование модулей» всё ещё говорит «20 модулей» и что `config/vault`/`web/ratelimit/redis` не входят в `go.work` — **фактически 24 модуля, и они входят**. Документ требует синхронизации (см. `06`).
- `SECURITY_AUDIT.md` содержит снимки v1.8/v1.9; дерево менялось после аудита. Перед выводами — сверять код (mtime, `go build`).
- `gosec` не делает SSA-анализ для generic-методов Go 1.27 (`function with type parameters cannot have a receiver`) — AST-правила работают; это ограничение инструмента, фиксировать в отчёте.
- Git-репозитория нет → нет истории, тегов, CI. Для «публичного» качества это P1 (см. `07`).

## 6. Чеклист архитектурного ревью

- [ ] `go.work` ↔ `go.mod` консистентны; root без зависимостей.
- [ ] Нет новых зависимостей в ядре; драйверы не тянут лишнее в core.
- [ ] Публичные API не «протекают» внутренностями (di-типы, конфиг-структуры, ошибки).
- [ ] Все goroutine имеют владельца/остановку; контексты не хранятся в структурах.
- [ ] Конфиг-секции: strict, `config.Secret`, дефолты безопасны, `validate` на критичных полях.
- [ ] Ошибки: `errors.Is/As`, без утечки внутренних текстов клиенту (web), логи redacted.
- [ ] `go vet`/`go build`/`go test -race` зелёные по затронутым модулям.
