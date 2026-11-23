# 04. Тесты, race и фаззинг flecta

Рабочая инструкция для агента: как проверять тестовый контур фреймворка, что запускать,
что считать достаточным и где ловушки. Все команды — из корня `D:\go\flecta`,
Windows PowerShell 5.1 (`pwsh` отсутствует): `powershell -NoProfile -ExecutionPolicy Bypass -File ...`.
Свежие цифры фиксируй с датой/временем — дерево активно меняется (за 20 минут
2026-11-23 число test-файлов изменилось с 142 до 148).

## 1. Инвентаризация тестового контура

| Метрика | Значение | Как получено |
|---|---:|---|
| Go-файлов всего / с тестами | 343 / 149 (16:24) | `Get-ChildItem -Recurse -Filter *.go` |
| Test-функций | 1189 | `Select-String -Pattern '^func Test\w+\('` |
| LOC тестов | ≈ 41 600 | подсчёт строк `*_test.go` |
| Benchmark-файлов / функций | 8 / 16 | `Select-String -Pattern '^func Benchmark'` |
| Fuzz-функций | **0** | `Select-String -Pattern '^func Fuzz'` |
| Example-функций | **0** | `Select-String -Pattern '^func Example'` |
| Пакетов в workspace / без тестов | 62 / 6 | `go list` по модулям |
| Модулей в `go.work` | 24 | `(go work edit -json \| ConvertFrom-Json).Use.Count` |

Пакеты без тестовых файлов (на 16:10): `cmd/flecta`, `db/drivertest`, `examples/scopes`,
`inbox`, `auth/examples/webapp`, `db/sqlite/examples/todo`. Для `db/drivertest` и
`cmd/flecta` отсутствие тестов — осознанное исключение (инструмент/контрактный хелпер),
но `examples/*` всё равно попадают в `go test ./...` как `0.0%`; в отчётах помечай это
явно, а не молча.

Матрица «модуль × тесты × покрытие × интеграции» — `assets/module-matrix.csv`
(обновляй её после каждого прогона покрытия).

## 2. Уровни тестов и что они покрывают

1. **Unit (happy path + ошибки)**: `*_test.go` в каждом пакете; style — table-tests
   (`web/server_test.go`, `config/config_test.go`).
2. **Security-регрессии**: отдельные файлы `*security_test.go` — `auth/security_test.go`,
   `config/security_test.go`, `config/vault/security_test.go`, `db/mongo/security_test.go`,
   `grpc/security_test.go`, `httpc/security_test.go`, `httpc/security_internal_test.go`,
   `internal/cli/security_test.go`, `log/security_test.go`. Это ядро политики
   «каждый security-фикс → регрессионный тест» (см. §8).
3. **Контрактные**: `db/drivertest` — `drivertest.Run(t, d)` для SQL-драйверов;
   его самого тестами не покрывают, он библиотека для драйверов.
4. **Интеграционные** (внешняя инфраструктура): см. §3; без env обязаны `skip`, не `fail`.
5. **Race/конкурентность**: `go test -race`; для детерминированных async-сценариев —
   `testing/synctest` (уже используется: `events/events_test.go`,
   `web/sse/sse_test.go`).
6. **Fuzz**: отсутствует полностью — внедрять по `assets/fuzz-targets.md`.

## 3. Интеграционные тесты: env, skip, запуск

Все интеграционные тесты в коде построены по одному шаблону: если env не задан —
`t.Skipf(...)`, сеть не трогается; если задан — тест идёт в реальный сервис.
Фактические переменные (проверено по исходникам 2026-11-23):

