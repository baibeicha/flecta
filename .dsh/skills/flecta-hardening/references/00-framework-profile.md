# 00. Профиль фреймворка: анализ и scorecard

**Снимок:** 2026-11-23, `D:\go\flecta`, Go 1.27.4. Метод: чтение кода и документов, подсчёты по дереву, `go build`/`go vet ./web`, выборочные прогоны, сверка `SECURITY_AUDIT.md` v1.8/v1.9 с текущим кодом. Дерево активно меняется — статусы перепроверять.

Полные чеклисты — в `02-web-security.md` (web), `03-auth-security.md` (auth), `04-testing-fuzzing.md`, `05-performance.md`, `06-api-docs-compat.md`, `07-release-ci.md`. Здесь — общая картина и приоритеты.

## 1. Что это

Модульный Go-фреймворк для веб-приложений и микросервисов: DI на `reflect`, конфиг под `flecta.*`, типизированная шина событий, собственный trie-роутер, модули-драйверы (auth/OIDC/DPoP, SQL/NoSQL, кэш, брокеры, gRPC, OpenTelemetry, outbox/inbox, rate limit Redis). Ядро — zero-dep на stdlib + `encoding/json/v2`; 23 подмодуля с собственными `go.mod`; workspace из 24 модулей.

**Сильные стороны (подтверждены кодом/доками):**
- Чистая модульная архитектура: zero-dep core, драйверы отдельными модулями, `Enable()`/`Register` без патчей ядра.
- Shielded-by-default HTTP-слой после аудита: security headers включены, trusted hosts, body/upload лимиты, static через `os.DirFS` с запретом листинга/симлинков, pprof выключен и закрыт CIDR, metrics выключены + нормализация route + лимит серий, CORS пустой allowlist по умолчанию.
- Auth после аудита: отдельные refresh-токены с ротацией/денилистом и absolute TTL, CSRF double-submit (включается с cookie-режимом; cookie выключен по умолчанию), fail-closed rules, обязательный `aud` в OIDC, `typ`/`azp`, state store + PKCE, logout replay-кэш, DPoP replay store, min length HMAC, `kid`-keyset, TLS-секции Redis/брокеров, TLS gRPC и запрет plaintext по умолчанию.
- ~160 test-файлов (~1271 Test-функция), 8 security-наборов, крупные (`auth/security_test.go` ~1481 строк, `web/server_test.go`, `db/mongo/security_test.go` и др.), `-race`-прогон по модулям через `scripts/test.ps1`.
- Честная документация: DESIGN, SECURITY_AUDIT со статусами и доказательствами, BENCHMARKS с методикой и покрытием, docs/modules с правилами добавления драйвера.
- Аудит закрыт на 67/81 Fixed, 9 Partial, 5 Accepted; в v1.9 закрыты прежние High (A-02, C-01, H-01, H-04, P-01…, S-02, R-01, W-09).

## 2. Scorecard (качество фреймворка)

| Область | Оценка | Комментарий |
|---|---|---|
| Архитектура/модульность | **A−** | zero-dep core, workspace, драйверы; минус — docs/modules отстаёт от `go.work` |
| Безопасность (после аудита) | **B+** | сильные secure-defaults и тесты; остаются config-dependent Accepted/Partial и «needs verification»; часть §7.2 устарела |
| Тесты (breadth) | **B−** | ~160 test-файлов, 1271 Test-функция, 8 `*security_test.go`; 6 пакетов без тестов, assertions местами отсутствуют |
| Интеграционные тесты / race | **B / B+** | 7 `FLECTA_TEST_*` + корректный skip; `-race` по модулям зелёный (точечно) |
| Fuzz | **F** | 0 Fuzz-функций при ≥12 парсерах недоверенного ввода |
| Производительность | **C** | 8 файлов/16 бенчмарков, baseline есть; нет гейта, бюджетов и покрытия hot path (middleware/gates/bind/CORS/ratelimit/JWT/OIDC/qb) |
| Покрытие | **C+** | медиана ~80%, но `db` 31%, `internal/cli` 36% (упало с 76% на новых генераторах), `mongo` 14.9%, 6 пакетов 0% |
| API/совместимость | **C** | pre-1.0, нет тегов/git, 0 Example, deprecation-политика не зафиксирована |
| Документация | **C−** | README/DESIGN/modules/SECURITY_AUDIT объёмные, но списки модулей/покрытия устарели |
| Релизная инженерия | **F** | нет LICENSE/CHANGELOG/SECURITY.md/CI/.golangci/.git/.gitignore; `webapp.exe` (15 МБ) в корне |
| Инварианты ядра | **A−** | root `go.mod` zero-dep (0 require), 24 модуля консистентны, gofmt/vet чистые |

## 3. Ключевые разрывы (P1)

