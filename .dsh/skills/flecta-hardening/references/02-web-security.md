# 02 — Безопасность web-модуля flecta (рабочий чеклист)

Назначение: проверять и укреплять `web/` (router, server, middleware, bind, dispatch, static, upload,
cors, ratelimit, health, metrics, pprof, sse, websocket, openapi) при аудите приложения на flecta.
Все file:line — по снимку дерева 2026-11-23 (см. `.research/flecta-websec-analysis.md`); при
расхождении **верить коду**, не этому файлу, и обновлять его.

Правила работы:
- Фреймворк — библиотека, а не прокси: почти все «secure defaults» применяются, только если
  приложение их не отключило; часть контролей — opt-in (см. §3).
- Не менять код в режиме анализа. Правки — только в fix-режиме по §7.
- PowerShell 5.1: `pwsh` в системе нет, команды запускать как
  `powershell -NoProfile -ExecutionPolicy Bypass -Command "..."`.
- `go vet`/`go test` — только в `D:\go\flecta`; из другого каталога `go.work` не подхватится.

## 1. Threat model (угрозы потребителю фреймворка)

| # | Угроза | Актив | Куда смотреть | Ожидаемое свойство |
|---|---|---|---|---|
| T1 | Host-header poisoning | клиент/прокси | `web/middleware.go:139-215` | при заданном `trusted_hosts` чужой Host → 400 |
| T2 | CSRF (cookie-сессия) | сторонний сайт | `auth/` (см. 03), `web/cors` | state-changing методы без токена не проходят |
| T3 | CORS-доверие чужому origin | браузер жертвы | `web/cors/cors.go:225-276` | Allow-Origin только из allow-list; `Vary: Origin`; нет отражения произвольного origin |
| T4 | Утечка метрик (маршруты, нагрузка) | аноним | `web/metrics/metrics.go:934-963` | `/metrics` не публичен по умолчанию (disabled), только RoutePattern-лейбл |
| T5 | Утечка pprof (профили, куча, cmdline) | аноним | `web/server.go:499-547` | pprof только при явном включении; CIDR-гард fail-closed |
| T6 | Header flood / slowloris | аноним | `web/server.go:47-58,289-299` | ReadHeaderTimeout/Idle/Write заданы; MaxHeaderBytes ограничен |
| T7 | Body/upload DoS | аноним | `web/middleware.go:307-316`; `web/bind.go:53`; `web/upload.go:113-166` | MaxBytesReader на всех; лимиты размера/числа файлов |
| T8 | Path traversal (статика) | клиент | `web/static.go:32-108`; `web/router.go:244-275` | `..` не выводит за dir; симлинки не отдаются; листинг выключен |
| T9 | Path traversal (прикладной код через path-параметр) | клиент | `web/router.go:583-605,707-713` | **фреймворк не чистит параметры**; хендлер обязан валидировать `..`/`.`, не склеивать с путём без проверки |
| T10 | SSE/WS injection | клиент/данные | `web/sse/sse.go:43-74`; `web/websocket/websocket.go:55-68` | CR/LF в ID/Name запрещены; Data нормализуется; WS Origin проверяется |
| T11 | XSS через раскрытие ошибок bind/dispatch | аноним | `web/dispatch.go:132-191` | наружу нет текста декодера/стека; стек только в лог |
| T12 | Open redirect | клиент | `web/router.go:266-274` (Static redirect); `web/response.go:19-25` (Created) | редирект только на локальный путь; Location из конфига/валидированного значения |
| T13 | Request-ID spoofing (log injection) | клиент | `web/middleware.go:80-109` | чужой X-Request-ID только `[A-Za-z0-9._-]{1,64}` |
| T14 | Rate-limit bypass при HA | атакующий | `web/ratelimit/ratelimit.go`; `web/ratelimit/redis/redis.go:253-287` | in-memory лимит не работает между репликами; Redis fail-open — осознанное решение |
| T15 | Обход pprof/rate-limit через прокси | клиент за LB | `web/context.go:102-141` | без `trusted_proxies` XFF не принимается; pprof CIDR по реальному клиенту |
| T16 | Быстрый рост кардинальности метрик | внешний трафик | `web/metrics/metrics.go:214-343` | `max_series` + `other`; лейбл route = шаблон или `unmatched` |
| T17 | Медленный клиент блокирует брокер/хаб | клиент | `web/sse/broker.go:82-112`; `web/websocket/hub.go:256-276,406-444` | неблокирующая публикация, ограниченные очереди, drop slow client |
| T18 | Утечка sensitive path в логах | аноним | `web/middleware.go:236-260` | query не логируется; path логируется — не класть секреты в path |