| Переменная | Модуль | Где инициализируется | Поведение без env |
|---|---|---|---|
| `FLECTA_TEST_POSTGRES_DSN` | `db/postgres` | `postgres_test.go:22,92` | skip |
| `FLECTA_TEST_MYSQL_DSN` | `db/mysql` | `mysql_test.go:25,109` | skip |
| `FLECTA_TEST_MONGO_URI` | `db/mongo` | `mongo_test.go:181` | skip |
| — (не требует env) | `db/sqlite`, `auth/storeredis`, `cache/memory` | sqlite — temp/in-memory; storeredis — фейковый клиент | тесты идут всегда |
| `FLECTA_TEST_REDIS_ADDR` | `cache/redis`, `web/ratelimit/redis` | `cache/redis/redis_test.go:708`, `locker_test.go:201`, `pubsub_test.go:153`, `web/ratelimit/redis/integration_test.go:20` | skip |
| `FLECTA_TEST_RABBITMQ_URL` | `broker/rabbitmq` | `integration_test.go:26` | skip |
| `FLECTA_TEST_KAFKA_BROKERS` | `broker/kafka` | `kafka_test.go:26` | **не skip**: по умолчанию поднимается in-memory `kfake`; env нужен только для внешнего кластера |
| `FLECTA_TEST_NATS_URL` | `broker/nats` | `nats_test.go:55` | **не skip**: сначала embedded `nats-server`, env — fallback на внешний |

Отдельно: `FLECTA_TEST_PORT`, `FLECTA_TEST_PASS` в `config/config_test.go:24-27,107-108` —
это НЕ интеграция, а проверка env-плейсхолдеров и `config.Secret`; их не надо
выставлять в CI-окружении.

Практические правила:

- Прогон по модулю с внешним сервисом: задай env в текущей сессии и запусти
  `go test -count=1 ./...` из каталога модуля. Для проверки «тест действительно
  скипается без env» — `go test -v -count=1 ./... 2>&1 | Select-String 'SKIP'`.
- Не поднимай инфраструктуру в этом каталоге: compose-файла в репозитории нет.
  Если нужен живой Postgres/Redis/Kafka — это отдельное решение пользователя
  (Docker на машине проверять `docker version`); в отчёте фиксируй «интеграции не
  прогонялись, env не заданы» как ограничение, а не как провал.
- Kafka/NATS покрыты in-memory (kfake/embedded) — это плюс: их unit-прогон уже ловит
  большую часть регрессий без инфраструктуры.
- `web/ratelimit/redis` не входит в `scripts/test.ps1`-матрицу исторически, но сейчас
  есть в `go.work` (см. §5) — проверяй отдельно.
- Go-тесты не должны зависеть от порядка: `go test -shuffle=on -count=1 ./...` —
  быстрый детектор скрытых зависимостей; гоняй вручную перед релизом.

## 4. Основные команды (безопасные, без изменения кода)

Полный матричный прогон из репозитория (долго, ~24 модуля × vet+race):

```powershell
# НЕ запускать в рамках быстрого analysis-прогона (может идти десятки минут)
powershell -NoProfile -ExecutionPolicy Bypass -File D:\go\flecta\scripts\test.ps1
```

Точечные прогоны (используй их при анализе):

```powershell
$Root = 'D:\go\flecta'; Set-Location $Root

# 1) быстрые unit-тесты web/auth (зелёные на 2026-11-23 16:05)
go test -count=1 ./web/... ./auth/...

# 2) race по тем же пакетам (зелёные 16:15, ~30 c)
go test -race -count=1 ./web/... ./auth/...

# 3) конкретный модуль из go.work
Push-Location db/qb; go test -count=1 ./...; Pop-Location

# 4) только интеграционные тесты (при заданных env)
$env:FLECTA_TEST_REDIS_ADDR = '127.0.0.1:6379'
Push-Location cache/redis; go test -run 'Integration|Redis' -v -count=1 ./...; Pop-Location
Remove-Item Env:\FLECTA_TEST_REDIS_ADDR

# 5) покрытие по модулю/пакету (пишет только в stdout)
go test -cover ./web/... -count=1
Push-Location config/vault; go test -cover ./... -count=1; Pop-Location

# 6) vet и компиляция без запуска
go vet ./web/... ./di/... ./events/... ./httpc/...
go test -run '^$' ./web/... ./auth/...
```

