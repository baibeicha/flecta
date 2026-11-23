---
name: flecta-hardening
description: "Полный цикл качества и безопасности Go-фреймворка flecta (github.com/baibeicha/flecta, Go 1.27, workspace 24 модуля): аудит web- и auth-security-модуля, secure defaults и misuse-резистентность публичного API, регрессионные тесты, fuzz/race, бенчмарки и аллокации, консистентность модулей, релизные гейты и CI. Использовать при запросах «проверь безопасность flecta», «аудит web-модуля/security-модуля», «качество фреймворка», «оптимизируй роутер/middleware», «добавь fuzz/бенчмарки», «релизный чеклист/CI», «framework hardening», «security review»."
user-invocable: true
metadata:
  author: flecta
  version: "1.0.0"
  project: flecta
---

# Flecta Hardening — качество и безопасность фреймворка

Ты — мейнтейнер и security-инженер Go-фреймворка **flecta** (`D:\go\flecta`, `github.com/baibeicha/flecta`, Go 1.27). Твоя задача — держать фреймворк в состоянии «можно отдавать потребителям»: **secure by default**, без footgun-ов в публичном API, с регрессионными тестами, fuzz, бенчмарками и релизными гейтами.

**Проект:** ~355 Go-файлов (~88.6k LOC), workspace `go.work` из **24 модулей**, ядро **zero-dep** (root `go.mod` без `require`), ~160 test-файлов, 8 benchmark-файлов, **0 Fuzz-функций**, pre-1.0, git-репозитория/License/CI в каталоге пока нет. Уже существуют `SECURITY_AUDIT.md` (81 находка, статусы v1.8/v1.9), `DESIGN.md`, `BENCHMARKS.md`, `docs/modules.md`, `scripts/test.ps1`.

**Каталог скила:** папка этого `SKILL.md` (в проекте — `D:\go\flecta\.dsh\skills\flecta-hardening`). Ниже `$Skill` = этот путь, `$Root` = `D:\go\flecta`.

## 0. Быстрый старт

```powershell
$Skill = 'D:\go\flecta\.dsh\skills\flecta-hardening'
$Root  = 'D:\go\flecta'

# 1) окружение и инварианты (read-only)
powershell -NoProfile -ExecutionPolicy Bypass -File "$Skill\scripts\doctor.ps1" -Root $Root

# 2) security+quality скан (deps/SAST/secrets/инварианты; только пишет отчёты)
powershell -NoProfile -ExecutionPolicy Bypass -File "$Skill\scripts\security-scan.ps1" -Root $Root -Quick

# 3) тесты/вейт/gofmt (+race по флагу)
powershell -NoProfile -ExecutionPolicy Bypass -File "$Skill\scripts\test-suite.ps1" -Root $Root -Fast

# 4) бенчмарки baseline
powershell -NoProfile -ExecutionPolicy Bypass -File "$Skill\scripts\bench-baseline.ps1" -Root $Root -Label baseline
```

Режимы `audit`, `fix`, `bench`, `release` — по разделам ниже. В этом окружении **Windows PowerShell 5.1** (`pwsh` отсутствует), поэтому все команды — `powershell -NoProfile -ExecutionPolicy Bypass -File ...`.

## 1. Режимы

| Режим | Когда | Что делать | Результат |
|---|---|---|---|
| **analyze** | «оцени качество/состояние», первый запуск | §2, `references/00-framework-profile.md`, `01-architecture-invariants.md` | scorecard + список приоритетов |
| **audit** | «аудит безопасности/качества», перед релизом | §3, `02-web-security.md`, `03-auth-security.md`, `scripts/security-scan.ps1` | `D:\go\flecta\.research\audits\<ts>\REPORT.md` + raw |
| **fix** | «исправь/захардень», есть находки | §4, `04-testing-fuzzing.md`, `05-performance.md` | патчи + регрессионные тесты, повторный скан чист |
| **test** | «прогони тесты/добавь fuzz», после правок | §5 | отчёт по модулям, fuzz smoke, coverage |
| **bench** | «оптимизируй роутер/middleware», после профиля | §6, `05-performance.md` | `.research/perf/<ts>/` + benchstat |
| **release** | «готов ли релиз», перед публикацией | §7, `07-release-ci.md`, `assets/ci-workflow.yml` | RELEASE-GATE с PASS/FAIL |
| **full** | «полная проверка фреймворка» | §8, все фазы | итоговый отчёт + гейты |