## 2. Инварианты (обязаны быть true всегда)

I-W1. Ни один запрос не попадает в хендлер без `BodyLimit` и (если включён) `TrustedHosts`/`Recover`.
Цепочка в `web/server.go:189-205`: Recover → SecurityHeaders → RequestID → ClientIP → AccessLog →
TrustedHosts → Scopes → BodyLimit → global middleware.
I-W2. Security headers выставляются до хендлера и присутствуют на 404/405/500 (`web/middleware.go:123-137`).
I-W3. `HSTS` только при `r.TLS != nil`; за TLS-терминирующим прокси HSTS обязан добавлять прокси
(`web/middleware.go:131-133`).
I-W4. 404/405 проходят через глобальную цепочку (CORS/access-log/recover) — `web/router.go:533-538`.
I-W5. Наружу из `web` не уходит `err.Error()` бизнес-ошибок: только `*web.Error`/фиксированные сообщения
(`web/dispatch.go:132-148`, `web/response.go:107-117`).
I-W6. Bind принимает только `application/json` и отвергает неизвестные поля (`web/bind.go:254,273`).
I-W7. Статика: никаких симлинков, листинга и кэша без revalidation (`web/static.go:38-60,101-108`).
I-W8. `web.Upload.Filename` — уже санитизированное базовое имя; `Header().Filename` — нет
(`web/upload.go:27-37,168-194`). В `filepath.Join` — только `SafeName()` после собственных проверок.
I-W9. CORS: пустой allow-list = нет CORS; `*` несовместим с credentials; при `*` заголовок `*`
(`web/cors/cors.go:108-159,280-285`).
I-W10. Пути маршрутов и path-параметры **не нормализуются** фреймворком — приложение валидирует
(`web/router.go:583-605`). Статика нормализует сама (`web/static.go:66-68`).
I-W11. `metrics.enabled` по умолчанию false (`web/metrics/metrics.go:144,961-963`); `pprof` по умолчанию
false (`web/server.go:81`).
I-W12. `RequestID` в контексте и заголовке ответа валиден по формату — можно доверять в логах
(`web/middleware.go:84-90`).

## 3. Secure defaults: default → opt-in → fail-closed

| Настройка (секция `flecta.http`) | Default | Как включить/изменить | Fail-closed условие |
|---|---|---|---|
| `addr` | `:8080` | конфиг | — |
| `read_timeout` / `write_timeout` | 5s / 10s | конфиг; `0` = без лимита (!) | рекомендуются ненулевые |
| `read_header_timeout` | 10s (0/`<0` → 10s) | конфиг | всегда действует |
| `idle_timeout` | 60s | конфиг | — |
| `max_header_bytes` | 1 МиБ | конфиг | **снизить до 32–64 КиБ** (W-09) |
| `max_body_bytes` | 1 МиБ | конфиг | действует и на upload (см. §4.7) |
| `max_upload_bytes` / `max_upload_files` | 32 МиБ / 10 | конфиг | 413/400 |
| `allowed_upload_types` | пусто (любой) | конфиг | 415; тип клиентский |
| `trusted_proxies` | пусто | конфиг | без него XFF игнорируется |
| `trusted_hosts` | пусто (**проверка выключена**) | конфиг | 400 при заданном списке |
| `security_headers_disabled` | false | конфиг | заголовки включены |
| `tls_cert`/`tls_key` | пусто (HTTP) | оба сразу | неполная пара — ошибка старта |
| `tls_min_version` | `1.2` | `1.0`/`1.1` только с `allow_legacy_tls` | ошибка старта |
| `pprof` | false | `pprof: true` | CIDR-гард; неизвестный IP → 403 |
| `pprof_allow_cidr` | loopback+private | список CIDR | вне списка → 403 |
| `base_path` | пусто | конфиг | pprof/роуты под base_path |
| `log_routes` | false | конфиг | печатает шаблоны/имена, не секреты |