Ограничения окружения: в PowerShell 5.1 нет `pwsh`-синтаксиса; не используй
`&&`/`||` (в 5.1 их нет), только `;` и `$LASTEXITCODE`. Для циклов по модулям —
`foreach` (см. `BENCHMARKS.md`, раздел «Как воспроизвести»).

## 5. Race и synctest

- Полный race-прогон — в `scripts/test.ps1` (строки 16–17: `go test -race -count=1 ./...`
  после `go vet ./...` по каждому модулю из `go.work`). Скрипт падает списком
  `модуль (vet|test)` — используй его вывод как быстрый diff-сигнал.
- На 2026-11-23 `go test -race -count=1 ./web/... ./auth/...` зелёный (web 8.7 s,
  auth/oidc не входил в набор — гоняй его отдельно при правках OIDC).
- `testing/synctest` — основной инструмент для асинхронных тестов без `time.Sleep`:
  `events/events_test.go:243,270,276,281`, `web/sse/sse_test.go:10`. Правило: новый
  тест с таймерами/горутинами пиши на synctest, а не на `time.Sleep` + flaky-таймауты.
- Гонки в фреймворке вероятнее всего в: реестрах (`web.RegisterMiddleware`,
  `config.RegisterDecoder`, `broker.RegisterObserver`, `db.Register`), шине событий
  и in-memory драйверах. При фиксе гонки: сначала `go test -race -run <Test>` с
  воспроизведением, затем фикс, затем полный race-прогон пакета.

## 6. Покрытие: цели и гейты

Покрытие считается `go test -cover ./... -count=1` в каждом модуле `go.work`
(так снят `BENCHMARKS.md` 2026-11-23 12:58; мой контрольный прогон 16:10 дал дрейф —
см. ниже). Пакетный срез (16:10, корневой модуль): `flecta` 68.0, `broker` 78.2,
`broker/events` 91.5, `cache` 89.1, `cmd/flecta` 0.0, `config` 67.6, `db` 31.0,
`db/migrate` 50.0, `di` 75.0, `discovery` 93.5, `events` 77.7, `httpc` 85.7,
`inbox` 0.0, `internal/cli` 36.1, `lifecycle` 79.5, `log` 74.2, `resilience` 79.2,
`stream` 87.5, `web` 79.3, `web/cors` 91.3, `web/health` 76.9, `web/metrics` 89.0,
`web/openapi` 77.8, `web/openapi/clientgen` 81.1, `web/ratelimit` 83.0, `web/sse` 92.9.
Вне корневого модуля (16:10): `config/vault` 90.2, `config/consul` 93.4,
`web/ratelimit/redis` 95.1, `auth/apikey` 86.1 (16:19).

Ключевое наблюдение: **BENCHMARKS.md устарел за несколько часов** —
`internal/cli` 76.0 → 36.1 (добавлены `gen_*.go`, тестов нет), `db` 19.0 → 31.0.
Значит, покрытие нельзя брать «из документа» для гейта; гейт должен считать свежие цифры.

Предлагаемые гейты (порог — по модулю, не по «среднему по больнице»):

| Группа | Порог | Модули/пакеты |
|---|---:|---|
| Безопасность (критично) | **≥ 85%** | `auth/*`, `auth/oidc/*`, `auth/jwt`, `web`, `web/cors`, `web/ratelimit`, `web/sse`, `internal/cli` (генератор), `db/qb`, `httpc` |
| Ядро фреймворка | **≥ 70%** | `flecta`, `config`, `di`, `events`, `lifecycle`, `log`, `resilience`, `stream`, `web/health`, `web/metrics`, `web/openapi` |
| Драйверы (unit) | **≥ 70%** | `db/*`, `cache/*`, `broker/*`, `config/{yaml,toml,vault,consul}`, `auth/storeredis` |
| Осознанные исключения | документировать | `cmd/flecta`, `db/drivertest`, `examples/*`, `auth/examples/webapp`, `db/sqlite/examples/todo` |

