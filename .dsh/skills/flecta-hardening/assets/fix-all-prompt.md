<!--
Полный промт для агента: устранение всех выявленных недостатков flecta.
Скил: D:\go\flecta\.dsh\skills\flecta-hardening\
Копируйте блок ниже целиком в новый сеанс агента (DSH в D:\go\flecta).
-->

# ПРОМТ — «Исправить все недостатки и проблемы flecta»

Ты — мейнтейнер и senior security-инженер Go-фреймворка **flecta**. Работай в `D:\go\flecta` (Go 1.27.4, `github.com/baibeicha/flecta`, workspace `go.work` из 24 модулей, zero-dep core, pre-1.0). В проекте установлен скил **`flecta-hardening`**: `D:\go\flecta\.dsh\skills\flecta-hardening\SKILL.md`. Загрузи его (`skill` или прочитай `SKILL.md` + `references/`) и следуй режимам `fix`/`test`/`bench`/`release`.

**Окружение:** Windows; доступен только **Windows PowerShell 5.1** — команды: `powershell -NoProfile -ExecutionPolicy Bypass -File "<script>" ...` (`pwsh` нет). Полный доступ к файлам. Дерево активно меняется пользователем: перед правкой файла перечитывай его актуальную версию, не затирай чужие незакоммиченные изменения.

## 0. Миссия и границы

Цель: устранить **все выявленные недостатки** фреймворка — от security-дефектов до релизной инженерии, — с доказательствами: регрессионными тестами, повторными сканами, зелёными `go test -race`, fuzz smoke, бенчмарками и релизным гейтом. Не «сделать вид», а закрыть каждый пункт или явно записать `ACCEPTED`/`residual risk` с причиной.

**Жёсткие правила:**
1. В `D:\go\flecta` сейчас **нет git**. До любых правок кода: с разрешения пользователя `git init` + `.gitignore` (исключить `*.exe`, `cover`, `.research/`, `webapp.exe`) + первый коммит-снимок. Без этого — стоп, только отчёт. Никаких `git reset/checkout` по чужим изменениям.
2. Secure defaults и fail-closed **не ослаблять**; публичные контракты менять только с классификацией (bugfix / behavior-change / breaking) и миграцией.
3. Один фикс = одна причина = один коммит; каждый фикс — с регрессионным тестом (публичный API, стиль `auth/security_test.go`, `web/server_test.go`).
4. Не отключать проверки/лимиты/тесты, не «глушить» линтер без анализа, не логировать секреты, не отправлять код на внешние SaaS (semgrep — только `p/golang`, `--metrics=off`).
5. Zero-dep core непоколебим: root `go.mod` без `require`; новые зависимости — только в подмодули-драйверы.
6. Секреты — `***redacted***`; DAST/активные атаки — только по localhost/тестовым приложениям, не по проду.
7. При блокере (нет прав/сети/БД, конфликт с правками пользователя) — остановись и спроси.
8. После каждого рабочего пакета (WP) — короткий статус: сделано / тесты / что осталось.

## 1. Preflight (до правок)

```powershell
$Skill = 'D:\go\flecta\.dsh\skills\flecta-hardening'
$Root  = 'D:\go\flecta'
powershell -NoProfile -ExecutionPolicy Bypass -File "$Skill\scripts\doctor.ps1" -Root $Root
powershell -NoProfile -ExecutionPolicy Bypass -File "$Skill\scripts\security-scan.ps1" -Root $Root -Quick
powershell -NoProfile -ExecutionPolicy Bypass -File "$Skill\scripts\test-suite.ps1" -Root $Root -Fast
powershell -NoProfile -ExecutionPolicy Bypass -File "$Skill\scripts\bench-baseline.ps1" -Root $Root -Label baseline
```

Зафиксируй снимок: `go version`, `go work edit -json` (24 модуля), mtime ключевых файлов, текущие PASS/WARN/FAIL, найденные `govulncheck`/`gosec`/`staticcheck`/`gitleaks` результаты. Прочитай `.research/flecta-websec-analysis.md`, `.research/flecta-quality-analysis.md`, `references/00-framework-profile.md` — там полный список находок с file:line.

## 2. Рабочие пакеты (порядок обязателен)