`flecta.cors`: `allowed_origins` пусто → CORS выключен; `allow_credentials` требует явных origin;
`*`+credentials → ошибка `ErrWildcardCredentials` (`web/cors/cors.go:66-79,145-150`).
`flecta.ratelimit`: `rps 10`, `burst 20`, `key_by ip`; `key_by=subject` вставляется после auth.
`flecta.metrics`: `enabled false`, `path /metrics`, `max_series 1000`.
`flecta.health`: `/healthz`, `/readyz` — публичные.

## 4. Пофайловый чеклист

### 4.1 `web/server.go` — сборка сервера
- [ ] Таймауты ненулевые: Read/Write 5s/10s, ReadHeader 10s, Idle 60s (`:47-58`); дефолты
  применяются и при сборке секции в коде (`:153-167`).
- [ ] `MaxHeaderBytes` ≤ 64 КиБ для публичного сервиса (сейчас дефолт 1 МиБ, `:58`).
- [ ] `MaxBodyBytes` соответствует максимальному реальному телу; для загрузок он должен быть ≥
  `MaxUploadBytes`, иначе upload-лимит недостижим (`:61,144-146`; `web/bind.go:53`).
- [ ] TLS: `tls_min_version ≥ 1.2`; `allow_legacy_tls` только для внутренних legacy-клиентов (`:29-34,307-337`).
- [ ] `trusted_hosts` задан для каждого публичного домена, включая localhost-имена в dev (`:40-43`).
- [ ] `trusted_proxies` = только реальные CIDR прокси/LB, не `0.0.0.0/0` (`:36-38`; `web/context.go:148-174`).
- [ ] `pprof: false` в проде или `pprof_allow_cidr` без private-сетей, где живут прокси (`:83-86,499-547`).
- [ ] `security_headers_disabled` не выставлен без причины (`:74-77,192-194`).
- [ ] Порядок middleware не менялся: `UseBefore/UseAfter` не ломают `Recover`/`BodyLimit` (`:189-205`; `web/router.go:392-430`).
- [ ] `registerMiddlewareProviders` вставляет CORS/rate-limit: rate-limit с `key_by=subject` — после
  `MWAuth`, если auth есть; иначе warn (`:387-452`).

### 4.2 `web/middleware.go` — глобальные middleware
- [ ] `Recover` стоит до всех хендлеров; panics не утекают в ответ (`:59-72`; тест `TestRecoverMiddleware`).
- [ ] `SecurityHeaders`: nosniff, no-referrer, DENY, COOP, HSTS на TLS (`:123-137`). **CSP нет** — если
  приложение отдаёт HTML, CSP задать отдельно (middleware приложения/прокси).
- [ ] `TrustedHosts`: список без `*`, если нет причины доверять любому Host; шаблон `*.example.com`
  не покрывает сам `example.com` (`:171-215`).
- [ ] `RequestID`: клиентский ID ограничен форматом; в логах ему можно доверять (`:80-109`).
- [ ] `AccessLog` не логирует query/body; path не содержит секретов (`:236-260`).
- [ ] `BodyLimit`: `n > 0`; при `0` лимита нет — проверить, что 0 не передан (`:307-316`).
- [ ] `Scopes` закрывает scope даже при панике (`context.WithoutCancel`, `:288-304`) — не завязывать
  безопасность на утечку транзакций.