Правила: (1) понижать порог можно только с обоснованием в отчёте и планом; (2) при
изменении пакета смотри на **диффу покрытия новых строк** (reviewd через
`go test -coverprofile` + `go tool cover -func`), а не только на абсолют; (3) не
«гоняться за цифрой»: тест без assertion (проверка «не упало») покрытие даёт, ценность — нет.

```powershell
# Снять профиль и увидеть непокрытые функции
go test -coverprofile="$env:TEMP\web.cover" -count=1 ./web
go tool cover -func="$env:TEMP\web.cover" | Select-String '0.0%'
```

## 7. Fuzz: политика и порядок внедрения

Сейчас целей 0. Политика:

1. Внедрять цели из `assets/fuzz-targets.md` волнами: P1 (парсеры) → P1 (auth) → P2.
2. Файл — в пакете, где живёт парсер (`package <pkg>` для приватных функций).
3. Seed corpus — `testdata/fuzz/<Target>`, 3–5 входов, в git.
4. Smoke в PR: `go test -run '^$' -fuzz=<Target> -fuzztime=10s <pkg>`; в CI — каждая
   P1-цель 10–30 с, суммарно ≤ 5 мин; nightly — 30–60 мин.
5. Падение fuzz = блокер: вход сохраняется как regression seed, добавляется обычный
   тест `Test<...>_FuzzRegression`, фикс — отдельным изменением (см. §8).
6. Fuzz-цели не должны ходить в сеть/спать/зависеть от `time.Now` (инъекция clock).

## 8. Правило «каждый security-фикс → регрессионный тест»

Без теста фикс не считается сделанным (см. `SKILL.md` §2.3). Формат:

1. Тест живёт в пакете контроля: web — `web/server_test.go`/`web/*security_test.go`;
   auth — `auth/security_test.go`/`auth/<sub>/security_test.go`; config — `config/security_test.go`;
   httpc — `httpc/security_test.go`; cli — `internal/cli/security_test.go`.
2. Тест на **публичном API** (misuse-сценарий), а не только на приватной функции;
   имя: `Test<Control><Misuse>Rejected` (пример стиля: `TestGeneratedConfigIsPrivate`
   в `internal/cli/security_test.go:15`).
3. Тест должен падать на старом коде. Проверка: откати патч локально (или
   `git stash` после `git init`) → тест красный → верни патч → зелёный.
4. Для парсеров дополнительно добавь fuzz-seed (§7) — «фикс + регрессия + seed».
5. Ссылка на тест — в строке находки (`FINDINGS.csv`: колонка Regression test).

## 9. Флейки и стабильность