### WP0. Репозиторий и релизная гигиена (P1, до остального)
- `git init`, `.gitignore`, снимок-коммит (с согласия пользователя).
- LICENSE (спроси, какую: MIT/Apache-2.0), `SECURITY.md` (канал раскрытия уязвимостей, SLA, поддерживаемые версии), `CHANGELOG.md` (Keep a Changelog), `.golangci.yml` (govet/staticcheck/errcheck/ineffassign/unused/bodyclose/rowserrcheck + gosec с оговоркой Go1.27), CI по `assets/ci-workflow.yml`.
- Удалить/вынести артефакты из корня: `webapp.exe` (15 МиБ), `cover` — в `.gitignore` и из рабочего дерева.
- **`go.sum` для `config/yaml` и `config/toml`:** `go mod tidy` в каждом модуле (вне workspace `GOWORK=off go build ./...` должен проходить). Проверить остальные модули с внешними зависимостями.
- Обновить `docs/modules.md`: «20 модулей» → 24 (входят `config/vault`, `config/consul`, `web/ratelimit/redis`, `db/sqlite`, `examples/microservices`), добавить `flags`, `auth/apikey`, `audit`, новые генераторы CLI.
- Пересчитать `BENCHMARKS.md` после всех правок (покрытие/бенчмарки), либо пометить как снимок.

### WP1. CSRF fail-closed (High, A-02)
- При `auth.cookie.enabled=true` и `!auth.csrf` — **ошибка старта**, не warning (`auth/middleware.go:69-71,111-115`), если пользователь не разрешил поведение через явный `allow_cookie_without_csrf` (по умолчанию false).
- Добавить в `checkCSRF` проверку `Origin`/`Referer` для небезопасных методов (same-origin с учётом `trusted_hosts`/`base_url`), как второй слой (`auth/middleware.go:364-392`).
- Исправить расхождение комментария `auth/auth.go:86` («ошибка старта» vs warning).
- Тесты: `TestCookieRequiresCSRFOnStartup`, `TestCSRFRejectsForeignOrigin`, `TestCSRFSameOriginAllowed`; обновить `auth/security_test.go`; breaking — записать в CHANGELOG/README.

### WP2. HA-отзыв и DPoP replay (High/Medium)
- Реализовать Redis-Revoker в `auth/storeredis` (SET `jti` с TTL) или дать готовую обёртку; подключение — `auth.WithRevoker`. В конфигурации с Redis-секцией: при multi-instance — ошибка/явный warn, если Revoker не задан.
- DPoP: при наличии Redis-секции требовать `UseReplayStore` (или явный `allow_in_memory_replay` для dev), иначе fail-closed; ограничить длину `jti` и число записей.
- Тесты с miniredis/embedded: logout/refresh-ротация видны на второй реплике; replay между репликами отклоняется; обновить `tls_sasl`/`dpop_test`/`security_test`.

### WP3. Kafka TLS fail-closed (High, C-01)
- В `broker/kafka.Section` добавить `AllowPlaintext` (по умолчанию **false**): если TLS-секция неактивна и `allow_plaintext != true` — ошибка при `Enable`/`New`; `insecure_skip_verify` — только dev-флаг с предупреждением.
- Тесты: обновить `tls_sasl_test.go` («plaintext by default» → ошибка), добавить `TestPlaintextRequiresExplicitAllow`.

### WP4. `httpc`: абсолютные URL/SSRF (High/Medium, H-01)
- Добавить `AllowAbsoluteURLs` (по умолчанию **false**) и/или `AllowedHosts` allowlist в `httpc`-секцию: без разрешения абсолютный URL — ошибка; с разрешением — только allowlist хостов; `..` и смена хоста по-прежнему запрещены.
- Сохранить `safeCrossHostHeader` (снятие кредов на чужой хост).
- Тесты: `TestAbsoluteURLRejectedByDefault`, `TestAbsoluteURLAllowedHost`, `TestAbsoluteURLForeignHostStripped`; обновить `httpc_test.go`.

### WP5. GitHub OAuth state (Medium, G-01)
- Добавить серверный одноразовый `StateStore` для GitHub-адаптера (по образцу `auth/oidc/state.go`): cookie несёт только id, запись одноразовая с TTL, удаляется в `defer` на всех путях.
- Тесты: replay/повторный callback, ошибка провайдера, истечение state; обновить `github_test.go`.

### WP6. Redis rate limiter fail-closed (Medium)
- Добавить в секцию `web/ratelimit/redis` флаг `fail_closed` (по умолчанию можно сохранить fail-open для доступности, но задокументировать); при `fail_closed` — 503/429 вместо пропуска.
- Тест на поведение при недоступном Redis; обновить README/доки.