- [ ] Глобальный реестр (`RegisterMiddleware`) — только фреймворк/плагины; приложение не подменяет
  `recover`/`body-limit` (`:336-373`).

### 4.3 `web/context.go` — ClientIP
- [ ] Без `trusted_proxies` XFF игнорируется — проверить, что IP не берётся из заголовков вручную
  (`:104-125`).
- [ ] Если доверенный прокси — все адреса в `trusted_proxies`; XFF читается справа налево
  (`:127-140`).
- [ ] `ClientIP` пустой → не считать «доверенным» (pprof/ratelimit должны fail closed).

### 4.4 `web/router.go` — маршрутизация и статика
- [ ] Зарегистрированные маршруты не дублируются; `FreezeDefault` вызывается один раз, ошибки не
  игнорируются (`:513-562`).
- [ ] `Static(prefix, dir)`: `dir` абсолютный/известный, без секретов; `prefix` не пересекается с API
  (`:244-275`; `web/static.go:22-30`).
- [ ] Нет маршрутов `{file...}`/`{path...}`, которые напрямую склеиваются с файловой системой.
- [ ] Path-параметры (`{id}`, `{name...}`) валидируются приложением: пустые, `.`, `..`, `%2e%2e`,
  NUL, разделители (`:583-605,707-713`).
- [ ] 404/405 кастомизированы без раскрытия внутренних путей (`:498-504`).
- [ ] Router frozen до старта: регистрация после Freeze возвращает 500 на все запросы (`:567-574`).

### 4.5 `web/static.go` — раздача файлов
- [ ] `os.DirFS` от абсолютного пути (`:22-30`).
- [ ] Симлинки (файл и любой каталог в пути) → 404 (`:38-42,78-97`).
- [ ] Листинг каталогов выключен (`:57-60`); `index.html` отдаётся, если есть.
- [ ] `Cache-Control: no-cache`, `X-Content-Type-Options: nosniff` (`:101-108`).
- [ ] Статика не содержит `.git`, `.env`, бэкапов, исходников, карт; проверять на стенде
  `GET /static/.git/config` → 404.

### 4.6 `web/bind.go` + `web/dispatch.go` — вход/выход
- [ ] Bind: только JSON для body, `RejectUnknownMembers` (`bind.go:254,273`); наличие body и
  Content-Type согласованы.
- [ ] multipart: максимум один body или file-поле, file-поля типизированы `web.Upload`
  (`bind.go:308-376`).
- [ ] Ошибки bind: наружу `{field, code:"invalid"}` (400), 413 на body too large, 415 на MIME
  (`dispatch.go:154-191`; `bind.go:54-59`).
- [ ] Хендлер, пишущий ответ вручную (`web.Raw`/SSE/WS), не получает «второй» ответ от диспетчера
  (`dispatch.go:12-56`; `raw.go:13-23`).
- [ ] Кастомный `ErrorMapper` не пробрасывает `err.Error()` наружу (`response.go:107-117`).

### 4.7 `web/upload.go` — загрузки
- [ ] `max_body_bytes ≥ max_upload_bytes` (см. 4.1) — иначе 413 на легитимном файле.
- [ ] `max_upload_files` ограничивает количество частей формы (400) (`:113-129`).
- [ ] `max_upload_bytes` проверяется по заголовку части (413) (`:130-141`).
- [ ] `allowed_upload_types` — только UX-фильтр, не защита содержимого (`:142-165`).
- [ ] Сохранение: `SafeName()` + собственный уникальный префикс/id; каталог вне webroot; права 0600/0640
  (`:65-83,168-194`).
- [ ] Для изображений/архивов — перекодирование/распаковка с лимитами (фреймворк не делает).

