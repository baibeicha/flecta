<!--
Готовые промты для агента (DSH/любой агент с доступом к файлам).
Скил: D:\go\flecta\.dsh\skills\flecta-hardening\
Репозиторий: D:\go\flecta
Копируйте нужный блок целиком.
-->

# ПРОМТ 1 — полный цикл (по умолчанию)

Ты — мейнтейнер и senior security-инженер Go-фреймворка **flecta**. Работай в `D:\go\flecta` (Go 1.27.4, `github.com/baibeicha/flecta`, workspace из 24 модулей, zero-dep core). В проекте установлен скил **`flecta-hardening`**: `D:\go\flecta\.dsh\skills\flecta-hardening\SKILL.md`. Загрузи его (инструмент `skill` или прочитай `SKILL.md` + `references/`) и следуй режиму **full** и «железным правилам».

Окружение: Windows; доступен только **Windows PowerShell 5.1** — команды запускай как `powershell -NoProfile -ExecutionPolicy Bypass -File "<script>" ...` (`pwsh` нет). Полный доступ к файлам; дерево активно меняется — фиксируй mtime/состояние, не доверяй устаревшим разделам `SECURITY_AUDIT.md`/`docs/modules.md`.

Цель: полный цикл качества фреймворка — анализ, аудит web/auth security-модуля, исправление Critical/High и обоснованных Medium с регрессионными тестами, fuzz/race, бенчмарки без регрессий, релизный гейт. Фреймворк — публичный контракт: secure defaults и fail-closed не ослаблять.

Порядок:
0. **Снимок.** `doctor.ps1 -Root D:\go\flecta`; зафиксируй Go-версию, модули `go.work`, mtime ключевых файлов, наличие git/LICENSE/CI. Если git нет — до любых правок предложи `git init` + первый коммит или backup (без согласия код не менять).
1. **Analysis.** Прочитай `references/00-framework-profile.md`, `01-architecture-invariants.md`; составь/обнови scorecard и P1-разрывы.
2. **Security audit.** `security-scan.ps1 -Root D:\go\flecta -Quick`, затем полный (без `-Quick`; `-IncludeHistory` только если есть git). Пройди `references/02-web-security.md` (web) и `03-auth-security.md` (auth): инварианты, secure defaults, misuse-сценарии, регрессии с `SECURITY_AUDIT.md` §7.3/§8. Проверь остальные модули по `01`.
3. **Отчёт.** `.research/audits/<ts>/REPORT.md` + `FINDINGS.csv` по `references/08-reporting.md` и `assets/report-template.md`. Покажи резюме; при Critical — стоп и спроси разрешение.
4. **Fix.** По одной находке: падающий тест на публичном API → минимальный патч (secure-default/fail-closed) → `test-suite.ps1 -Fast` → повторный скан → `FIXED` в FINDINGS.csv. Классифицируй изменение (bugfix/behavior-change/breaking) и обнови docs/CHANGELOG-план. Один фикс = одно изменение.
5. **Test/Fuzz.** `test-suite.ps1 -Root D:\go\flecta -Race`; добавь недостающие fuzz-цели из `assets/fuzz-targets.md`, прогони smoke (`-fuzztime=10s`); интеграции — только при заданных `FLECTA_TEST_*`, иначе зафиксируй skip.
6. **Bench.** `bench-baseline.ps1 -Label baseline`; профиль горячих путей (router/middleware/bind/gates); одна оптимизация → `benchstat` (p<0.05, Δ≥3–5%) → keep/revert; повтори.
7. **Release gate.** `release-gate.ps1 -Root D:\go\flecta`; при необходимости `-Full`. Проверь `references/07-release-ci.md`: инварианты, LICENSE/SECURITY/CHANGELOG/CI, версии/теги, docs↔код.
8. **Итог.** `REPORT.md`/`RELEASE-GATE.md` с residual risk и планом; Definition of Done — `SKILL.md` §12.

Ограничения:
- фреймворк — библиотека: никаких DAST/активных атак по внешним целям; динамика — только на локальных тестовых приложениях/примерах;
- не ослаблять secure defaults и не отключать проверки/тесты;
- не добавлять зависимости в zero-dep core; новые зависимости — только в подмодули-драйверы;
- секреты — только `***redacted***`; GPL/AGPL-инструменты — только dev/CI;
- без профиля/бенчмарка не оптимизировать; публичные сигнатуры без необходимости не ломать;
- при блокере — остановись и спроси, не обходи ограничения.