### WP7. Web-hardening (Medium/Low)
- **CSP:** добавить opt-in `SecurityHeadersCSP(policy)`/секцию `flecta.http.csp`; не включать по умолчанию для HTML (breaking), но документировать, что аудит W-03 «CSP есть» — неверен. Тест на заголовок.
- **`max_header_bytes`:** дефолт 64 КиБ вместо 1 МиБ (`web/server.go:58,101`), обновить `TestServerConfigDefaults`.
- **`/metrics`:** опциональный guard (CIDR/token) или документированный внутренний listener; при `enabled=true` без guard — предупреждение на старте. Тест.
- **Path-параметры:** нормализовать/отклонять `.`/`..`/пустые сегменты в `Router.ServeHTTP` (или `CleanPathParam`), тесты на traversal.
- **Upload:** `MaxTotalBytes` на форму; документировать, что `Content-Type` — недоверенный (allowlist ≠ проверка содержимого); проверка порядка `MaxBodyBytes` vs `MaxUploadBytes`.
- **Static:** `os.Stat(dir)` при регистрации, ошибка вместо молчаливого 404 (`web/router.go:253-275`).
- **AccessLog:** опциональное маскирование чувствительных префиксов path.
- **OpenAPI:** warning/опция при генерации без `securitySchemes`.
- **CORS:** предупреждение при wildcard-поддомене (`*.example.com`) и credentials; не менять дефолт (CORS выключен).
- **SSE/WS:** зафиксировать в доках, что `Recover` не перепишет уже начатый ответ; добавить тест на панику после старта потока.
- **`__Host-`/cookies:** не менять дефолт (осознанно), но задокументировать.

### WP8. Новые модули без аудита (Medium)
Проверить и покрыть тестами/fuzz: `flags/`, `audit/` (не логировать PII/секреты, redaction), `auth/apikey/` (hash-only/constant-time — проверить, не светить ключ), `web/sse/broker.go`, `web/websocket/hub.go` (slow-client, Close, Last-Event-ID), `internal/cli/gen_*.go` (path-traversal/перезапись при генерации, безопасные шаблоны: http→https, cookie+CSRF, CORS, metrics/pprof off).
- Достаточно: ревью + регрессионные тесты на найденные дефекты; зафиксировать результаты в отчёте.

### WP9. Fuzz и тесты (P1 процесса)
- Добавить цели из `assets/fuzz-targets.md` (P1): `web` router patterns, `web/bind` JSON, `auth/jwt.Verify`, `auth/oidc` claims/state, `auth/oidc/dpop.Verify`, `db/qb` identifiers, `web/upload` SafeName/multipart, `web/cors` origin parser, `web/sse` writer, `config` placeholders, `httpc` URL join, `web` trusted hosts.
- Seed corpus в `testdata/fuzz/...`; smoke `-fuzztime=10s` на цель; падения — чинить как баги фреймворка с регрессионным тестом.
- `test-suite.ps1 -Race`, `-Integration` (при заданных `FLECTA_TEST_*`); закрыть провалы покрытия: `db`, `db/mongo`, `inbox`, `internal/cli/gen_*`, без тестов остаются только примеры — либо тесты, либо осознанное исключение в отчёте.

### WP10. Производительность (P2)
- Baseline уже снят; после изменений — `bench-baseline.ps1 -Label after`, `benchstat` по затронутым hot path (router/middleware/gates/bind/ratelimit/JWT). Регрессия >5–10% (p<0.05) — revert/оптимизация.
- Бюджеты allocs/op зафиксировать в `references/05-performance.md`/BENCHMARKS.md; не ломать API ради микрооптимизаций.

### WP11. Синхронизация документации и аудита (P1)
- `SECURITY_AUDIT.md` §7.2/§8 привести к коду:
  - W-03: CSP **отсутствует** (не «реализован»);
  - R-01/P-01…P-03: в коде TLS/клампы уже есть — статусы обновить;
  - A-02: cookie disabled by default, CSRF opt-in/warning — переформулировать;
  - **§8 неверно утверждает**: «Kafka plaintext требует allow_plaintext» (в коде нет — WP3) и «httpc абсолютные URL запрещены (allow_absolute_urls)» (в коде нет — WP4);
  - добавить раздел «Закрытие v2.0» с новыми ID/статусами/тестами.
- README/docs/modules/quickstart/observability: актуальные числа (24 модуля, 160+ тестов), security-гарантии, breaking changes.
- `SECURITY.md` — политика раскрытия уязвимостей.

### WP12. Релизный гейт (финал)
```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File "$Skill\scripts\test-suite.ps1" -Root $Root -Race -Integration -FuzzSmoke
powershell -NoProfile -ExecutionPolicy Bypass -File "$Skill\scripts\security-scan.ps1" -Root $Root
powershell -NoProfile -ExecutionPolicy Bypass -File "$Skill\scripts\release-gate.ps1" -Root $Root -Full
```
- Все Critical/High — `FIXED` с тестами; Medium — `FIXED` или `ACCEPTED` с residual risk; Low — backlog.
- Итог: `RELEASE-GATE.md` PASS (WARN допустимы с обоснованием), отчёт `.research/audits/<ts>/REPORT.md` + `FINDINGS.csv`, `HARDENING-REPORT.md` с таблицей «проблема → фикс → тест → breaking → статус».
- Не создавать git-теги/релизы без отдельного разрешения пользователя.

