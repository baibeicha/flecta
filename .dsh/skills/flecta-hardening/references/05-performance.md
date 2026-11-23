# 05. Производительность: методика, baseline, бюджеты

Рабочая инструкция для агента: как измерять фреймворк-библиотеку, какие цифры уже есть,
какие бюджеты зафиксировать и как не сломать публичный API ради наносекунд.
Все команды — из корня `D:\go\flecta`, Windows PowerShell 5.1.

## 1. Железные правила

1. **Сначала измерение, потом правка.** Нет baseline — нет оптимизации.
2. **Одна гипотеза = одна правка = одно доказательство** (`benchstat`, p<0.05, Δ≥3–5%).
3. **allocs/op важнее ns/op для библиотеки**: аллокации бьют по GC у потребителя;
   рост allocs/op — регрессия даже при «быстрее на 2%».
4. Никаких изменений публичных сигнатур ради микрооптимизации; приватные пути — можно.
5. Бенчмарк не должен включать сеть/docker/БД: только `httptest`, in-memory драйверы,
   фиксированный clock.
6. Сравнивать только в одинаковых условиях: один раннер, одна версия Go, один
   `GOMAXPROCS`, машина не занята чужими задачами.
7. Не отключать GC/менять `GOGC` «для красоты цифр».

## 2. Окружение baseline (для воспроизводимости)

| Параметр | Значение |
|---|---|
| ОС | Microsoft Windows 11 Pro 10.0.22631, amd64 |
| Go | go1.27.4 windows/amd64 |
| CPU | AMD Ryzen 7 7840HS w/ Radeon 780M, 16 логических CPU (`-16` суффикс) |
| Методика `BENCHMARKS.md` | `go test -run '^$' -bench . -benchmem -count=3`, в таблице — медиана |
| Даты | `BENCHMARKS.md` — 2026-11-23 12:52–12:58; мой контрольный прогон — 2026-11-23 16:07 |

Важно: на машине параллельно работали другие процессы/агенты. В `BENCHMARKS.md`
прямо зафиксирован разброс (`BenchmarkTypedGet` 70.9–78.5 µs, `DIBuild20`
24.7–31.7 µs). Мой прогон (`-count=1`) при параллельной нагрузке показал ещё больший
дрейф — см. §4. Вывод: одиночный `-count=1` годится только для «порядка величины»,
для решения — `-count=10` + `benchstat`.

## 3. Что уже есть: 8 файлов, 16 функций

| Файл | Функции | Статус в `BENCHMARKS.md` |
|---|---|---|
| `web/router_bench_test.go` | `BenchmarkRouterStatic/Param`, `BenchmarkMatchStatic/Param/CatchAll` | есть |
| `di/bench_test.go` | `BenchmarkDIBuild20Components`, `BenchmarkDIResolve` | есть |
| `events/bench_test.go` | `BenchmarkPublishSync10Subscribers` | есть |
| `broker/bench_test.go` | `BenchmarkMemoryPublishHandler` | есть |
| `httpc/bench_test.go` | `BenchmarkTypedGet` | есть |
| `cache/memory/bench_test.go` | `BenchmarkMemoryGet/Set` | есть |
| `stream/stream_test.go` | `BenchmarkFilterMapStream/Loop` | есть |
| `db/sqlite/sqlite_test.go` | `BenchmarkQueryAuto/CustomMapper` | **НЕТ в таблице** — пробел документации |

Пробелы покрытия бенчмарками (важнее, чем сами цифры):

| Область | Есть? | Что мерить |
|---|---|---|
| router match + ServeHTTP | да | статика/параметр/catch-all; 404/405; backtracking |
| middleware chain | **нет** | пустая цепочка, `Recover`+`RequestID`+`AccessLog`, порядок |
| security headers / trusted hosts | **нет** | `SecurityHeaders`, `TrustedHosts` allow/deny |
| gates | **нет** | `HasRole`/`HasScope` allow/deny, `auth.From` |
| bind / dispatch | **нет** | JSON-биндинг малой структуры, path/query/header, writeJSON, ошибки |
| context helpers | **нет** | `WithRequest`/`ClientIP`/`RequestIDFrom` |
| CORS | **нет** | preflight, simple-запрос, wildcard-origin |
| ratelimit | **нет** | allow/deny при фиксированном clock, `Retry-After` |
| metrics | **нет** | `Inc`/`Observe` с метками, `Render`/`/metrics` |
| health | **нет** | `/healthz`, `/readyz` с N проверками |
| SSE | **нет** | кадр `Send`/`SendJSON` в `httptest.ResponseRecorder` |
| JWT / OIDC / DPoP | **нет** | HS/RS/ES sign+verify, claims parse, DPoP verify (без сети) |
| qb | **нет** | `Select...Build("postgres")` c условиями |
| cache/cached, cache/redis | **нет** | `cached.Get` hit/miss (memory), Redis — только интеграционно |
| config | **нет** | загрузка дерева + разрешение `${VAR:default}` |
| log redaction | **нет** | `redactAttr`/`redactHandler.Handle` |
| openapi / clientgen | **нет** | `Generate` + `Marshal`/`MarshalYAML` |