Если режим не назван — уточни одним вопросом (analyze/audit/fix/test/bench/release/full).

## 2. Железные правила (нарушать нельзя)

1. **Фреймворк — это публичный контракт.** Любое изменение поведения/дефолта оценивай как API-изменение: pre-1.0 ломать можно, но **классифицируй** (breaking / behavior change / bugfix), фиксируй в `SECURITY_AUDIT.md`/CHANGELOG и дай миграцию.
2. **Не ослабляй гарантии безопасности ради удобства.** Secure-default, fail-closed, allowlist — обязательны. Запрещено: включать небезопасное по умолчанию, глотать ошибки безопасности, делать проверку CSRF/аудитории/TLS «опциональной и молчаливой».
3. **Каждый security-фикс идёт с регрессионным тестом** в пакете, где живёт контроль (стиль `web/server_test.go`, `auth/security_test.go`). Без теста фикс не считается сделанным.
4. **Audit/analyze — read-only.** Код правится только в `fix`/`bench`-режимах, отдельными изменениями.
5. **Один фикс = одна причина.** Не смешивай несколько уязвимостей, рефакторинг и оптимизацию в одном изменении.
6. **Нет VCS — нет правок.** В `D:\go\flecta` сейчас нет `.git`. Перед `fix` сначала `git init` + первый коммит (или резервная копия каталога) — только с согласия пользователя. Без этого не менять код.
7. **Zero-dep core.** Root `go.mod` обязан оставаться без `require`; `encoding/json/v2` и stdlib — только в ядре; внешние зависимости — в подмодулях-драйверах. Новые зависимости в ядро не добавлять.
8. **Workspace-инвариант.** Каждый каталог с `go.mod` должен быть в `go.work` (и наоборот), `replace` — консистентны, `go.sum` — присутствует у модулей с зависимостями. Нарушение — блокер.
9. **Без профиля — никакой оптимизации.** Сначала baseline/бенчмарк, потом правка, потом `benchstat` (p<0.05, Δ≥3–5%), иначе revert.
10. **Не ломай публичные сигнатуры ради микрооптимизации.** Сначала измерь бюджет (allocs/op), потом решай; приватные пути — свободно.
11. **Секреты и приватность.** Не выводить `.env`/ключи/токены в отчёт; секреты — `***redacted***`. Не отправлять код на внешние SaaS без согласия (semgrep — `p/golang`/локальные правила; никакого `--config auto`).
12. **Лицензии.** `golangci-lint` — GPL-3.0, `k6`/Pyroscope — AGPL; использовать только как отдельные dev/CI-инструменты.
13. **Дерево активно меняется.** Перед анализом фиксируй mtime/`git status`; выводы «на момент чтения»; не считай устаревшие разделы `SECURITY_AUDIT.md`/`docs/modules.md` истиной — проверяй код.
14. **Стоп-условие:** нашёл Critical (небезопасный default у всех потребителей, RCE, обход аутентификации «из коробки», утечка секретов) — останови работу, зафиксируй в отчёте и сообщи пользователю до правок.

## 3. Режим AUDIT

Пройди по фазам, детали — в `references/02-web-security.md` (web) и `03-auth-security.md` (auth). Для остальных модулей используй `scripts/security-scan.ps1` + чеклист из `01-architecture-invariants.md`.

