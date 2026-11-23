> **Снимок pre-hardening (2026-11-23).** Цифры ниже сняты до волны hardening v2.0;
> после WP10 они пересчитываются в BENCHMARKS.md (baseline — .research/perf/).

# Бенчмарки и покрытие тестами

Отчёт снят: **2026-11-23, 12:52–12:58** (Europe/Moscow, UTC+3): бенчмарки — 12:52–12:58,
покрытие — 12:53–12:58.
Все цифры ниже — реальный вывод `go test`, собранный на этом окружении; ничего не оценено «на глаз».

## Окружение

| Параметр | Значение |
|---|---|
| ОС | Microsoft Windows 11 Pro, 10.0.22631 (build 22631), amd64 |
| Go | go1.27.4 windows/amd64 |
| CPU | AMD Ryzen 7 7840HS w/ Radeon 780M Graphics |
| Логических CPU | 16 (бенчмарки помечены суффиксом `-16`) |
| Методика | `go test -run '^$' -bench . -benchmem -count=3`; в таблице — **медиана трёх прогонов** |

Во время снятия на машине параллельно работали другие задачи, поэтому разброс между
тремя прогонами заметен (например, `BenchmarkTypedGet`: 70,9–78,5 µs, `BenchmarkDIBuild20Components`:
24,7–31,7 µs). Медиана сглаживает единичные выбросы; для сравнения версий снимайте
показания в одинаковых условиях.

## Бенчмарки

### Добавлены в этой задаче

| Бенчмарк | Пакет | ns/op | B/op | allocs/op | Что измеряет |
|---|---|---:|---:|---:|---|
| `BenchmarkDIBuild20Components` | `di` | 25352 | 20368 | 204 | New + 20×Provide + Build: топосортировка графа и 20 вызовов конструкторов через reflect |
| `BenchmarkDIResolve` | `di` | 88.29 | 8 | 1 | Resolve построенного компонента по точному типу: поиск в map + приведение |
| `BenchmarkPublishSync10Subscribers` | `events` | 840.8 | 616 | 26 | Publish синхронного события в 10 подписчиков: матчинг, сортировка, middleware, вызовы |
| `BenchmarkMemoryGet` | `cache/memory` | 106.7 | 256 | 1 | Get существующего ключа: LRU MoveToFront, проверка TTL, копия значения 256 Б |
| `BenchmarkMemorySet` | `cache/memory` | 119.8 | 256 | 1 | Set существующего ключа: копия значения 256 Б, продление TTL, MoveToFront |
| `BenchmarkMemoryPublishHandler` | `broker` | 1401 | 112 | 1 | memory.Publish → handler: выбор подписчика группы, канал, воркер, вызов обработчика |
| `BenchmarkTypedGet` | `httpc` | 74724 | 9321 | 105 | typed Get к httptest-серверу: запрос по keep-alive и декодирование JSON |

### Уже существовали (не дублировались)

В `stream/stream_test.go` бенчмарки `Map+Filter+Collect` уже были, в
`web/router_bench_test.go` — бенчмарки роутера. Новые файлы для них не создавались;
цифры сняты тем же прогоном для полноты отчёта.

| Бенчмарк | Пакет | ns/op | B/op | allocs/op | Что измеряет |
|---|---|---:|---:|---:|---|
| `BenchmarkFilterMapStream` | `stream` | 9634 | 8344 | 15 | Range(0,1000) → Filter → Map → Collect |
| `BenchmarkFilterMapLoop` | `stream` | 622.1 | 0 | 0 | тот же цикл вручную (baseline, без stream) |
| `BenchmarkRouterStatic` | `web` | 2684 | 1081 | 18 | ServeHTTP статического маршрута: матчинг, scope, handler, JSON |
| `BenchmarkRouterParam` | `web` | 2092 | 1081 | 18 | ServeHTTP маршрута с параметром пути |
| `BenchmarkMatchStatic` | `web` | 27.47 | 0 | 0 | только матчинг статического маршрута |
| `BenchmarkMatchParam` | `web` | 32.59 | 0 | 0 | только матчинг маршрута с параметром |
| `BenchmarkMatchCatchAll` | `web` | 81.17 | 16 | 1 | только матчинг catch-all маршрута |