## 4. Baseline-таблица (из `BENCHMARKS.md`, медиана 3 прогонов, 12:58)

Источник: `D:\go\flecta\BENCHMARKS.md`. Формат: ns/op · B/op · allocs/op.

| Бенчмарк | Пакет | ns/op | B/op | allocs/op |
|---|---|---:|---:|---:|
| `BenchmarkRouterStatic` | web | 2684 | 1081 | 18 |
| `BenchmarkRouterParam` | web | 2092 | 1081 | 18 |
| `BenchmarkMatchStatic` | web | 27.47 | 0 | 0 |
| `BenchmarkMatchParam` | web | 32.59 | 0 | 0 |
| `BenchmarkMatchCatchAll` | web | 81.17 | 16 | 1 |
| `BenchmarkDIBuild20Components` | di | 25352 | 20368 | 204 |
| `BenchmarkDIResolve` | di | 88.29 | 8 | 1 |
| `BenchmarkPublishSync10Subscribers` | events | 840.8 | 616 | 26 |
| `BenchmarkMemoryGet` | cache/memory | 106.7 | 256 | 1 |
| `BenchmarkMemorySet` | cache/memory | 119.8 | 256 | 1 |
| `BenchmarkMemoryPublishHandler` | broker | 1401 | 112 | 1 |
| `BenchmarkTypedGet` | httpc | 74724 | 9321 | 105 |
| `BenchmarkFilterMapStream` | stream | 9634 | 8344 | 15 |
| `BenchmarkFilterMapLoop` | stream | 622.1 | 0 | 0 |
| `BenchmarkQueryAuto/CustomMapper` | db/sqlite | не сняты | — | — |

### Мой контрольный прогон (2026-11-23 16:07, `-count=1`)

Команда: `go test -run '^$' -bench . -benchmem -count=1 ./web ./di ./events`
(параллельно на машине работали другие агенты — условия не «тихие»).

| Бенчмарк | мой ns/op | Δ к медиане | B/op | allocs/op |
|---|---:|---:|---:|---:|
| `RouterStatic` | 2538 | −5.4% | 1081 | 18 |
| `RouterParam` | 2681 | +28.2% | 1081 | 18 |
| `MatchStatic` | 45.38 | +65.2% | 0 | 0 |
| `MatchParam` | 52.26 | +60.4% | 0 | 0 |
| `MatchCatchAll` | 107.1 | +32.0% | 16 | 1 |
| `DIBuild20Components` | 37331 | +47.3% | 20368 | 204 |
| `DIResolve` | 139.2 | +57.7% | 8 | 1 |
| `PublishSync10Subscribers` | 1406 | +67.2% | 616 | 26 |

Вывод: аллокации стабильны (совпали до байта — это хороший инвариант гейта),
а ns/op «плывут» на десятки процентов от нагрузки. **Нельзя строить гейт на
`-count=1`**; перед сравнением убедись, что машина не занята (закрой свои фоновые
`go test`/бенчмарки).

## 5. Бюджеты (зафиксировать как контракт производительности)

Правило: базовый бюджет = текущая медиана; «регрессия» = `ns/op` хуже бюджета
более чем на 5–10% (p<0.05), `allocs/op` — **строго не больше** базового,
`B/op` — не больше базового (допуск ±1–2% на шум не даётся: B/op детерминирован).