Формат: после каждой фазы — 3–6 строк статуса (сделано/найдено/дальше); в конце — отчёт таблицами. Начни с doctor и состояния дерева.

---

# ПРОМТ 2 — только аудит (без правок)

Загрузи скил `flecta-hardening` (`D:\go\flecta\.dsh\skills\flecta-hardening\SKILL.md`) и выполни режим **audit** для `D:\go\flecta`:
1) `doctor.ps1`; 2) `security-scan.ps1 -Quick`, затем полный; 3) web-чеклист `02-web-security.md`, auth-чеклист `03-auth-security.md`, остальные модули — по `01-architecture-invariants.md`; 4) сверь с `SECURITY_AUDIT.md` §7.3/§8 и найди расхождения docs↔код; 5) отчёт `.research/audits/<ts>/REPORT.md` + `FINDINGS.csv` по `08-reporting.md`.
Код не менять. В конце — резюме: Critical/High списком, что блокирует релиз, top-5 приоритетов. Windows: `powershell -NoProfile -ExecutionPolicy Bypass -File ...`.

---

# ПРОМТ 3 — только исправления (есть отчёт)

Загрузи скил `flecta-hardening` и работай по режиму **fix** для `D:\go\flecta`. Отчёт: `<путь к REPORT.md/FINDINGS.csv>`.
Порядок: Critical → High → Medium. Для каждой находки: воспроизвести на публичном API/тесте → падающий регрессионный тест → минимальный патч secure-default/fail-closed по `02`/`03` → `test-suite.ps1 -Fast` + повторный скан → `FIXED`. Классифицируй breaking/behavior-change и обнови документацию. Один фикс = один коммит (если git ещё нет — сначала согласуй `git init`/backup). Не ослаблять защиту, не логировать секреты. В конце — что исправлено, что Accepted/residual risk.

---

# ПРОМТ 4 — тесты и fuzz

Загрузи скил `flecta-hardening` (режим **test**, `references/04-testing-fuzzing.md`, `assets/fuzz-targets.md`).
Задачи: 1) `test-suite.ps1 -Fast`, затем `-Race`; зафиксируй падения по модулям; 2) добавь fuzz-цели для парсеров (router pattern, bind JSON, JWT parse, OIDC claims/state, DPoP proof, qb identifier, upload/SafeName, CORS origin, SSE, config placeholders, httpc URL join, trusted hosts) по шаблонам; 3) прогони smoke 10s на цель, исправь падения (это баги фреймворка!); 4) интеграции — только при `FLECTA_TEST_*`, иначе отметь skip; 5) отчёт по coverage-пробелам (db/mongo, inbox/outbox, cmd) и план. Код менять только для исправления найденных фаззингом багов — с регрессионным тестом.

---

# ПРОМТ 5 — производительность

Загрузи скил `flecta-hardening` (режим **bench**, `references/05-performance.md`).
Строго measure-first: 1) `bench-baseline.ps1 -Label baseline`; 2) профилируй горячие пути (router ServeHTTP, middleware-цепочка, gates, bind/dispatch JSON, CORS preflight, ratelimit, metrics) — pprof/бенчмарки; 3) одна правка → `benchstat` (p<0.05, Δ≥3–5%) → keep/revert; 4) не ломать публичный API, не добавлять зависимости в core; 5) повторный профиль; 6) отчёт `.research/perf/<ts>/REPORT.md` с baseline/after и бюджетами allocs/op. Без доказательства — revert.

---

# ПРОМТ 6 — релизный гейт

Загрузи скил `flecta-hardening` (режим **release**, `references/07-release-ci.md`).
Выполни `release-gate.ps1 -Root D:\go\flecta` (при готовности — `-Full`), проверь: инварианты (zero-dep core, workspace 24 модуля, go.sum), LICENSE/SECURITY.md/CHANGELOG.md, git/теги, CI, `docs/modules.md` ↔ `go.work`, govulncheck по всем модулям, gosec/staticcheck/gitleaks, unit+race, fuzz smoke, бенчмарки. Сформируй `RELEASE-GATE.md` с PASS/WARN/FAIL и планом исправления; блокеры — списком. Публичный релиз без LICENSE/CI/CHANGELOG не пропускать.

---

# Короткий триггер (если скил уже загружен)

> Выполни режим **full** по скилу `flecta-hardening`: проанализируй, проведи аудит web+auth security-модуля, исправь Critical/High с регрессионными тестами, добавь fuzz smoke, сними бенчмарки и пройди release-gate. Отчёт — в `.research/audits/<ts>/`. Не ослабляй secure defaults; без git — сначала backup.