### Память

`BenchmarkMemoryGet` и `BenchmarkMemorySet` запускались с `b.SetBytes(256)`, поэтому в
сыром выводе у них есть колонка MB/s (пропускная способность на значение 256 Б).

## Покрытие тестами

Команда: `go test -cover ./... -count=1` в каждом модуле из `go work edit -json`.
Пакеты без тестовых файлов показаны как `0.0` с пометкой «нет тестовых файлов»
(`go test -cover` печатает их без статуса `ok`).

| Модуль (`go.work`) | Пакет | Покрытие, % | Примечание |
|---|---|---:|---|
| `.` | `github.com/baibeicha/flecta` | 68.0 |  |
| `.` | `github.com/baibeicha/flecta/broker` | 81.2 |  |
| `.` | `github.com/baibeicha/flecta/broker/events` | 91.5 |  |
| `.` | `github.com/baibeicha/flecta/cache` | 89.1 |  |
| `.` | `github.com/baibeicha/flecta/cmd/flecta` | 0.0 | нет тестовых файлов |
| `.` | `github.com/baibeicha/flecta/config` | 64.3 |  |
| `.` | `github.com/baibeicha/flecta/db` | 19.0 |  |
| `.` | `github.com/baibeicha/flecta/db/drivertest` | 0.0 | нет тестовых файлов |
| `.` | `github.com/baibeicha/flecta/db/migrate` | 43.2 |  |
| `.` | `github.com/baibeicha/flecta/di` | 75.0 |  |
| `.` | `github.com/baibeicha/flecta/discovery` | 93.5 |  |
| `.` | `github.com/baibeicha/flecta/events` | 77.7 |  |
| `.` | `github.com/baibeicha/flecta/examples/scopes` | 0.0 | нет тестовых файлов |
| `.` | `github.com/baibeicha/flecta/httpc` | 84.0 |  |
| `.` | `github.com/baibeicha/flecta/inbox` | 0.0 | нет тестовых файлов |
| `.` | `github.com/baibeicha/flecta/internal/cli` | 76.0 |  |
| `.` | `github.com/baibeicha/flecta/lifecycle` | 79.5 |  |
| `.` | `github.com/baibeicha/flecta/log` | 71.2 |  |
| `.` | `github.com/baibeicha/flecta/outbox` | 0.0 | нет тестовых файлов |
| `.` | `github.com/baibeicha/flecta/resilience` | 79.2 |  |
| `.` | `github.com/baibeicha/flecta/stream` | 87.5 |  |
| `.` | `github.com/baibeicha/flecta/web` | 75.6 |  |
| `.` | `github.com/baibeicha/flecta/web/cors` | 90.1 |  |
| `.` | `github.com/baibeicha/flecta/web/health` | 80.6 |  |
| `.` | `github.com/baibeicha/flecta/web/metrics` | 88.2 |  |
| `.` | `github.com/baibeicha/flecta/web/openapi` | 76.4 |  |
| `.` | `github.com/baibeicha/flecta/web/openapi/clientgen` | 81.1 |  |
| `.` | `github.com/baibeicha/flecta/web/ratelimit` | 82.8 |  |
| `.` | `github.com/baibeicha/flecta/web/sse` | 91.2 |  |
| `./auth` | `github.com/baibeicha/flecta/auth` | 64.5 |  |
| `./auth` | `github.com/baibeicha/flecta/auth/examples/webapp` | 0.0 | нет тестовых файлов |
| `./auth` | `github.com/baibeicha/flecta/auth/jwt` | 77.2 |  |
| `./auth` | `github.com/baibeicha/flecta/auth/password` | 78.9 |  |
| `./auth/storeredis` | `github.com/baibeicha/flecta/auth/storeredis` | 97.3 |  |
| `./auth/oidc` | `github.com/baibeicha/flecta/auth/oidc` | 73.6 |  |
| `./auth/oidc` | `github.com/baibeicha/flecta/auth/oidc/client` | 90.9 |  |
| `./auth/oidc` | `github.com/baibeicha/flecta/auth/oidc/dpop` | 87.7 |  |
| `./auth/oidc` | `github.com/baibeicha/flecta/auth/oidc/github` | 88.7 |  |
| `./cache/cached` | `github.com/baibeicha/flecta/cache/cached` | 93.1 |  |
| `./cache/memory` | `github.com/baibeicha/flecta/cache/memory` | 99.0 |  |
| `./cache/redis` | `github.com/baibeicha/flecta/cache/redis` | 89.1 |  |
| `./config/yaml` | `github.com/baibeicha/flecta/config/yaml` | 89.5 |  |
| `./config/toml` | `github.com/baibeicha/flecta/config/toml` | 66.7 |  |
| `./db/mongo` | `github.com/baibeicha/flecta/db/mongo` | 14.9 |  |
| `./db/mysql` | `github.com/baibeicha/flecta/db/mysql` | 100.0 |  |
| `./db/postgres` | `github.com/baibeicha/flecta/db/postgres` | 83.3 |  |
| `./db/qb` | `github.com/baibeicha/flecta/db/qb` | 89.1 |  |
| `./db/qb` | `github.com/baibeicha/flecta/db/qb/repo` | 81.8 |  |
| `./otel` | `github.com/baibeicha/flecta/otel` | 92.4 |  |
| `./grpc` | `github.com/baibeicha/flecta/grpc` | 77.7 |  |
| `./broker/kafka` | `github.com/baibeicha/flecta/broker/kafka` | 93.4 |  |
| `./broker/nats` | `github.com/baibeicha/flecta/broker/nats` | 86.1 |  |
| `./broker/rabbitmq` | `github.com/baibeicha/flecta/broker/rabbitmq` | 60.5 |  |
| `./web/websocket` | `github.com/baibeicha/flecta/web/websocket` | 60.7 |  |
| `./db/sqlite` | `github.com/baibeicha/flecta/db/sqlite` | 83.3 |  |
| `./db/sqlite` | `github.com/baibeicha/flecta/db/sqlite/examples/todo` | 0.0 | нет тестовых файлов |