### 4.8 `web/cors/` — CORS
- [ ] `allowed_origins` пуст или явный список; `*` только для публичного API без credentials
  (`cors.go:56-63,108-159`).
- [ ] Нет wildcard-шаблонов на доменах с недоверенными поддоменами (`:225-251`).
- [ ] `allow_credentials: true` + явный origin list; `SameSite=None` cookie требует Secure
  (`auth/middleware.go:116-118`).
- [ ] `Vary: Origin` присутствует на всех ответах, включая 404 (`cors.go:174`).
- [ ] Preflight чужого origin → 204 без CORS-заголовков (не 403) — не путать с ошибкой (`:184-188`).

### 4.9 `web/ratelimit/` — лимиты
- [ ] Лимит стоит после auth, если `key_by=subject` (`server.go:394-431`; `ratelimit.go:127-133`).
- [ ] `key_by=ip` при отсутствии `trusted_proxies` за LB даёт общий bucket прокси — задать proxies
  (`context.go:102-141`).
- [ ] `skip_paths` — точное совпадение пути, не префикс (`ratelimit.go:142,104-109`): `/healthz` не
  откроет `/healthz/../admin`.
- [ ] HA: in-memory лимит умножается на число реплик; Redis-лимитер (`web/ratelimit/redis`) — общий,
  но **fail-open** при ошибке Redis (`redis.go:253-287`, тест `TestMiddlewareFailOpen`).
- [ ] Redis-лимитер: TLS/`allow_insecure` политика (`web/ratelimit/redis/tls.go`; тесты `tls_test.go:291-340`).
- [ ] `Retry-After` ≥ 1 и ограничен (`ratelimit.go:180-189`).

### 4.10 `web/health/` — health
- [ ] `/healthz`/`/readyz` не раскрывают детали зависимостей: только `{"status":"unhealthy","failing":[...]}`
  (`health.go:110-123`).
- [ ] Пути health не конфликтуют с API; при необходимости — отдельный listener (`health.go:100-104`).
- [ ] Проверки не делают дорогих операций на каждый запрос (иначе health = DoS-вектор).

### 4.11 `web/metrics/` + pprof
- [ ] `metrics.enabled` включается осознанно; `/metrics` закрыт (сеть/gates/отдельный порт)
  (`metrics.go:136-145,961-963`).
- [ ] Лейбл `route` — шаблон маршрута или `unmatched`, путь не попадает (`metrics.go:864-925`).
- [ ] `max_series` адекватен; проверить `TestSeriesCardinalityLimit`-подобным сценарием (`:214-343`).
- [ ] `pprof` — только внутренняя сеть, `pprof_allow_cidr` без публичных диапазонов (`server.go:499-547`).

### 4.12 `web/sse/` — SSE
- [ ] `ID`/`Name` без CR/LF; `Data` нормализуется; лимиты полей соблюдаются (`sse.go:43-74,145-186`).
- [ ] Пишущая сторона не конкатенирует пользовательские данные в `event:`/`id:` в обход `Writer.Send`.
- [ ] `Broker` (новый, `broker.go:82-310`): capacity мал, число stream ограничено приложением, история
  чистится `Close`; медленный подписчик отключается.
- [ ] За прокси: `X-Accel-Buffering: no` уже ставится (`sse.go:106-110`); таймауты прокси не рвут поток.

### 4.13 `web/websocket/` — WebSocket
- [ ] Origin проверяется `coder/websocket.Accept` (по умолчанию), не отключать через `AcceptOptions`
  (`websocket.go:55-68`; тест `TestHandleOriginRejected`).
- [ ] Аутентификация — до upgrade (в цепочке middleware/gates), а не после (`gates.go:47-78`).
- [ ] `hub.Handle` (новый): `SetReadLimit` на `Underlying()` при больших сообщениях; сейчас дефолт
  ~32 КиБ (`hub.go:377-389`); `writeTimeout`/ping действуют (`hub.go:406-444`).