| Бенчмарк | ns/op ≤ | B/op ≤ | allocs/op ≤ | Комментарий |
|---|---:|---:|---:|---|
| `RouterStatic` | 3000 | 1081 | 18 | горячий путь HTTP |
| `RouterParam` | 2400 | 1081 | 18 | |
| `MatchStatic` | 30 | 0 | 0 | матчинг не должен аллоцировать |
| `MatchParam` | 35 | 0 | 0 | |
| `MatchCatchAll` | 85 | 16 | 1 | 1 allocс на params/catch-all — цель на будущее: 0 |
| `DIBuild20Components` | 26000 | 20368 | 204 | сборка — не hot path, но 204 allocs на 20 компонентов = 10/компонент |
| `DIResolve` | 95 | 8 | 1 | map-lookup + приведение |
| `PublishSync10Subscribers` | 850 | 616 | 26 | 26 allocs на 10 подписчиков — кандидат на профиль |
| `MemoryGet` / `MemorySet` | 120 | 256 | 1 | копия значения 256 Б — ожидаемо |
| `MemoryPublishHandler` | 1450 | 112 | 1 | |
| `TypedGet` | 80000 | 9400 | 105 | доминирует `httptest`-сервер; для клиента мерить отдельно `prepare`+decode |
| `FilterMapStream` | 10000 | 8344 | 15 | vs loop 0 allocs — цена ленивой цепочки |
| `FilterMapLoop` | 650 | 0 | 0 | baseline без stream |

Для **новых** бенчмарков: сначала сними baseline `-count=10`, затем внеси цифры сюда
и в `BENCHMARKS.md`; бюджет = baseline, допуск на регрессию 5–10%. Для security/
middleware-бенчмарков сначала важна не абсолютная скорость, а стабильность
аллокаций (например, `SecurityHeaders`/`TrustedHosts` не должны аллоцировать на запрос
сверх 1–2).

## 6. Методика измерения

```powershell
$Root = 'D:\go\flecta'; Set-Location $Root

# 1) одиночный модуль, 10 прогонов, всё в файл
go test -run '^$' -bench . -benchmem -count=10 ./web > "$env:TEMP\bench-web-old.txt" 2>&1

# 2) после правки — новый прогон и сравнение
go test -run '^$' -bench . -benchmem -count=10 ./web > "$env:TEMP\bench-web-new.txt" 2>&1
benchstat "$env:TEMP\bench-web-old.txt" "$env:TEMP\bench-web-new.txt"

# 3) отдельный бенчмарк с профилями
go test -run '^$' -bench 'BenchmarkRouterStatic$' -benchmem -count=5 `
  -cpuprofile "$env:TEMP\cpu.out" -memprofile "$env:TEMP\mem.out" ./web
go tool pprof -top -nodecount=25 "$env:TEMP\cpu.out"
go tool pprof -top -alloc_space "$env:TEMP\mem.out"