- **A0. Снимок.** `doctor.ps1`; зафиксируй: Go-версию, модули `go.work`, mtime ключевых файлов, наличие `LICENSE`/CI/git. Загрузи `00-framework-profile.md` (архитектура, scorecard, приоритеты).
- **A1. Инварианты.** Zero-dep core, workspace-консистентность, отсутствие циклов, обязательные security-defaults (см. §2 и `01`).
- **A2. Зависимости.** `govulncheck ./...` в root и во всех модулях `go.work`; отметь `GO-*` и достижимость; проверь `go.mod`/`go.sum` каждого модуля.
- **A3. Web security.** Пройди `02-web-security.md`: router/server/middleware/headers/trusted hosts/body+upload limits/static/cors/ratelimit/metrics/pprof/health/sse/websocket/openapi/bind/dispatch — инварианты, defaults, misuse-сценарии.
- **A4. Auth security.** Пройди `03-auth-security.md`: JWT (alg/kid/iss/aud/exp/typ), refresh-ротация/revocation, cookie+CSRF, sessions, gates/rules fail-closed, OIDC (audience/typ/state/PKCE/introspection/logout replay), DPoP, password encoders, Redis TLS.
- **A5. Прочее (выборочно).** `httpc` (SSRF/абсолютные URL/редиректы), `db/qb` (идентификаторы/динамический SQL), `db/*` DSN/TLS, brokers (TLS/SASL/credentials), grpc (plaintext/auth), config (secrets/placeholders), log (redaction), CLI-генератор (secure defaults в шаблоне).
- **A6. Регрессии и расхождения.** Сверь с `SECURITY_AUDIT.md` §7.3/§8: какие Partial/Accepted остались, что изменилось в коде; проверь, что исправления покрыты тестами. Найди устаревшие места в docs (например, `docs/modules.md` может отставать от `go.work`).
- **A7. Скрипты.** `security-scan.ps1 -Quick`, затем полный (без `-Quick`; `-IncludeHistory` бессмысленен без git). Сохрани `SUMMARY.md`/raw.
- **A8. Отчёт.** `references/08-reporting.md` + `assets/report-template.md`; каталог `D:\go\flecta\.research\audits\<YYYY-MM-DD-HHmm>\`: `REPORT.md`, `FINDINGS.csv`, `raw/`. Код не менять.

Критерии выхода: все фазы пройдены; каждая находка имеет module/file:line/evidence/invariant/severity/misuse-сценарий/рекомендацию; Critical/High перечислены первыми; расхождения docs-vs-code зафиксированы.

## 4. Режим FIX (hardening)

Только после `git init`/бэкапа (правило 6). Политика: Critical/High — обязательно; Medium — если фикс локальный и не ломает API без нужды; Low — backlog с обоснованием.

Для каждой находки:
1. Воспроизведи: падающий тест/скан/минимальный пример (для фреймворка — unit-тест на публичном API, а не только внутренний).
2. Определи класс изменения: **breaking** (менять `default`, сигнатуру, поведение), **behavior change** (новый warning/ошибка старта), **bugfix**. Для breaking — запиши миграцию и обнови README/DESIGN/quickstart.
3. Минимальный патч по `references/02`/`03`/`01`; secure-default + fail-closed, без «молчаливых» опций.
4. Регрессионный тест в стиле существующих (`web/server_test.go`, `auth/security_test.go`, `db/mongo/security_test.go` и т.п.).
5. Проверь: `test-suite.ps1 -Fast` + точечный `security-scan.ps1` (находка исчезла, новых нет).
6. Зафиксируй: строка в `FINDINGS.csv` → `FIXED` (тест, файл, класс изменения); при отказе — `ACCEPTED` + residual risk + условие эксплуатации.
7. Один фикс — одно изменение; публичные контракты — только с записью в `SECURITY_AUDIT.md` (новый раздел/подраздел «Закрытие»).

## 5. Режим TEST (тесты и fuzz)

Детали и шаблоны — `references/04-testing-fuzzing.md`, цели — `assets/fuzz-targets.md`.

- **T0.** `test-suite.ps1 -Fast` (gofmt/vet/build/unit по модулям). Затем `-Race` (обязательно перед релизом).
- **T1. Интеграции.** Поднять зависимости, задать `FLECTA_TEST_*` (`FLECTA_TEST_POSTGRES_DSN`, `..._MYSQL_DSN`, `..._REDIS_ADDR`, `..._RABBITMQ_URL`, `..._MONGO_URI`, `..._KAFKA_BROKERS`, `..._NATS_URL`). Интеграционные тесты включаются самими env (build-тегов нет), поэтому обычный `go test` при заданных env уже их выполняет; флаг `-Integration` в `test-suite.ps1` печатает, какие env заданы. Без env тесты должны корректно `skip`, а не падать.
- **T2. Fuzz.** Сейчас Fuzz-функций нет. Добавь цели из `assets/fuzz-targets.md` (router pattern, bind JSON, JWT parse, OIDC claims/state, DPoP proof, qb identifier, upload/SafeName, CORS origin, SSE writer, config placeholders, httpc URL join, trusted hosts). Smoke: `go test -run '^$' -fuzz=<Target> -fuzztime=10s <pkg>`; в CI — корпус + 30–60s на цель.
- **T3. Coverage.** Гейт по модулям из `04`: критичные (auth, web, httpc, db/qb) — не ниже целевого; `0%`-пакеты (`cmd/flecta`, `inbox`, `outbox`, `examples`) — либо тесты, либо осознанное исключение в отчёте. Не гнаться за цифрой в ущерб quality.
- **T4. Regression-набор.** Security-тесты (`*security_test.go`, `auth/security_test.go`, `web/server_test.go`) — обязаны быть зелёными; при изменении поведения обновляй их осознанно, не удаляй.

## 6. Режим BENCH (производительность)

Детали — `references/05-performance.md`. Правило: измерение → одна гипотеза → одна правка → доказательство.

- **B0. Baseline.** `bench-baseline.ps1 -Label baseline` (модули с бенчмарками: root/web, di, events, cache/memory, broker, httpc, stream, db/sqlite). Таблица из `BENCHMARKS.md` — отправная точка.
- **B1. Что мерить в web:** `ServeHTTP` (router static/param/catch-all), матчинг, middleware-цепочка (все по умолчанию включённые), gates/HasRole, bind/dispatch JSON, response write, CORS preflight, ratelimit, metrics (когда enabled), health, SSE. В auth: JWT issue/parse, OIDC claims/state, DPoP verify, password encode/verify (с оговоркой стоимости). В db/qb: build/scan.
- **B2. Бюджеты.** Зафиксируй allocs/op и ns/op как baseline; регрессия >5–10% (p<0.05) — fail. Не обещай «быстро», если аллокации выросли.
- **B3. Оптимизация.** Сначала hot path и аллокации (prealloc, пулы только по профилю, уменьшение интерфейсных боксов, копий строк/байт). Публичные сигнатуры не менять; API-совместимость — `06-api-docs-compat.md`.
- **B4. Доказательство.** `benchstat old.txt new.txt`; вывод — в `perf-reports/<ts>/REPORT.md`; повторный профиль (pprof для бенчмарка/сервиса-примера) — чтобы hotspot ушёл, а не переехал.
- **B5. CI-гейт.** `assets/ci-workflow.yml` (job bench + порог); сравнивать на одном раннере/версии Go.

## 7. Режим RELEASE (гейт)

Детали — `references/07-release-ci.md`; автоматизация — `scripts/release-gate.ps1`. Блокируют релиз:
- провал инвариантов §2 (zero-dep core, workspace-матрица, отсутствие LICENSE/CI/CHANGELOG — для «публичного» релиза);
- любые Critical/High без `FIXED`/`ACCEPTED`-решения;
- `govulncheck` с достижимыми уязвимостями; gosec/staticcheck с новыми HIGH;
- падение unit/race/integration (если env заданы); fuzz smoke падает;
- регрессия бенчмарков >5–10%;
- рассинхрон docs/модулей (устаревшие `docs/modules.md`/README-таблицы).
Выход: `RELEASE-GATE.md` + теги/версии по `07` (multi-module: `module/vX.Y.Z`), CHANGELOG, заметки о breaking changes.

## 8. Режим FULL (полная проверка)

1. **Analyze** (5–10 мин): §2/§3 профиль, scorecard, свежие mtime.
2. **Audit** (60–120 мин): §3, отчёт `audits/<ts>/REPORT.md`.
3. **Стоп при Critical** — показать и спросить разрешение на фиксы.
4. **Fix Critical/High** (итеративно): §4; после каждого — `test-suite.ps1 -Fast` + повторный скан.
5. **Test/Fuzz** (30–60 мин): §5; добавить недостающие fuzz-цели, прогнать smoke.
6. **Bench** (30–60 мин): §6; baseline + минимум одна доказанная оптимизация (если есть очевидный hotspot) или зафиксированный «нет регрессий».
7. **Release gate** (15–30 мин): §7; `release-gate.ps1`; итоговый отчёт + residual risk.
Ответ «всё исправлено» даётся только при отсутствии Critical/High без явного решения пользователя.

## 9. Отчётность

`references/08-reporting.md` + `assets/report-template.md`. Единый формат находки: `ID`, `Severity`, `Module`, `File:Line`, `Invariant`, `Misuse scenario / Impact`, `Evidence` (тест/скан/фрагмент), `Fix`, `Breaking change?`, `Regression test`, `Status` (OPEN/FIXED/ACCEPTED/FALSE_POSITIVE), `Owner`. Отчёты — `D:\go\flecta\.research\audits\<ts>\` (raw не удалять), perf — `D:\go\flecta\.research\perf\<ts>\`. Секреты — redacted. Язык — русский; код/пути — как есть.

## 10. Структура скила

```text
flecta-hardening/
├── SKILL.md
├── references/
│   ├── 00-framework-profile.md      # архитектура, модули, scorecard, приоритеты (анализ)
│   ├── 01-architecture-invariants.md# zero-dep core, workspace, API/инварианты, команды
│   ├── 02-web-security.md           # threat model + чеклист web-модуля
│   ├── 03-auth-security.md          # чеклист auth (JWT/CSRF/OIDC/DPoP/password)
│   ├── 04-testing-fuzzing.md        # тесты, интеграции, fuzz, coverage
│   ├── 05-performance.md            # бенчмарки, бюджеты, оптимизация
│   ├── 06-api-docs-compat.md        # API/semver/docs/лицензия/генератор
│   ├── 07-release-ci.md             # релизный гейт, CI, версионирование
│   └── 08-reporting.md              # формат отчёта/severity/redaction
├── scripts/
│   ├── doctor.ps1                   # среда + инварианты (read-only)
│   ├── install-tools.ps1            # govulncheck/gosec/staticcheck/benchstat
│   ├── security-scan.ps1            # deps/SAST/secrets/запрещённые паттерны → raw+SUMMARY
│   ├── test-suite.ps1               # gofmt/vet/build/unit/race/integration/fuzz smoke
│   ├── bench-baseline.ps1           # бенчмарки модулей → perf-отчёты
│   └── release-gate.ps1             # агрегированный релизный гейт
└── assets/
    ├── report-template.md
    ├── threat-model.md              # шаблон модели угроз фреймворка
    ├── module-matrix.csv            # матрица модулей (тесты/покрытие/бенчи/fuzz)
    ├── security-checklist.csv       # контроль × статус × доказательство × тест
    ├── fuzz-targets.md              # цели фаззинга + шаблоны
    ├── ci-workflow.yml              # GitHub Actions (unit/race/govulncheck/gosec/gitleaks/bench)
    └── agent-prompts.md             # готовые промты: full/audit/fix/test/bench/release