- Никаких `time.Sleep` в новых тестах: `testing/synctest` или ручные каналы.
- Временные файлы — `t.TempDir()`; не писать в каталог репозитория.
- Сетевые тесты — `httptest.NewServer` (закрывать через `t.Cleanup`), не реальные порты.
- Windows-специфика: пути с `\`, права `0o600` не сохраняются на NTFS — тесты прав
  проверяют объявленные `perm` и пропускают `os.Stat` на Windows (см.
  `internal/cli/security_test.go:40`).
- Флейк-тест не «перезапускай»: найди причину (обычно гонка/время/порядок) и исправь.
- `-count=3` для suspected-флейков; `-shuffle=on` для порядка.

## 10. Definition of Done тестового контура

- [ ] `go vet` по всем модулям зелёный; `gofmt -l .` пуст (на 16:15 — пуст).
- [ ] `go test -count=1 ./...` зелёный по каждому модулю `go.work`.
- [ ] `go test -race -count=1 ./...` зелёный по всем модулям (полный — перед релизом;
  быстрый срез web/auth — на каждый PR).
- [ ] Интеграционные тесты: без env — `skip`, с env — зелёные; в отчёте указано,
  какие env были заданы.
- [ ] Покрытие: группы §6 не ниже порогов; `0.0%`-пакеты перечислены как исключения.
- [ ] Fuzz: P1-цели добавлены, smoke зелёный, падений нет; найденные входы — в seed corpus.
- [ ] Каждый свежий security-фикс имеет регрессионный тест (проверь по `FINDINGS.csv`/диффу).
- [ ] Результаты прогона зафиксированы с датой/временем и точной командой.

## 11. Чек-лист агента «проверить тестовое качество» (10 шагов)

1. `go version`, `go work edit -json | ConvertFrom-Json` — зафиксируй 24 модуля.
2. Посчитай test-файлы/функции/fuzz/example (§1) — сравни с прошлым отчётом, отметь дрейф.
3. `gofmt -l .` и `go vet` по затронутым модулям.
4. `go test -count=1 ./web/... ./auth/...` — быстрый smoke.
5. `go test -race -count=1` по критичным пакетам.
6. `go test -cover` по модулю из задачи; сравни с порогом §6 и с `BENCHMARKS.md`
   (если цифры расходятся — доверяй свежему прогону, документ пометь как stale).
7. Проверь, что интеграционные тесты без env именно `skip` (`-v` + `Select-String SKIP`).
8. Найди свежие security-фиксы (mtime/дифф) и их regression-тесты; нет теста — P1-находка.
9. Проверь fuzz-цели: 0 → зафиксируй пробел и предложи волну §7.
10. Запиши выводы в `.research/flecta-quality-analysis.md` с командами и timestamp.

## 12. Шаблоны тестов (копируй и адаптируй)

### 12.1 Security-регрессия на публичном API

```go
// web/reject_invalid_test.go
package web_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/baibeicha/flecta/web"
)

// TestTrustedHostsRejectsSpoofedHost — регрессия на находку <ID>:
// Host: evil.example.com не должен проходить при allowlist.
func TestTrustedHostsRejectsSpoofedHost(t *testing.T) {
	h := web.TrustedHosts([]string{"api.example.com"})(
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))

	cases := []struct {
		name   string
		host   string
		status int
	}{
		{"allowed", "api.example.com", http.StatusOK},
		{"allowed with port", "api.example.com:8443", http.StatusOK},
		{"spoofed", "evil.example.com", http.StatusBadRequest},
		{"subdomain wildcard trap", "x.api.example.com", http.StatusBadRequest},
		{"empty host", "", http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.Host = tc.host
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.status {
				t.Fatalf("Host %q: status = %d, want %d", tc.host, w.Code, tc.status)
			}
		})
	}
}
```

Проверка, что тест «красный на старом коде»: откати фикс (`git stash` после `git init`)
→ `go test -run TestTrustedHostsRejectsSpoofedHost ./web` должен упасть.

### 12.2 Интеграционный тест с обязательным skip

```go
// db/postgres/integration_extra_test.go
package postgres_test

import (
	"context"
	"os"
	"testing"
)

const extraDSNEnv = "FLECTA_TEST_POSTGRES_DSN" // тот же env, что в postgres_test.go:22

func openExtraDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv(extraDSNEnv)
	if dsn == "" {
		t.Skipf("%s is not set: skipping PostgreSQL integration test", extraDSNEnv)
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() }) // всегда закрывай за собой
	if err := db.PingContext(context.Background()); err != nil {
		t.Skipf("PostgreSQL is unreachable: %v", err) // env есть, но сервер недоступен
	}
	return db
}
```

Правила: (1) `t.Skip` — единственный разрешённый способ «не запускать»; никаких
`t.Fatal` на отсутствие env; (2) каждый ресурс закрывается через `t.Cleanup`;
(3) уникальные имена таблиц/ключей — по `t.Name()`; (4) тест не должен оставлять
данные в общей БД (drop в Cleanup / транзакция с rollback).

### 12.3 Детерминированный async-тест (synctest)

```go
// events/events_deterministic_test.go
package events_test

import (
	"testing"
	"testing/synctest"
	"time"
)