# 4) все модули с бенчмарками (как в BENCHMARKS.md)
go test -run '^$' -bench . -benchmem -count=3 ./di/ ./events/ ./broker/ ./httpc/ ./stream/ ./web/
Push-Location cache/memory; go test -run '^$' -bench . -benchmem -count=3 ./...; Pop-Location
Push-Location db/sqlite;  go test -run '^$' -bench . -benchmem -count=3 ./...; Pop-Location
```

Требования к корректности бенчмарка:

- `b.ReportAllocs()` в каждом новом бенчмарке; `b.SetBytes` — где есть размер.
- Результат пишется в sink (`_ = v` / глобальная переменная), чтобы компилятор не выкинул работу.
- Setup — до `b.ResetTimer()`; дорогой setup (сборка контейнера DI, регистрация роутов) —
  вне цикла; для вариантов — `b.Run(...)` (sub-benchmarks, одинаковые имена для benchstat).
- Не мерить то, что меняется от прогона к прогону (DNS, реальные порты, `time.Now` в
  проверяемом пути); для ratelimit/DPoP — фиксированный clock.
- `benchstat`: порог значимости p<0.05, Δ ≥ 3–5%; при 2–3% — считай шумом, не хвастайся.
- Артефакты клади в `D:\go\flecta\.research\perf\<YYYY-MM-DD-HHmm>\` (raw + `REPORT.md`).

## 7. Профилирование: где искать горячие точки

1. **Router (1081 B / 18 allocs на ServeHTTP)** — главный кандидат: посмотри
   `-alloc_space`, найди, что аллоцируется (Params, контекст, JSON-энкодер, заголовки).
   Матчинг уже 0 allocs — значит, аллокации в dispatch/response, а не в trie.
2. **events Publish (26 allocs / 10 подписчиков)** — слайсы подписчиков, middleware.
3. **DI Build (204 allocs / 20 компонентов)** — `reflect.Call`, ключи, слайсы;
   сборка не hot path, но 10 allocs/компонент — цель на уменьшение без смены API.
4. **httpc TypedGet** — отдели клиентскую часть от `httptest` (в бенчмарке доминирует
   локальный сервер и TCP): измеряй decode/prepare отдельными бенчмарками.
5. **bind** — рефлексия: перед оптимизацией проверь, что он вызывается не в каждом
   запросе на горячем пути; бюджет — «не хуже, чем JSON decode + N полей».

Инструменты: `go tool pprof` (CPU/allocs/block/mutex), `go build -gcflags='-m=2'`
(escape analysis — что уехало в heap), `-benchmem` (B/op), `GODEBUG=gctrace=1` только
для диагностики. Не устанавливай ничего без согласия: `golang.org/x/perf/cmd/benchstat`
ставится через `scripts\install-tools.ps1` (по политике скила).

## 8. Оптимизация без breaking changes

- Сначала приватные хелперы и prealloc: `make([]T, 0, n)` в горячих циклах,
  `strings.Builder` вместо `+`, `strconv` вместо `fmt.Sprintf`.
- Не менять экспортируемые сигнатуры/структуры только ради скорости; если меняешь
  поля конфигурации/дефолты — это behavior change (см. `06-api-docs-compat.md`).
- `sync.Pool` — только по профилю и только для объектов с дорогим созданием;
  обязательный тест на корректность после `Get/Put` (обнуление полей).
- Убирай интерфейсный бокс в hot path (`any`/`error` аллокации), но не ценой читаемости.
- Рефлексию (DI, bind, openapi) не тащи в hot path: результат рефлексии кешируй в
  момент регистрации (сейчас так и сделано: `compileHandler`, `validateInputType`).
- Каждая оптимизация: до/после `benchstat`, тесты зелёные, race чистый, публичный API
  не изменён; откат (`revert`) при отсутствии значимого Δ.
- Изменения, влияющие на потребителя (новые аллокации в middleware по умолчанию) —
  запрещены без обоснования: фреймворк встраивается в чужие приложения.

## 9. PGO: почему не применим к фреймворку как гейт

- PGO в Go включается файлом `default.pgo` **в каталоге main-пакета**: компилятор
  применяет профиль к бинарнику, который собирает потребитель. У библиотеки `main`
  нет, поэтому `default.pgo` в корне/подмодуле flecta ни на что не влияет.
- Профиль должен отражать реальную нагрузку конкретного приложения; универсальный
  профиль фреймворка даст выигрыш непредсказуемо и может ухудшить другие сценарии.
- `go test -bench` с PGO сравнивает не то, что получает потребитель (бенчмарк-бинарь
  собирается из тестового main, а не из app). Делать PGO-гейт для библиотеки —
  методологически неверно.
- Правильная коммуникация: в README/DESIGN описать, что потребитель может собрать
  `default.pgo` из профиля своего сервиса (`go tool pprof -proto`), а фреймворк
  гарантирует лишь отсутствие регрессий на стандартных бенчмарках. Демо-PGO на
  `examples/microservices` допустимо как документация, но не как релизный гейт.

## 10. Память и GC

- Для библиотеки первичен `B/op`/`allocs/op`, а не «скорость в вакууме»: чужие
  приложения платят за каждую аллокацию в hot path.
- Не менять `GOGC`/`GOMEMLIMIT` в коде фреймворка (это решение приложения); не
  добавлять ballast.
- Проверяй escape analysis для горячих функций: временные структуры не должны
  «уезжать» в heap; closure-аллокации в middleware разбирай отдельно.
- Кеш/пулы — только с метрикой попаданий и тестом инвалидации (иначе это утечка
  памяти/логические баги, а не оптимизация).

## 11. CI-гейт производительности

1. Job `bench` (см. `assets/ci-workflow.yml`) запускается на том же раннере, что и
   baseline; `-count=10`, `-benchmem`.
2. Сравнение `benchstat baseline.txt new.txt`; fail, если:
   `allocs/op` вырос, `B/op` вырос, `ns/op` регрессировал > 5% при p<0.05.
3. Один повторный прогон при подозрении на шум; в отчёт — оба сравнения.
4. Результаты и `benchstat`-вывод — в артефактах CI; baseline хранится в репозитории
   (`BENCHMARKS.md` + raw-файлы в `.research/perf/`), обновляется осознанно.
5. Fuzz/bench/race не запускать одновременно на одном раннере (шум + CPU contention).
6. Отдельно — smoke-гейт на аллокации: `go test -run '^$' -bench 'Match' -benchmem`
   дешёвый (секунды) и ловит самые грубые регрессии в CI на каждый PR.

## 12. Антипаттерны

- «Оптимизировал» без профиля: правка по интуиции, замер `-count=1`, вывод «стало быстрее».
- Микрооптимизация middleware/JSON ценой изменения публичного поведения.
- `sync.Pool` ради красивых allocs/op без доказанного бенефита и без race-тестов.
- Кешировать результат матчинга/биндинга между запросами без инвалидации по роутам.
- Сравнивать бенчмарки на загруженной машине/разных Go-версиях/разных `GOMAXPROCS`.
- Гнаться за ns/op, игнорируя рост B/op и ухудшение читаемости.
- Копировать «лучшие практики» из микросервис-кода (пулы, PGO) во фреймворк без
  доказательств — бремя ложится на потребителя.
- Добавлять бенчмарк, который меряет `httptest`-сервер, и делать вывод о клиенте.

## 13. Definition of Done (perf)

- [ ] Baseline снят и зафиксирован (дата/команда/окружение) в `BENCHMARKS.md` и `.research/perf/`.
- [ ] Бенчмарки есть для всех hot-path областей из §3 (роутер, middleware, bind/dispatch, gates,
      cors, ratelimit, metrics, JWT/OIDC/DPoP, qb, cache).
- [ ] Новые бенчмарки с `b.ReportAllocs()`; `db/sqlite`-бенчмарки внесены в документ.
- [ ] Бюджеты §5 зафиксированы как числа; CI падает на регрессии allocs/B/op и >5% ns/op.
- [ ] Каждая оптимизация доказана `benchstat` (p<0.05, Δ≥3–5%), тесты/race зелёные,
      публичный API не изменён (или change классифицирован по `06`).
- [ ] Профили (`pprof`) сохранены для найденных hotspot; повторный профиль подтвердил,
      что hotspot ушёл, а не «переехал».
- [ ] В README/DESIGN указано, что PGO — ответственность потребителя; PGO не в CI-гейте.

## 14. Шаблоны бенчмарков (копируй и адаптируй)

### 14.1 Middleware-цепочка (сейчас не покрыта)

```go
// web/middleware_bench_test.go
package web

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
)