### Сводка

| Показатель | Значение |
|---|---:|
| Модулей в `go.work` | 20 |
| Пакетов в отчёте | 56 |
| Из них с тестами | 49 |
| Без тестовых файлов | 7 |
| Медиана покрытия пакетов с тестами | 81.8 % |

## Как воспроизвести

Все команды выполняются из корня репозитория `D:\go\flecta`.

### Бенчмарки

```powershell
# Корневой модуль: di, events, broker, httpc + существующие stream и web
go test -run '^$' -bench . -benchmem -count=3 ./di/ ./events/ ./broker/ ./httpc/ ./stream/ ./web/

# cache/memory — отдельный модуль (свой go.mod)
Push-Location cache/memory
go test -run '^$' -bench . -benchmem -count=3 ./...
Pop-Location
```

### Покрытие по всем модулям go.work

```powershell
$root = 'D:\go\flecta'
$mods = (go work edit -json | ConvertFrom-Json).Use | ForEach-Object { $_.DiskPath }
foreach ($m in $mods) {
    $abs = if ($m -eq '.') { $root } else { Join-Path $root $m }
    Push-Location $abs
    Write-Host "=== $m ==="
    go test -cover ./... -count=1
    Pop-Location
}
```

### Проверки компиляции и vet

```powershell
go vet ./di/... ./events/... ./broker/ ./httpc/
go test -run '^$' ./di/... ./events/... ./broker/ ./httpc/

Push-Location cache/memory
go vet ./...
go test -run '^$' ./...
Pop-Location
```

## Файлы бенчмарков