- [ ] Комнаты (`room`) не берутся напрямую из пользовательского ввода без проверки прав.

### 4.14 `web/openapi/` — спецификация
- [ ] `WithBearerAuth`/`WithSecurityScheme`/`WithSecurityRequirement` заданы — иначе API в спеке
  «публичный» (`openapi.go:38-72,114-146`; тест `TestSecuritySchemes`).
- [ ] Спека не отдаётся публично без нужды (или отдаётся — осознанно).

### 4.15 `web/gates.go` — авторизационные гейты
- [ ] Гейты стоят на группе/роуте (`r.GET("/x", h, web.HasRole("admin"))`), а не только «где-то в auth rules».
- [ ] Нет principal → 401; нет права → 403 (fail closed, `gates.go:47-78`).
- [ ] `HasScope("read")` соответствует authority `scope:read`, `HasRole("admin")` → `role:admin`
  (`gates.go:26-45`; `auth/auth.go:210-223`).

## 5. Как проверять (команды)

Все — из `D:\go\flecta` (PowerShell 5.1):

```powershell
# 1. Сборка/vet (быстро, безопасно)
go vet ./web/...
go build ./...

# 2. Тесты web с гонками (обязаны быть зелёными; тяжёлый, таймаут 10–15 мин)
go test -count=1 -race ./web/...

# 3. Точечные security-наборы
go test -count=1 -run "Security|Static|Trusted|Pprof|Upload|CORS|CSRF" ./web/...
go test -count=1 ./web/cors/... ./web/ratelimit/... ./web/metrics/... ./web/health/... ./web/sse/... ./web/websocket/...

# 4. SAST (ожидаемы только известные G115/G304 — см. SECURITY_AUDIT.md §7.5)
gosec -no-fail -fmt=text ./web/...

# 5. Уязвимые зависимости
govulncheck ./web/...

# 6. Проверки конфигурации конкретного приложения (пример: flecta.yaml)
Select-String -Path .\flecta.yaml -Pattern 'trusted_hosts|trusted_proxies|pprof|metrics|max_header_bytes|max_body_bytes|cors|allow_credentials'
```

Grep-проверки (PS 5.1 `Select-String`, без `rg`):

```powershell
# Security headers в ответе
Select-String -Path .\web\middleware.go -Pattern 'X-Content-Type-Options|X-Frame-Options|Content-Security-Policy|Strict-Transport-Security'
# кто пишет ".."/path параметры в файловые операции
Get-ChildItem -Recurse -Include *.go | Select-String -Pattern 'filepath.Join\(.*Params|ParamsFrom.*Join|SafeName|os.OpenFile'
# наружу err.Error() в ответах
Get-ChildItem .\web -Recurse -Include *.go | Select-String -Pattern 'http.Error\(.*err\.Error|writeJSON\(.*err\.Error'
# отключение проверок
Get-ChildItem .\web -Recurse -Include *.go | Select-String -Pattern 'InsecureSkipVerify|SecurityHeadersDisabled|Pprof:\s*true'
```

Тесты, которые обязаны быть зелёными (регрессии web-безопасности):
`TestRecoverMiddleware`, `TestRequestIDMiddleware`, `TestSecurityHeaders`, `TestSecurityHeadersHSTS`,
`TestSecurityHeadersDisabled`, `TestServerTimeoutDefaults`, `TestServerConfigDefaults`,
`TestServerPprofCIDRDenied`, `TestTLSSettings`, `TestServerLegacyTLSRequiresOptIn`, `TestClientIP`,
`TestTrustedHostsMiddleware`, `TestTrustedProxiesValidation`, `TestStaticNoSymlinks`,
`TestStaticNoDirectoryListing`, `TestUploadMaxBytes`, `TestUploadMaxFiles`, `TestUploadAllowedTypes`,
`TestSanitizeFilename`, `TestBindBodyUnknownField`, `TestDefaultConfigDisablesCORS`,
`TestOriginNotReflected`, `TestSubdomainWildcard`, `TestKeyBySubject`, `TestMiddlewareAfterAuth`,
`TestReadinessWithFailingCheck`, `TestSectionConfigDefaultDisabled`, `TestMiddlewareUsesRoutePattern`,
`TestMiddlewareUnmatchedRoute`, `TestSeriesCardinalityLimit`, `TestSendRejectsInvalidFields`,
`TestSendNormalizesDataNewlines`, `TestHandleOriginRejected`, `TestSecuritySchemes`.

