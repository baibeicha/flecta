# 07. Релизный гейт, CI и версионирование

## 1. Текущее состояние (2026-11-23)

| Артефакт | Статус |
|---|---|
| Git-репозиторий | **Нет** (`D:\go\flecta\.git` отсутствует) → нет истории, diff, тегов, PR-процесса |
| LICENSE / NOTICE | **Нет** — публично распространять фреймворк юридически нельзя |
| CHANGELOG.md | **Нет** |
| SECURITY.md (политика раскрытия уязвимостей) | **Нет** |
| CI (.github/workflows) | **Нет** |
| `.golangci.yml` / линтер-конфиг | **Нет** |
| Версии/теги | Нет; `internal/cli` пишет `v0.1.0`; подмодули в репо — `v0.0.0` + `replace` |
| `go.work` | 24 модуля (root + 23) |
| Документация | README, DESIGN, docs/modules, docs/quickstart, docs/observability, SECURITY_AUDIT, BENCHMARKS — но часть отстаёт от кода |

**Вывод:** до «публичного» релиза обязательны P1: git + LICENSE + CI + CHANGELOG/SECURITY.md. Без этого фреймворк остаётся внутренним прототипом (даже при хорошем коде).

## 2. Что должно быть в репозитории (P1)

1. **Git.** `git init`, `.gitignore` (`*.exe`, `cover`, `.research/`, `.dsh/`? — решить: скил можно оставить в репо, отчёты — нет), первый коммит; далее — ветки/PR.
2. **LICENSE.** Выбрать (MIT/Apache-2.0 — для Go-фреймворка обычно Apache-2.0 с NOTICE); указать в README и `go.mod`? (в Go-модулях лицензия — файлом в корне; подмодули наследуют).
3. **SECURITY.md.** Как сообщать об уязвимостях (приватный канал), поддерживаемые версии, SLA ответа, политика раскрытия, «не создавать публичный issue».
4. **CHANGELOG.md.** Keep a Changelog; на релиз — секции Added/Changed/Deprecated/Removed/Fixed/Security; breaking changes — отдельным блоком с миграцией.
5. **CI** (см. §3 и `assets/ci-workflow.yml`).
6. **Конфиг линтеров** (`.golangci.yml`): enable как минимум `govet`, `staticcheck`, `errcheck`, `ineffassign`, `unused`, `bodyclose`, `rowserrcheck`, `gosec` (с оговоркой про generic), `gocritic`; `exclude` — обоснованно. Помнить: `golangci-lint` — GPL-3.0 (запуск как инструмент ок).
7. **`.gitattributes`/`.editorconfig`** — единые переводы строк/кодировки (Windows-разработка).

## 3. CI (GitHub Actions)

Готовый workflow — `assets/ci-workflow.yml`. Jobs:

1. **unit-test** — матрица по модулям из `go work edit -json`: `gofmt -l`, `go vet`, `go build`, `go test -count=1 ./...`; отдельный job `race` (`go test -race -count=1 ./...`).
2. **security** — `govulncheck ./...` в root и каждом модуле; `gosec` (AST-правила; SSA для Go 1.27 generic-методов ограничен — фиксировать); `staticcheck`; `gitleaks` (нужна история, `fetch-depth: 0`); при наличии — `semgrep` с локальными правилами (без `--config auto`).
3. **quality** — `go test -cover` сводка по модулям; проверка, что нет новых `0%`-пакетов без исключения; проверка консистентности `go.work` ↔ `go.mod`; проверка наличия LICENSE/SECURITY/CHANGELOG (для release-ветки).
4. **bench** (опционально, на стабильном/self-hosted раннере) — baseline на `main`, `benchstat` на PR, порог 5–10%, p<0.05; иначе job flaky.
5. **fuzz** (nightly или PR-smoke) — `go test -run '^$' -fuzz=<Target> -fuzztime=30s <pkg>` для целей из `assets/fuzz-targets.md`; корпус в репо (`testdata/fuzz/...`).
6. **docs** — проверка ссылок в README/DESIGN/docs/*; сверка `docs/modules.md` с `go.work` (скрипт `release-gate.ps1` умеет).

Правила: фиксированная версия Go (1.27.x) и один раннер для bench; кэш модулей; `permissions: contents: read`; секреты не выводить; артефакты сканов — сохранять (SARIF/JSON).

## 4. Версионирование (multi-module)

- **Один репозиторий — много модулей.** Теги по путям: корневой — `v0.2.0`; подмодули — `auth/v0.2.0`, `db/sqlite/v0.2.0`, `web/ratelimit/redis/v0.2.0` и т.д.
- **Pre-1.0:** минорные версии могут ломать API (README фиксирует); но каждое breaking-изменение — в CHANGELOG + миграция. После `v1.0.0` — semver строго.
- **Синхронный релиз:** все модули выпускаются одним набором версий; внутренние зависимости поднимаются на новые теги (в исходниках репо допустимы `replace`, в опубликованных модулях — только реальные версии; проверять `go mod tidy` каждого модуля перед тегом).
- **`replace` — только для разработки.** При публикации приложение не получает `replace`; фреймворк должен обеспечить работоспособность через теги.
- **CLI-генератор:** обновлять `DefaultFlectaVersion` в `internal/cli` при релизе; шаблон проекта — secure-by-default (cookie/CSRF, TLS, trusted hosts, CORS allowlist, metrics off, pprof off, rate limit).

## 5. Релизный чеклист

- [ ] `release-gate.ps1` — PASS (инварианты, тесты, сканы, docs).
- [ ] `test-suite.ps1 -Race -Integration` — зелёный (интеграции при заданных `FLECTA_TEST_*`).
- [ ] Fuzz smoke — зелёный; новые fuzz-цели покрывают изменённые парсеры.
- [ ] Bench: baseline/after, регрессий нет (>5–10% / p<0.05); результаты — в BENCHMARKS.md.
- [ ] `govulncheck` по всем модулям: 0 достижимых уязвимостей; недостижимые — зафиксированы.
- [ ] gosec/staticcheck: новых HIGH нет; известные FP — в отчёте.
- [ ] Security-инварианты: secure defaults не ослаблены; Critical/High закрыты или Accepted с решением.
- [ ] Docs: README/DESIGN/docs/modules/quickstart/observability актуальны; `docs/modules.md` совпадает с `go.work` (24 модуля).
- [ ] SECURITY_AUDIT.md: новый раздел «Закрытие vX» с ID/статусами/тестами.
- [ ] LICENSE/NOTICE/SECURITY.md/CHANGELOG.md на месте; версии в `internal/cli` обновлены.
- [ ] Теги `vX.Y.Z` и `module/vX.Y.Z` созданы; SBOM (опционально: syft) приложен.
- [ ] Анонс/примечания о breaking changes; миграция для приложений.

## 6. Политика безопасности и зависимостей

- **SECURITY.md:** приватный канал (email/security advisory), срок первичного ответа (например, 3 рабочих дня), окно исправления (Critical/High — 30 дней), публичное раскрытие после фикса.
- **Зависимости:** `govulncheck` в CI по каждому модулю; обновление `x/crypto`, `x/net`, драйверов — приоритетно; `go mod tidy` перед коммитом; фиксировать версии в `go.sum`.
- **Инструменты:** gosec/staticcheck — обязательны; semgrep — опционально (локальные правила, без телеметрии); `golangci-lint` — GPL (только dev/CI); SBOM — syft/cyclonedx (опционально).
- **Генератор проектов:** шаблон `internal/cli` не должен генерировать небезопасные дефолты (http, пустой CORS, cookie без CSRF, публичные metrics/pprof, `sslmode=disable`). Проверять в `internal/cli/security_test.go` и в релизном чеклисте.

## 7. Известные ограничения

- `gosec` (dev-сборка) не делает SSA-анализ для generic-методов Go 1.27 — результаты неполные; дополнять `go vet`, `staticcheck`, ручным ревью. Запиши это в отчёт, чтобы не считать «0 находок gosec» доказательством.
- `go test -race` по 24 модулям долгий (десятки минут) — в CI разбивать матрицей, локально гонять затронутые модули + полный прогон перед релизом.
- Compose-файла в репозитории нет: интеграционные тесты требуют внешних сервисов; в CI поднимать сервисы job-сервисами (postgres/mysql/mongo/redis/rabbitmq/kafka/nats) или отдельным compose в CI-каталоге.
- Git отсутствует: до `git init` невозможны корректные «diff-only» гейты и gitleaks по истории.