func BenchmarkMiddlewareChain(b *testing.B) {
	// setup вне таймера: регистрация/подготовка не должна попасть в замер
	h := SecurityHeaders()(RequestID()(AccessLog(slog.New(slog.DiscardHandler))(
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}))))
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	w := httptest.NewRecorder()

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		h.ServeHTTP(w, req)
	}
}
```

Бюджет: цепочка не должна аллоцировать больше, чем без middleware (сейчас
`RouterStatic` = 18 allocs/op; middleware не должен добавлять аллокации на запрос,
кроме `AccessLog` при включённых атрибутах). Если добавились — ищи `context.WithValue`,
клонирование заголовков, `fmt.Sprintf`.

### 14.2 Gates allow/deny

```go
func BenchmarkGateHasRole(b *testing.B) {
	next := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	h := HasRole("admin")(next)
	req := httptest.NewRequest(http.MethodGet, "/admin", nil)
	req = req.WithContext(WithPrincipal(req.Context(), Principal{Authorities: []string{"role:admin"}}))
	w := httptest.NewRecorder()

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		h.ServeHTTP(w, req)
	}
}
```

Два бенчмарка: allow (`HasRole` проходит) и deny (`HasRole("root")` отдаёт 403) —
deny-путь не должен быть дороже; обе ветки без аллокаций.

### 14.3 Bind/dispatch (рефлексия + JSON)

```go
func BenchmarkBindJSONSmallStruct(b *testing.B) {
	type in struct {
		Name  string `json:"name" validate:"required,min=1"`
		Email string `json:"email" validate:"required,email"`
		Age   int    `json:"age" validate:"gte=0"`
	}
	body := []byte(`{"name":"Ann","email":"ann@example.com","age":30}`)
	b.ReportAllocs()
	b.SetBytes(int64(len(body)))
	for i := 0; i < b.N; i++ {
		req := httptest.NewRequest(http.MethodPost, "/users", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		var dst in
		if err := bindBody(req, reflect.ValueOf(&dst).Elem()); err != nil {
			b.Fatal(err)
		}
	}
}
```

Бюджет: сравнить с «чистым» `json.Unmarshal` той же структуры; разница — цена
рефлексии bind/validate. Цель — не более +30–50% и стабильные allocs.

### 14.4 Sub-benchmarks (одинаковые имена для benchstat)

```go
func BenchmarkCORSPreflight(b *testing.B) {
	for _, fm := range []string{"allowed", "denied"} {
		b.Run(fm, func(b *testing.B) {
			// ... подготовить CORS-обёртку и OPTIONS-запрос ...
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				// h.ServeHTTP(w, req)
			}
		})
	}
}
```

Имена `BenchmarkX/allowed` — benchstat сравнивает соответствие по именам; не
переименовывай без необходимости (потеря исторического сравнения).

### 14.5 HTTP-клиент без внешнего сервера

`BenchmarkTypedGet` включает `httptest.Server` (TCP/loopback доминирует: 74 µs).
Чтобы мерить клиент (prepare/decode/retry), нужен второй бенчмарк с подменённым
`http.RoundTripper` (fake) и заранее закодированным ответом:

```go
func BenchmarkTypedGetDecodeOnly(b *testing.B) {
	body := []byte(`{"id":1,"name":"ann"}`)
	rt := roundTripperFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(bytes.NewReader(body))}, nil
	})
	// ... client с rt, httptest.NewRecorder не нужен ...
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		// c.Get(ctx, "/users/1", &out)
	}
}
```

## 15. Формат отчёта об оптимизации (`.research/perf/<ts>/REPORT.md`)

```markdown
# Bench <ts> — <что меняли>