## 3. Таблица приёмки (каждый пункт = фикс + тест)

| # | Проблема | Где | Фикс | Тест | Breaking? |
|---|---|---|---|---|---|
| 1 | cookie+CSRF warning, нет Origin/Referer | `auth/middleware.go` | fail-closed + Origin check | security_test.go | yes |
| 2 | HA logout/refresh не отзывается между репликами | `auth/store.go`, `auth/storeredis` | Redis Revoker + требование | storeredis/security_test | behavior |
| 3 | DPoP replay in-memory default | `auth/oidc/dpop` | обязательный ReplayStore в HA | dpop_test | behavior |
| 4 | Kafka plaintext молча | `broker/kafka/kafka.go` | `AllowPlaintext` + ошибка старта | tls_sasl_test | behavior |
| 5 | httpc абсолютные URL/SSRF | `httpc/client.go` | allowlist/флаг (default false) | httpc_test | behavior |
| 6 | GitHub state только в cookie | `auth/oidc/github` | серверный StateStore | github_test | no |
| 7 | Redis limiter fail-open | `web/ratelimit/redis` | опция fail_closed + доки | redis_test | no |
| 8 | CSP отсутствует (аудит врёт) | `web/middleware.go` | opt-in CSP + документ | server_test | no |
| 9 | `max_header_bytes` 1 МиБ | `web/server.go` | 64 КиБ | server_test | config default |
| 10 | `/metrics` без guard | `web/metrics` | CIDR/token/док | metrics_test | no |
| 11 | path-параметры без нормализации | `web/router.go` | clean/reject dot-segments | router_test | behavior |
| 12 | upload Content-Type недоверенный, нет MaxTotalBytes | `web/upload.go` | лимит формы + доки | upload_test | no |
| 13 | static dir без проверки | `web/static.go` | `os.Stat` при регистрации | router_test | no |
| 14 | OpenAPI без securitySchemes | `web/openapi` | warning/опция | openapi_test | no |
| 15 | docs/modules: 20 модулей | `docs/modules.md` | 24 + новые модули | — | no |
| 16 | нет go.sum в config/yaml,toml | модули | `go mod tidy` + GOWORK=off build | CI step | no |
| 17 | нет git/LICENSE/CI/CHANGELOG/SECURITY | корень | создать (LICENSE — спросить) | release-gate | no |
| 18 | 0 fuzz-целей | пакеты | цели P1 + smoke | `-FuzzSmoke` | no |
| 19 | нет бюджетов/гейта бенчмарков | `_bench_test.go`, CI | baseline+порог 5–10% | benchstat | no |
| 20 | новые flags/audit/apikey/sse-broker/ws-hub/cli-gen без аудита | модули | ревью+тесты | их *_test.go | no |

## 4. Definition of Done

- [ ] WP0–WP12 закрыты; по каждому — коммит, тест, запись в `HARDENING-REPORT.md`.
- [ ] `git` инициализирован (или пользователь явно отказался → отчёт), LICENSE/SECURITY/CHANGELOG/CI/.gitignore на месте.
- [ ] `doctor.ps1`: FAIL=0; `release-gate.ps1 -Full`: PASS (WARN — с обоснованием).
- [ ] `test-suite.ps1 -Race` зелёный; интеграции при env; fuzz smoke без падений; покрытие критичных пакетов не хуже прежнего.
- [ ] `security-scan.ps1`: `govulncheck` 0 достижимых; gosec/staticcheck — новых HIGH нет (статические ограничения Go1.27 зафиксированы); gitleaks — секретов нет (артефакты исключены).
- [ ] Все заявленные «закрыто» в SECURITY_AUDIT соответствуют коду; ложные утверждения §7.2/§8 исправлены.
- [ ] Breaking changes классифицированы, описаны в CHANGELOG, README/quickstart обновлены.
- [ ] Итоговый отчёт: что исправлено (ID/файл/тест), residual risk+план, perf до/после, как повторить.

## 5. Формат общения

После каждого WP — 3–6 строк: что сделано, какие тесты/сканы, breaking?, что осталось. В конце — сводка таблицей и путь к отчёту. Не объявляй «всё исправлено», если остались Critical/High без явного `ACCEPTED` от пользователя. Начни с preflight, запроса разрешения на `git init`, и плана WP0–WP12 с оценкой времени.