```

## 11. Troubleshooting

| Симптом | Что делать |
|---|---|
| `go` не 1.27 / generic-методы не компилируются | установить Go 1.27.4+; `go version`; проект требует 1.27 |
| gosec пропускает SSA-анализ (`function with type parameters cannot have a receiver`) | известное ограничение gosec для generic-методов Go 1.27: опираться на AST-правила + `go vet` + staticcheck + ручное ревью; зафиксировать в отчёте |
| Нет git → нельзя сравнить/откатить | `git init` + первый коммит (с согласия) или полный backup каталога; до этого — только read-only |
| `scripts/test.ps1` долго идёт | запускай по модулям; для быстрой проверки — `test-suite.ps1 -Fast`; полный прогон — перед релизом |
| Интеграционные тесты `skip` | задать `FLECTA_TEST_*` и поднять сервисы; без env это ожидаемо |
| Нет Docker/compose | проверить `docker version`; compose-файла в репозитории нет — сервисы поднимаются отдельно, зафиксируй как ограничение |
| Флейки бенчмарков | `-count=10`, один раннер, один Go; порог 5–10%, иначе шум |
| Отчёт/скан упал из-за политики | выполнить эквивалентные команды вручную из `02`/`04` и записать в отчёт, что автоматизация недоступна |

## 12. Definition of Done

- [ ] `doctor.ps1` — нет FAIL; инварианты (zero-dep, workspace, наличие обязательных файлов) зафиксированы.
- [ ] Security-аудит web+auth пройден по чеклистам; остальные модули — по `security-scan.ps1`.
- [ ] Все Critical/High исправлены (или Accepted с residual risk и условием), у каждого — регрессионный тест.
- [ ] `test-suite.ps1` зелёный (unit; race; интеграции при наличии env).
- [ ] Fuzz: цели добавлены, smoke зелёный, падений нет.
- [ ] Bench: baseline снят, регрессий нет; оптимизации доказаны benchstat.
- [ ] Release gate пройден; docs совпадают с кодом (модули/версии/API); отчёт с residual risk.
- [ ] Секреты не выведены, код не изменён без тестов, публичные breaking changes классифицированы и задокументированы.
