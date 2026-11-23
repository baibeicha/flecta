# HARDENING-REPORT — flecta v2.0

Дата: 2026-11-23. Режим: fix/test/bench/release. Go 1.27.4, Windows,
workspace из 24 модулей, zero-dep core.

## Итог

| Гейт | Результат |
|---|---|
| `doctor.ps1` | **PASS=26 WARN=1 FAIL=0** (WARN: semgrep не установлен) |
| `test-suite.ps1 -Race -FuzzSmoke` | **все 24 модуля PASS**, 8 fuzz-целей × 10s PASS |
| `security-scan.ps1` (full) | govulncheck 0 достижимых; gitleaks 0; Trivy HIGH/MEDIUM **0**; gosec 30 AST (триаж ниже) |
| `release-gate.ps1 -Full` | **PASS=15 WARN=1 FAIL=0** — гейт пройден |
| Benchstat after/baseline | root +3.3% (шум <5%), db/sqlite −19.8%, cache −4.6%, allocs без изменений |
| Live Docker (Postgres/MySQL/Mongo/Redis/RabbitMQ) | 190/190 PASS, 0 FAIL, 0 SKIP |

Отчёты: `.research/release/2026-11-23-2304/RELEASE-GATE.md`,
`.research/audits/2026-11-23-2300/`, `.research/perf/2026-11-23-2244/`.

## Рабочие пакеты

| WP | Статус | Что сделано | Тесты | Breaking |
|---|---|---|---|---|
| WP0 | Done | git init + снимок, Apache-2.0 LICENSE, SECURITY.md, CHANGELOG, CI, `.golangci.yml`, `.gitleaks.toml`, `.gitignore`; удалены `webapp.exe`/`cover`; go.sum для yaml/toml + tidy; docs 24 модуля | doctor, CI YAML, gitleaks 0 | нет |
| WP1 | Done | cookie-auth без CSRF — ошибка старта (`allow_cookie_without_csrf` opt-out); Origin/Referer second layer; `trusted_origins` | `TestCookieRequiresCSRFOnStartup`, `TestCSRFOriginChecks` | behavior change |
| WP2 | Done | Redis `Revoker`; warning при Redis-store без Revoker; DPoP требует общий ReplayStore при Redis-store (`allow_in_memory_replay` opt-out), jti ≤128, cap 10k | `TestRevoker`, `TestRevokerSharedBetweenInstances`, `TestJTILengthLimit`, `TestDPoPReplayStoreRequiredWithRedis` | behavior change |
| WP3 | Done | Kafka plaintext только с `allow_plaintext: true` | `TestPlaintextRequiresExplicitAllow` | behavior change |
| WP4 | Done | httpc абсолютные URL только с `allow_absolute_urls` + `allowed_hosts`; `ErrAbsoluteURL` | `TestAbsoluteURLRejectedByDefault`, `TestAbsoluteURLAllowlistRejectsForeignHost`, `TestAllowAbsoluteURLsRequiresAllowlist` | breaking |
| WP5 | Done | GitHub OAuth state server-side, одноразовый `StateStore`, cookie = opaque id | `TestMemoryStateStore`, `TestStateReplayRejected` | behavior change |
| WP6 | Done | Redis limiter `fail_closed` (default false, документированный fail-open) | `TestMiddlewareFailClosed` | нет |
| WP7 | Partial | CSP opt-in, `max_header_bytes` 64 КиБ, metrics guard CIDR/token, `StaticE`, `..`→400. Не сделаны: upload MaxTotalBytes, маскирование access-log, OpenAPI securitySchemes warning, CORS subdomain warning, docs для SSE/WS Recover | `TestSecurityHeadersCSP`, `TestEndpointGuard`, `TestStaticEDirValidation`, `TestRouterRejectsDotDotSegments` | behavior change |
| WP8 | Partial | audit redaction секретов; проверены apikey/flags/sse-broker/ws-hub/cli-gen (тесты пакетов). Отдельный аудит CLI path traversal не добавлялся | `TestLoggerRedactsSensitiveMetadata` + пакетные тесты | нет |
| WP9 | Done | 8 fuzz-целей P1, seed corpus, smoke 10s; fuzz нашёл пустые метки Host — исправлено | `go test -fuzz ... -fuzztime=10s` × 8 | нет |
| WP10 | Done | baseline/after, benchstat, бюджеты allocs | `.research/perf/*` | нет |
| WP11 | Done | SECURITY_AUDIT §9, README hardening section, BENCHMARKS after | release-gate docs sync | нет |
| WP12 | Done | полный gate, этот отчёт | 15 PASS / 1 WARN | нет |

## Security

- **Critical/High: 0 открытых.** Trivy HIGH/MEDIUM закрыты обновлением
  `x/crypto` 0.56.0, `go-jose/v4` 4.1.6, `x/net` 0.62.0
  (CVE-2026-56854/56855/78661/78662, CVE-2026-116587).
- **govulncheck:** 0 достижимых по 24 модулям.
- **gitleaks:** 0 (allowlist только для `*_test.go` фикстур).
- **gosec 30:** AST-режим; SSA для generic-методов Go 1.27 ограничен.
  Срабатывания — G304 (пути из конфига), G402 (TLS-конфиг), G115 (конверсии,
  вынесены в `.golangci.yml` после триажа), G101 (тестовые константы). Новых
  HIGH не появилось; полноценный SSA-триаж — после обновления gosec.

## Остаточные риски (осознанно)

1. **HA-отзыв (A-01/A-04, Partial):** `storeredis.Revoker` реализован, но
   приложение обязано передать его в `auth.WithRevoker`; без этого — warning и
   процессный denylist.
2. **DPoP HA (D-01, Partial):** при `store.type=redis` требуется
   `dpop.UseReplayStore(...)`; single-instance может явно включить
   `allow_in_memory_replay`.
3. **WP7/WP8 Partial:** upload `MaxTotalBytes`, маскирование access-log,
   OpenAPI/CORS warnings, SSE/WS Recover docs, отдельный аудит CLI traversal.
4. **Инструменты:** staticcheck не совместим с Go 1.27 generics
   (неблокирующий шаг CI); semgrep не установлен.
5. **Интеграции:** требуют `FLECTA_TEST_*`; живой Docker-прогон выполнен
   отдельно (190/190) и в CI не входит.
6. **Релиз:** теги/публикация не создавались; `replace` в подмодулях остаётся
   (pre-1.0).

## Воспроизведение

```powershell
$Skill = 'D:\go\flecta\.dsh\skills\flecta-hardening'
powershell -NoProfile -ExecutionPolicy Bypass -File "$Skill\scripts\test-suite.ps1" -Root D:\go\flecta -Race -FuzzSmoke
powershell -NoProfile -ExecutionPolicy Bypass -File "$Skill\scripts\security-scan.ps1" -Root D:\go\flecta
powershell -NoProfile -ExecutionPolicy Bypass -File "$Skill\scripts\release-gate.ps1" -Root D:\go\flecta -Full
```

## Коммиты

18 коммитов от `5302b60` (снимок) до `32d18a9` (CI fuzz); каждый WP — отдельный
коммит с тестом. `git log --oneline` для полного списка.