## Измерение
- Окружение: Windows 11 22631, Ryzen 7 7840HS, 16 CPU, go1.27.4 amd64
- Команда: go test -run '^$' -bench 'BenchmarkX' -benchmem -count=10 ./pkg
- Raw: old.txt / new.txt (лежат рядом)

## Результат benchstat
| benchmark | old ns/op | new ns/op | Δ | old allocs | new allocs | p |
|---|---:|---:|---:|---:|---:|---:|

## Профиль
- cpu.out: hotspot до — <функция>; после — <функция>
- mem.out: -alloc_space до/после

## Вывод
- Δ значимо (p<0.05, ≥3–5%)? да/нет
- Публичный API/поведение изменены? да/нет (если да — ссылка на 06)
- Тесты/race зелёные? да/нет
- Решение: merge / revert (причина)
```

Правила: без таблицы benchstat и p-value отчёт не принимается; «стало быстрее» на
`-count=1` — не доказательство; профиль до/после обязателен, если заявлен hot path.

## 16. Приложение: что смотреть в профиле по областям

| Область | Ожидаемые hot spots | Куда смотреть |
|---|---|---|
| Router ServeHTTP | dispatch, writeJSON, context, Params | `-alloc_space`, escape analysis `-gcflags='-m'` |
| Middleware | closures, `context.WithValue`, header clone | `-cpuprofile`, alloc profile |
| Bind | reflect, json decode, validate | сравнить с чистым `json.Unmarshal` |
| DI Build | reflect.Call, map, слайсы зависимостей | alloc profile; не hot path — цель «linear» |
| Events Publish | слайсы подписчиков, sort, middleware | cpu + alloc |
| httpc | json decode, retry policy, RoundTripper | fake RoundTripper для чистого замера |
| qb Build | strings.Builder, squirrel, sort | cpu profile |
| JWT/OIDC/DPoP | base64, ECDSA/RSA verify, crypto | криптография доминирует — кешируй парсинг ключей, не verify |
| cache/memory | LRU mutex, копирование значения | benchmarks Get/Set, contention при RWMutex |

## 17. Приложение: антипаттерн «бюджет без собственника»

Бюджет из §5 работает, только если: (1) он записан в репозитории (файл/CI), (2) CI
падает при нарушении, (3) есть владелец, который обновляет baseline осознанно.
Иначе через неделю таблица устареет так же, как `BENCHMARKS.md` (покрытие
`internal/cli` 76 → 36 за несколько часов). При изменении baseline — строка в
CHANGELOG/PR: «baseline обновлён, причина: новая функциональность X».