## 6. Порядок аудита web (алгоритм агента)

1. Прочитать `web/server.go` + конфиг приложения → собрать фактическую матрицу defaults (§3).
2. Пройти §4 по файлам, помечая: `implemented` / `opt-in` / `open` / `needs-verification`.
3. Запустить §5 (сначала `go vet`, затем точечные тесты, затем `-race`; `gosec`/`govulncheck` — если
   установлены и быстро; иначе зафиксировать «не запускалось»).
4. Проверить 5–10 misuse-сценариев из `.research/flecta-websec-analysis.md` §4 на конкретном
   приложении (grep по `flecta.yaml` и коду хендлеров).
5. Для каждой находки — file:line, ожидаемое свойство, тест-доказательство, приоритет P1/P2/P3.

## 7. Правила fix-режима

1. **Не менять публичный API без классификации breaking change** (наличие `go.work` из 24 модулей):
   новые поля `HTTPSection`/`Section` — только с `default:`-тегом и безопасным нулевым поведением;
   новые middleware — opt-in.
2. Каждая правка — с регрессионным тестом в стиле соседнего файла: server/middleware — в
   `web/server_test.go`, router/static — в `web/router_test.go`, upload — в `web/upload_test.go`,
   cors — `web/cors/cors_test.go`, metrics — `web/metrics/metrics_test.go`.
3. Тест должен падать на старом коде (проверить `git stash`-эквивалентом или временным откатом
   логики), а не просто «проходить».
4. Правка secure default (например, `max_header_bytes` 1 МиБ → 64 КиБ) — это breaking для
   приложений с большими заголовками: фиксировать в `SECURITY_AUDIT.md` и в CHANGELOG/доках
   как изменение поведения.
5. Обновить `SECURITY_AUDIT.md`: статус ID, доказательство (file:line + имя теста) и раздел
   «что не закрыто». Строки аудита устаревают — перепроверять при каждой правке.
6. Запустить `go vet`, затронутые `go test -count=1`, при возможности `-race`; `gosec` — до/после,
   новые срабатывания объяснить или устранить.
7. Не добавлять зависимости в zero-dep ядро `web` без согласования (web/websocket уже тянет
   `coder/websocket` — это отдельный модуль).

## 8. Needs verification: фреймворк vs приложение

Фреймворк (можно закрыть чтением/тестами фреймворка):
- `max_header_bytes` дефолт; CSP-заголовок; поведение pprof за прокси без `trusted_proxies`;
  тесты на `web/sse/broker.go` и `web/websocket/hub.go`; отдельный тест редакции bind-ошибок;
  dot-segment нормализация path-параметров; `gosec`/`govulncheck`/`-race` прогоны.

Приложение (фреймворк не решает):
- реальные `trusted_hosts`/`trusted_proxies`; TLS на прокси и HSTS на нём; CSP для HTML;
  закрыт ли `/metrics`/`/debug/pprof` сетью/аутентификацией; лимиты upload под реальные файлы;
  валидация path-параметров в хендлерах; антивирус/перекодирование загрузок; CORS-политика
  (какие origin реально доверенные); rate limit в HA (Redis vs in-memory, допустим ли fail-open);
  сбор sensitive-логов (не класть токены в path).