func TestPublishAsyncCompletes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// ... настроить шину и подписку ...
		// time.Sleep внутри synctest виртуальный: тест не ждёт реальные секунды
		time.Sleep(5 * time.Second)
		synctest.Wait() // дождаться, пока все горутины «уснут»
		// ... assert на доставку события ...
	})
}
```

Не смешивай synctest с реальным HTTP/сетью (там виртуальное время не помогает);
для таймеров ratelimit/DPoP/OIDC-state инжектируй clock (`WithClock`) и используй
synctest только для горутин.

### 12.4 Table-test с подтестами

```go
func TestBindScalarTypes(t *testing.T) {
	cases := []struct{ name, raw string; want int; wantErr bool }{
		{"int", "42", 42, false},
		{"plus", "+7", 7, false},
		{"overflow", "99999999999999999999", 0, true},
		{"empty", "", 0, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// ... вызвать bind/setScalar на tc.raw ...
			// got, err := ...
			// if (err != nil) != tc.wantErr { ... }
			// if got != tc.want { ... }
		})
	}
}
```

## 13. Приложение A: карта тестовых файлов по модулям (16:24)

| Модуль | test-файлов | Ключевые файлы (навигация) |
|---|---:|---|
| `.` (root) | ~95 | `web/{server,router,bind,upload}_test.go`, `web/openapi/*_test.go`, `web/metrics/metrics_test.go`, `config/config_test.go`, `db/db_test.go`, `di/*_test.go`, `httpc/*_test.go`, `internal/cli/*_test.go` |
| `./auth` | 19 | `auth/security_test.go`, `auth/jwt/jwt_test.go`, `auth/apikey/apikey_test.go`, `auth/password/password_test.go` |
| `./auth/oidc` | 12 | `oidc/*_test.go`, `client/*_test.go`, `dpop/*_test.go`, `github/*_test.go` |
| `./auth/storeredis` | 2 | `store_test.go`, `replay_test.go` |
| `./cache/cached`, `./cache/memory`, `./cache/redis` | 1 / 3 / 5 | `cached_test.go`; `memory_test.go`, `bench_test.go`; `redis_test.go`, `locker_test.go`, `pubsub_test.go` |
| `./config/yaml`, `./config/toml`, `./config/vault`, `./config/consul` | 1 / 1 / 7 / 5 | декодеры; `security_test.go` у vault |
| `./db/{mongo,mysql,postgres}` | 2 / 2 / 2 | `*_test.go` + интеграционные блоки в них |
| `./db/qb`, `./db/sqlite` | 2 / 10 | `builder_test.go`, `identifier_test.go`, `repo/*_test.go`; `sqlite_test.go` + `drivertest` |
| `./otel`, `./grpc` | 5 / 4 | `otel_test.go`, `observer_test.go`; `server_test.go`, `security_test.go` |
| `./broker/{kafka,nats,rabbitmq}` | 4 / 3 / 3 | `kafka_test.go` (kfake), `nats_test.go` (embedded), `integration_test.go` (env) |
| `./web/websocket` | 1 | `websocket_test.go` |
| `./web/ratelimit/redis` | 4 | `integration_test.go` (env), `redis_test.go` |
| `./examples/microservices` | 1 | smoke демо-приложения |

Цифры «~» — потому что дерево меняется; перед релизом пересчитай `Select-String`
и обнови `assets/module-matrix.csv`.

## 14. Приложение B: быстрый триаж «что запускать, если времени 5 минут»

```powershell
Set-Location 'D:\go\flecta'
gofmt -l .                                  # 1) форматирование (пусто = ок)
go vet ./web/... ./auth/...                 # 2) vet критичных путей
go test -count=1 ./web/... ./auth/...       # 3) unit smoke (~5 c)
go test -run '^$' -bench 'Match|RouterStatic' -benchmem ./web   # 4) аллокации горячего пути
```

Если хоть один шаг красный — не начинай новый анализ/оптимизацию: сначала выясни,
это регрессия фреймворка или незавершённая чужая правка (проверь mtime и `git status`,
если git появился).