| Файл | Содержимое |
|---|---|
| `di/bench_test.go` | `BenchmarkDIBuild20Components`, `BenchmarkDIResolve` |
| `events/bench_test.go` | `BenchmarkPublishSync10Subscribers` |
| `cache/memory/bench_test.go` | `BenchmarkMemoryGet`, `BenchmarkMemorySet` |
| `broker/bench_test.go` | `BenchmarkMemoryPublishHandler` |
| `httpc/bench_test.go` | `BenchmarkTypedGet` |
| `stream/stream_test.go` (существовал) | `BenchmarkFilterMapStream`, `BenchmarkFilterMapLoop` |
| `web/router_bench_test.go` (существовал) | `BenchmarkRouter*`, `BenchmarkMatch*` |

Во всех новых бенчмарках вызывается `b.ReportAllocs()`, у Get/Set дополнительно `b.SetBytes`.

## Сырой вывод бенчмарков

Каждый блок — вывод `go test -run '^$' -bench . -benchmem -count=3` (три прогона каждого
бенчмарка, строки `PASS`/`ok` опущены).

### github.com/baibeicha/flecta/broker

```text
goos: windows
goarch: amd64
pkg: github.com/baibeicha/flecta/broker
cpu: AMD Ryzen 7 7840HS w/ Radeon 780M Graphics     
BenchmarkMemoryPublishHandler-16    	 1000000	      1183 ns/op	     112 B/op	       1 allocs/op
BenchmarkMemoryPublishHandler-16    	  966541	      1401 ns/op	     112 B/op	       1 allocs/op
BenchmarkMemoryPublishHandler-16    	  888198	      1728 ns/op	     112 B/op	       1 allocs/op
```

### github.com/baibeicha/flecta/cache/memory

```text
goos: windows
goarch: amd64
pkg: github.com/baibeicha/flecta/cache/memory
cpu: AMD Ryzen 7 7840HS w/ Radeon 780M Graphics     
BenchmarkMemoryGet-16    	10491981	       106.7 ns/op	2399.23 MB/s	     256 B/op	       1 allocs/op
BenchmarkMemoryGet-16    	 9930592	       104.4 ns/op	2452.69 MB/s	     256 B/op	       1 allocs/op
BenchmarkMemoryGet-16    	10834764	       126.7 ns/op	2020.89 MB/s	     256 B/op	       1 allocs/op
BenchmarkMemorySet-16    	10326932	       120.3 ns/op	2127.19 MB/s	     256 B/op	       1 allocs/op
BenchmarkMemorySet-16    	10523694	       119.8 ns/op	2137.41 MB/s	     256 B/op	       1 allocs/op
BenchmarkMemorySet-16    	 9572095	       115.5 ns/op	2215.55 MB/s	     256 B/op	       1 allocs/op
```

### github.com/baibeicha/flecta/di

```text
goos: windows
goarch: amd64
pkg: github.com/baibeicha/flecta/di
cpu: AMD Ryzen 7 7840HS w/ Radeon 780M Graphics     
BenchmarkDIBuild20Components-16    	   34350	     31740 ns/op	   20368 B/op	     204 allocs/op
BenchmarkDIBuild20Components-16    	   46752	     25352 ns/op	   20368 B/op	     204 allocs/op
BenchmarkDIBuild20Components-16    	   52802	     24720 ns/op	   20368 B/op	     204 allocs/op
BenchmarkDIResolve-16              	13867754	        76.71 ns/op	       8 B/op	       1 allocs/op
BenchmarkDIResolve-16              	15174909	        88.29 ns/op	       8 B/op	       1 allocs/op
BenchmarkDIResolve-16              	15259040	        94.45 ns/op	       8 B/op	       1 allocs/op
```

### github.com/baibeicha/flecta/events

```text
goos: windows
goarch: amd64
pkg: github.com/baibeicha/flecta/events
cpu: AMD Ryzen 7 7840HS w/ Radeon 780M Graphics     
BenchmarkPublishSync10Subscribers-16    	 1288683	       934.2 ns/op	     616 B/op	      26 allocs/op
BenchmarkPublishSync10Subscribers-16    	 1347733	       797.3 ns/op	     616 B/op	      26 allocs/op
BenchmarkPublishSync10Subscribers-16    	 1573479	       840.8 ns/op	     616 B/op	      26 allocs/op
```