1. **Нет VCS и лицензии.** Без git невозможны diff-гейты, gitleaks по истории, теги, релизы; без LICENSE фреймворк нельзя использовать публично. → `git init` + LICENSE + CHANGELOG + SECURITY.md (см. `07`).
2. **Нет CI.** Все проверки ручные (`scripts/test.ps1` — только vet+race). Нет govulncheck/gosec/staticcheck/gitleaks/fuzz/bench/coverage/docs-консистентности в автоматическом режиме. → `assets/ci-workflow.yml` + `release-gate.ps1`.
3. **Нет fuzz.** При парсерах (router patterns, bind JSON, JWT, OIDC claims/state, DPoP proof, qb identifiers, upload multipart, CORS origin, SSE) это главный незакрытый класс багов. → `assets/fuzz-targets.md`.
4. **Модули `config/yaml` и `config/toml` не собираются вне workspace:** нет `go.sum` → `GOWORK=off go build ./...` падает с `missing go.sum entry for ... gopkg.in/yaml.v3 / pelletier/go-toml/v2`. Для публикации это блокер: добавить `go.sum` (`go mod tidy` в модуле) либо осознанно оставить только workspace-сборку.
5. **Покрытие тестами неравномерно** (db 31%, mongo 14.9%, 6 пакетов 0%) — критичные для безопасности/данных пакеты требуют тестов. Новые генераторы `internal/cli/gen_*.go` (module/client/migration) снизили покрытие cli до 36% — нужны тесты на path-traversal/содержимое шаблонов.
6. **Бенчмарки без бюджета и гейта:** есть цифры (Router Static 2684 ns/1081 B/18 allocs), но нет сравнения в CI и per-module набора (middleware/security headers/trusted hosts/gates/bind/CORS/ratelimit/metrics/JWT/OIDC/qb).
7. **Docs отстают от кода:** `docs/modules.md` говорит «20 модулей» и что `config/vault`/`web/ratelimit/redis` не в `go.work` — фактически **24 модуля**, они входят; `BENCHMARKS.md` за часы устарел (56→62+ пакетов, изменилось покрытие); новые `flags`, `auth/apikey`, `audit`, `config/consul`, `examples/microservices` не описаны. `SECURITY_AUDIT.md` §7.2 устарел (см. §3.1).

### 3.1 Расхождения «аудит ↔ текущий код» (подтверждено анализом)

| # | В аудите | В коде сейчас | Вывод |
|---|---|---|---|
| D1 | W-03: SecurityHeaders «включает CSP» | `web/middleware.go:127-132`: CSP **нет** (есть nosniff/Referrer-Policy/X-Frame-Options/COOP, HSTS на TLS) | текст аудита неточен; CSP должен ставить потребитель/прокси (или добавить opt-in) |
| D2 | R-01: «Redis без TLS» (Accepted) | `auth/storeredis/transport.go`, `web/ratelimit/redis/tls.go`, `auth/auth.go` TLS-секция | закрыто в коде, §7.2 устарел |
| D3 | P-01/P-02/P-03: параметры хэшей/длина пароля без границ | клампы и `MaxPasswordBytes=128` в `auth/password/password.go` | закрыто в коде, §7.2 устарел |
| D4 | A-02: cookie по умолчанию без CSRF | `auth/auth.go:95-98`: `cookie.enabled=false` по умолчанию; при `enabled` без `csrf` — warning, не ошибка старта | исходное снято; остаётся: CSRF opt-in без Origin/Referer |
| D5 | W-09: `max_header_bytes` 1 МиБ | `web/server.go:58,101` — так и есть | риск открыт |
| D6 | W-13: тест `web/bind_test.go:167` как доказательство редакции ошибок | тест про типы In-структуры, а не про наружу `field/code` | доказательство слабое, нужен отдельный тест |
| D7 | v1.9 не покрывает файлы, появившиеся после аудита | `web/sse/broker.go`, `web/websocket/hub.go`, `auth/apikey/*`, `audit/*`, `flags/*`, `internal/cli/gen_*.go` | нужен отдельный проход; у `sse/broker`, `websocket/hub` нет тестов |

**P1 по web (до продакшена):** `trusted_hosts` по умолчанию пуст (host-header poisoning), CSP отсутствует, `max_header_bytes` 1 МиБ, pprof-гард при пустом `trusted_proxies` пропускает всех за прокси, CSRF-warning не блокирует старт при cookie-режиме, HA-конфигурации без Redis Revoker/ReplayStore, Redis-лимитер fail-open, path-параметры не нормализуются (`..` доходит до хендлера), `/metrics` без встроенной auth. Детали — `02-web-security.md` §4–5.

## 4. P2/P3 (после P1)

- **P2:** CHANGELOG/deprecation-политика, `.golangci.yml`, LICENSE/NOTICE, SBOM, coverage-гейты, интеграционная матрица в CI (Postgres/MySQL/Mongo/Redis/Rabbit/Kafka/NATS), doc-link checker, `internal/cli` secure-by-default проверки.
- **P2:** пересмотреть Accepted/Partial из аудита: P-01/P-02/P-03 (clamps), R-01 (Redis TLS уже добавлен — проверить обязательность), D-01 (ReplayStore обязателен в HA?), G-01 (server-side state), C-07 (RabbitMQ attempt), W-09 (MaxHeaderBytes 1 МиБ), A-10 (`__Host-`).
- **P3:** генератор документации API, примеры на каждый модуль, godoc coverage, профилирование аллокаций горячих путей, консолидация `SECURITY_AUDIT.md` в актуальный статус-документ.

## 5. Что уже проверено этим скилом

`doctor.ps1`, `security-scan.ps1 -Quick` (govulncheck по ключевым модулям, gosec AST, staticcheck, gitleaks, custom-инварианты), `test-suite.ps1 -Fast`, `bench-baseline.ps1` — результаты складываются в `.research/audits/<ts>/` и `.research/perf/<ts>/`. Команды — в `SKILL.md` §0.

## 6. Как читать дальше

- Безопасность web → `02-web-security.md`; auth → `03-auth-security.md`.
- Тесты/fuzz → `04-testing-fuzzing.md` + `assets/fuzz-targets.md`.
- Производительность → `05-performance.md`.
- API/docs/лицензия/генератор → `06-api-docs-compat.md`.
- Релиз/CI/версии → `07-release-ci.md`.
- Формат отчёта → `08-reporting.md`.