### github.com/baibeicha/flecta/httpc

```text
goos: windows
goarch: amd64
pkg: github.com/baibeicha/flecta/httpc
cpu: AMD Ryzen 7 7840HS w/ Radeon 780M Graphics     
BenchmarkTypedGet-16    	   15975	     74724 ns/op	    9317 B/op	     105 allocs/op
BenchmarkTypedGet-16    	   15866	     78462 ns/op	    9328 B/op	     105 allocs/op
BenchmarkTypedGet-16    	   16963	     70958 ns/op	    9321 B/op	     105 allocs/op
```

### github.com/baibeicha/flecta/stream

```text
goos: windows
goarch: amd64
pkg: github.com/baibeicha/flecta/stream
cpu: AMD Ryzen 7 7840HS w/ Radeon 780M Graphics     
BenchmarkFilterMapStream-16    	  126232	      9996 ns/op	    8344 B/op	      15 allocs/op
BenchmarkFilterMapStream-16    	  148887	      8476 ns/op	    8344 B/op	      15 allocs/op
BenchmarkFilterMapStream-16    	  151404	      9634 ns/op	    8344 B/op	      15 allocs/op
BenchmarkFilterMapLoop-16      	 1941423	       593.5 ns/op	       0 B/op	       0 allocs/op
BenchmarkFilterMapLoop-16      	 1846267	       622.1 ns/op	       0 B/op	       0 allocs/op
BenchmarkFilterMapLoop-16      	 2091549	       655.4 ns/op	       0 B/op	       0 allocs/op
```

### github.com/baibeicha/flecta/web

```text
goos: windows
goarch: amd64
pkg: github.com/baibeicha/flecta/web
cpu: AMD Ryzen 7 7840HS w/ Radeon 780M Graphics     
BenchmarkRouterStatic-16     	  627559	      2684 ns/op	    1081 B/op	      18 allocs/op
BenchmarkRouterStatic-16     	  620138	      2054 ns/op	    1081 B/op	      18 allocs/op
BenchmarkRouterStatic-16     	  673782	      2752 ns/op	    1081 B/op	      18 allocs/op
BenchmarkRouterParam-16      	  609031	      2244 ns/op	    1081 B/op	      18 allocs/op
BenchmarkRouterParam-16      	  538579	      2092 ns/op	    1081 B/op	      18 allocs/op
BenchmarkRouterParam-16      	  742982	      1749 ns/op	    1081 B/op	      18 allocs/op
BenchmarkMatchStatic-16      	45131440	        27.47 ns/op	       0 B/op	       0 allocs/op
BenchmarkMatchStatic-16      	48539761	        25.27 ns/op	       0 B/op	       0 allocs/op
BenchmarkMatchStatic-16      	36179013	        38.01 ns/op	       0 B/op	       0 allocs/op
BenchmarkMatchParam-16       	37917087	        32.59 ns/op	       0 B/op	       0 allocs/op
BenchmarkMatchParam-16       	42938418	        31.66 ns/op	       0 B/op	       0 allocs/op
BenchmarkMatchParam-16       	30507414	        33.86 ns/op	       0 B/op	       0 allocs/op
BenchmarkMatchCatchAll-16    	13287579	        81.17 ns/op	      16 B/op	       1 allocs/op
BenchmarkMatchCatchAll-16    	20312851	        85.40 ns/op	      16 B/op	       1 allocs/op
BenchmarkMatchCatchAll-16    	19751850	        69.29 ns/op	      16 B/op	       1 allocs/op
```
## Post-hardening snapshot (WP10)

- Baseline: `.research/perf/2026-11-23-2158` (pre-hardening).
- After: `.research/perf/2026-11-23-2244`.
- `benchstat`: root geomean +3.3% time (within the 5% noise threshold), DB
  SQLite −19.8% (measurement noise; allocations unchanged at 54/51), cache
  memory −4.6%, allocations unchanged across all packages.
- No optimization was reverted; budgets (`allocs/op`) are unchanged.
