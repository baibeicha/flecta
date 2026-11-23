# 06. Публичный API, документация, совместимость и релизные файлы

Рабочая инструкция: как не сломать потребителя flecta, что должно быть в docs/релизе и
как проверять консистентность. Все пути — от `D:\go\flecta`, команды — Windows
PowerShell 5.1. Факты зафиксированы на 2026-11-23 ~16:15; дерево активно меняется —
перед выводами перепроверяй mtime/код.

## 1. Статус проекта и правила pre-1.0

`README.md` (блок «Статус: pre-1.0»): версии модулей и API могут меняться без обратной
совместимости, подмодули подключаются через `replace`. Это значит:

- **Ломать можно, но молча — нельзя.** Классифицируй каждое изменение:
  `breaking` (сигнатура/поведение/дефолт), `behavior change` (новая ошибка/варнинг на
  старте, ужесточение валидации), `bugfix` (в т.ч. security-фикс).
- **Дефолты безопасности не ослабляются** ни в каком релизе (см. `SKILL.md` §2.2).
  Ужесточение дефолта (fail-closed) — это behavior change: опиши в CHANGELOG и дай
  миграцию (например, как явно вернуть старое поведение конфигом).
- **Каждый breaking change** получает: запись в CHANGELOG, обновление README/DESIGN/
  quickstart, миграционную заметку «было → стало → как жить», запись в
  `SECURITY_AUDIT.md` (если это security-класс).
- Пока нет `v1.0.0`, semver-обещаний нет; после 1.0 ломать можно только в major.
  До 1.0 минорная версия `v0.x` = разрешённые breaking changes, патч `v0.x.y` = только
  bugfix/security.

## 2. Мультимодульный semver и теги

В репозитории 24 модуля (`go.work`: корень + 23 подмодуля). Правила Go для
multi-module repo:

| Модуль | Формат тега | Пример |
|---|---|---|
| корневой `github.com/baibeicha/flecta` | `vX.Y.Z` | `v0.1.0` |
| подмодуль `github.com/baibeicha/flecta/auth` | `auth/vX.Y.Z` | `auth/v0.1.0` |
| подмодуль `.../db/sqlite` | `db/sqlite/vX.Y.Z` | `db/sqlite/v0.1.0` |
| подмодуль `.../web/ratelimit/redis` | `web/ratelimit/redis/vX.Y.Z` | — |

Текущее состояние:

- **git-репозитория нет** (`Test-Path .git` = False) → тегов нет, `go get` по версии
  невозможен; единственный способ подключения — `replace` (см. `docs/modules.md`).
- CLI-генератор пишет в `go.mod` нового проекта `github.com/baibeicha/flecta v0.1.0`
  (`internal/cli/new.go:15`, `const DefaultFlectaVersion = "v0.1.0"`; используется в
  `internal/cli/templates.go:22,43`). Это единственная «объявленная» версия — при
  релизе обнови константу и тест `internal/cli/new_test.go:27`.
- В подмодулях — `replace github.com/baibeicha/flecta => ../..`; для потребителя
  `replace` подмодуля игнорируется, ему нужны свои `replace` (документировано в
  `docs/quickstart.md`).

Порядок публикации (когда появится git):

1. `git tag v0.1.0` (корень), затем подмодули: `auth/v0.1.0`, `db/sqlite/v0.1.0`, …
   Теги можно ставить в любом порядке, но `go get` подмодуля требует, чтобы корневой
   тег уже существовал (зависимость по версии).
2. Версии синхронизированы: все модули релизятся одной волной `X.Y.Z`; исключения —
   только осознанно (hotfix драйвера).
3. Проверка: `go list -m -versions github.com/baibeicha/flecta/db/sqlite` на чистой
   машине; `go get ...@vX.Y.Z` в тестовом проекте; сборка `examples/*`.
4. `go.work` не публикуется как версия — он только для разработки внутри репо.

## 3. Deprecation policy

- Помечай `// Deprecated: <причина>, используйте <замена> (удаление не ранее v0.X)`.
- Замена существует **до** объявления deprecation; срок жизни — минимум один минорный
  релиз до удаления; для security — допустим быстрый разрыв с явным предупреждением.
- Не удаляй публичный идентификатор в том же релизе, где объявил deprecated.
- Godoc-предупреждение + строка в CHANGELOG; добавь тест, что замена работает.
- Запрещено «тихо» менять смысл функции без deprecation (например, дефолт TLS,
  поведение `TrustedHosts`, CORS-политику) — это behavior change, а не bugfix.

## 4. Godoc и примеры

- Godoc-комментарий обязателен для каждого экспортируемого идентификатора
  (`// Foo ...`), начиная с имени; у пакетов есть `doc.go` (`web/doc.go`,
  `auth/doc.go`, `auth/oidc/doc.go`, `grpc/doc.go`, `config/vault/doc.go`,
  `config/consul/doc.go`).
- **Example-функций сейчас 0** — это P2-пробел: у публичного фреймворка example —
  часть контракта (godoc показывает их на pkg.go.dev). Минимум для релиза:
  `ExampleRouter`, `ExampleBind` (или handler-форма), `ExampleJWTVerify`,
  `ExampleConfigSecret`, `ExampleCORS`, `ExampleRateLimit`, `ExampleDI`.
  Требования: `// Output:` или компилируемый пример; примеры не должны ходить в сеть.
- Проверка: `go doc -all ./web | Select-String '^func'` (глазами — есть ли описания);
  `go vet` ловит неверный `// Output:`.
- Экспортируемые API, добавленные без godoc, считаются незавершёнными (ревью-блокер).

## 5. Консистентность документации: факты и расхождения (16:15)

Опорные документы: `README.md` (21 KB), `DESIGN.md` (69 KB), `docs/modules.md` (24 KB),
`docs/quickstart.md`, `docs/observability.md`, `SECURITY_AUDIT.md` (109 KB),
`BENCHMARKS.md` (16 KB). Источник правды — код; документы обязаны следовать за ним.

Найденные расхождения (проверяй, не починили ли уже другой агент):

1. **`docs/modules.md` § «Версионирование модулей»** (строки ~296–300): «go.work
   перечисляет **20** модулей» и «модули `config/vault` и `web/ratelimit/redis` в
   `go.work` **не включены** — `scripts/test.ps1` их пропускает». Факт: в `go.work`
   **24** записи (mtime 13:01), включая `config/vault`, `config/consul`,
   `web/ratelimit/redis`, `examples/microservices`; `scripts/test.ps1:5` берёт список
   из `go work edit -json`, т.е. теперь гоняет и их. Документ устарел.
2. **`docs/modules.md` не описывает**: пакет `flags` (root-модуль: convert/enable/
   flags/provider, тесты появились 16:07), пакет `auth/apikey` (apikey/middleware/
   store + тесты 17 KB), отдельный модуль `config/consul`, пример
   `examples/microservices`. Проверка: `Select-String -Path README.md,DESIGN.md,docs\*.md -Pattern 'apikey'`.
3. **`BENCHMARKS.md`**: «Модулей в go.work | 20», 56 пакетов в таблице покрытия —
   фактически 62; нет строк `flags`, `auth/apikey`, `config/vault`, `config/consul`,
   `web/ratelimit/redis`, `examples/microservices`; таблица бенчмарк-файлов
   перечисляет 7 из 8 (`db/sqlite/sqlite_test.go` с `BenchmarkQueryAuto/CustomMapper`
   пропущен). Покрытие дрейфует: `internal/cli` 76.0 → 36.1, `db` 19.0 → 31.0 за
   несколько часов (мой прогон 16:10) — документ нельзя использовать как гейт.
4. **`README.md`**: таблицы модулей не содержат `auth/apikey`, `config/consul`,
   `flags`, `examples/microservices`; список «отдельные Go-модули» (~строка 323)
   неполный. Проверяй диффом: множество `go.work` vs таблицы README/DESIGN.
5. **Известная особенность, задокументированная в `docs/modules.md:224-226`**:
   `web/health` регистрирует секцию `Config[Section]()` без `flecta.Path("health")`,
   поэтому ключи `flecta.health` не применяются. Это bug, а не «фича»: либо добавь
   `Path("health")` (behavior change, тест), либо явно оставь как исключение.
6. **Битые относительные ссылки**: мой скан (16:10) реальных битых ссылок не нашёл;
   ложные срабатывания дают markdown-подобные фрагменты внутри code-спанов
   (`[x](flecta.Path("outbox"))`). Гоняй скан регулярно, но фильтруй inline-code.
7. **`webapp.exe` (15 МБ)** лежит в корне репозитория — артефакт сборки в дереве
   исходников; удалить/в `.gitignore` при `git init`.

Проверка консистентности (PowerShell):

```powershell
$Root='D:\go\flecta'; Set-Location $Root
# модули go.work vs упоминания в docs
$mods = (go work edit -json | ConvertFrom-Json).Use | ForEach-Object { $_.DiskPath }
$mods | ForEach-Object { $p=$_; $hit = Select-String -Path README.md,DESIGN.md,'docs\modules.md' -Pattern ([regex]::Escape($p.Replace('./',''))) -SimpleMatch -ErrorAction SilentlyContinue; if (-not $hit) { "не упомянут: $p" } }
# пакеты без строки в BENCHMARKS.md
$pk = Get-Content BENCHMARKS.md -Encoding UTF8
go list ./... | ForEach-Object { if ($pk -notmatch [regex]::Escape($_)) { "нет в BENCHMARKS: $_" } }
```

## 6. Генератор проектов: secure-by-default шаблон

Что генерирует `internal/cli` (`flecta new` + новые `gen_*` подкоманды, добавлены
16:05–16:07): `go.mod`, `main.go`, `config.yaml`, `Dockerfile`, `README.md`,
`.gitignore`, `Makefile` (`internal/cli/templates.go`).

Уже безопасно по умолчанию:

- `config.yaml` создаётся с правами `0o600` + комментарий «секреты — только через
  `${VAR}`/внешний провайдер» (templates.go:29-32, 98-104); есть регрессионный тест
  S-06 `TestGeneratedConfigIsPrivate` (`internal/cli/security_test.go:15`).
- `Dockerfile`: multi-stage, `CGO_ENABLED=0`, `-trimpath -ldflags="-s -w"`, non-root
  пользователь UID 10001, `COPY --chmod=600 config.yaml` (templates.go:118-149).
- `.gitignore`: `.env`, `config.local.*`, артефакты покрытия.
- `main.go`: web + health + lifecycle (graceful shutdown), без лишних зависимостей.

Пробелы (P2, но для «secure by default» важно):

- Сгенерированный сервер **не включает** `SecurityHeaders`, `TrustedHosts`,
  `BodyLimit`, CORS, rate limit, TLS — потребитель должен догадаться сам. Решение:
  добавить в шаблон безопасный минимум (`web.SecurityHeaders()` глобально,
  `TrustedHosts` опционально из конфига, `BodyLimit` дефолт) и строку в README
  «почему эти middleware включены».
- Генератор создаёт `config.yaml`, но проект без `config/yaml` не читает его
  (описано в README шаблона) — ок как документация, но при `--config yaml` должен
  добавлять зависимость автоматически.
- Нет `.github/workflows`/CI, нет `LICENSE`, нет `CHANGELOG` в шаблоне.
- Новые `gen_module.go`, `gen_client.go`, `gen_migration.go`, `gen.go` (16:05-16:07)
  почти без тестов: покрытие `internal/cli` упало 76.0 → 36.1 (16:10). Для
  генератора, который пишет файлы в чужие проекты, тесты на path-traversal/имя
  проекта/содержимое — обязательны (частично есть `new_test.go`, `security_test.go`).
- Fuzz-цель `FuzzCLIProjectName` (см. `assets/fuzz-targets.md` #21) — дешёвая защита.

## 7. Обязательные релизные файлы

На 2026-11-23 в корне **нет**: `LICENSE`, `NOTICE`, `SECURITY.md`, `CHANGELOG.md`,
`.golangci.yml`, CI-конфига, `.gitignore`, `.git`. `SECURITY_AUDIT.md` — это отчёт
аудита, а не политика раскрытия уязвимостей.

| Файл | Зачем | Минимум содержания | Блокер релиза |
|---|---|---|---|
| `LICENSE` | юридическая ясность для потребителей | выбранная лицензия (решение владельца, не агента) | да |
| `NOTICE` | атрибуция, если требуется лицензией | список third-party (deps подмодулей) | по лицензии |
| `SECURITY.md` | как сообщить об уязвимости | контакт, SLA, scope, supported versions, «не публикуй до фикса» | да |
| `CHANGELOG.md` | история изменений | Keep a Changelog: Added/Changed/Deprecated/Removed/Fixed/Security, breaking — явно | да |
| `.golangci.yml` | единый линт | govet, staticcheck, errcheck, gosec, ineffassign, unused; исключения для examples | желательно |
| CI (`.github/workflows/*.yml`) | гейты | vet+test+race, fuzz smoke, govulncheck, gosec, benchstat | да |
| `.gitignore` | гигиена | `*.exe`, `/app`, coverage, `.env`, локальные конфиги | да |

Секреты: в отчётах/CHANGELOG не выводить значения; в `SECURITY_AUDIT.md` — только
redacted.

## 8. Zero-dep core: инвариант и проверка

- Корневой `go.mod` — `module github.com/baibeicha/flecta`, `go 1.27`, **без `require`**
  (44 байта). Ядро использует только stdlib (включая `encoding/json/v2`) и пакеты
  своего модуля.
- Внешние зависимости — только в подмодулях-драйверах/модулях (`redis/go-redis/v9`,
  `jackc/pgx/v5`, `modernc.org/sqlite`, `franz-go`, `nats.go`, `amqp091-go`,
  `coreos/go-oidc/v3`, `golang.org/x/crypto` и т.д.).
- Проверка:

```powershell
$Root='D:\go\flecta'; Set-Location $Root
Get-Content go.mod                      # require быть не должно
go list -deps -f '{{if not .Standard}}{{.ImportPath}}{{end}}' ./... |
  Where-Object { $_ -and $_ -notmatch '^github.com/baibeicha/flecta' }   # пусто
go vet ./... ; go test -run '^$' ./...  # компиляция ядра
```

- Новые зависимости в ядро **не добавлять**; если очень нужно — обсудить и оформить
  как подмодуль. Нарушение — блокер релиза (см. `01-architecture-invariants.md`).

## 9. Правила добавления модуля-драйвера (ревью-гейт)

Источник: `docs/modules.md` §«Правила добавления драйвера». Чек-лист PR:

- [ ] Отдельный каталог с `go.mod` (`module github.com/baibeicha/flecta/<path>`,
      `go 1.27`), добавлен в `go.work`, есть `replace` на `../..` (и на `../auth`,
      если нужен).
- [ ] Одна из точек расширения ядра: `db.Register`, `config.RegisterDecoder`,
      `auth.RegisterStore`, `db.RegisterObserver`, `cache.RegisterObserver`,
      `httpc.RegisterObserver`, `broker.RegisterObserver`, `grpc.RegisterObserver`,
      `web.RegisterMiddleware` — или реализация готового интерфейса (`broker.Broker`,
      `cache.Cache`).
- [ ] `Enable()` идемпотентен (`sync.Once`), без сети на этапе регистрации; конструктор
      принимает зависимости параметрами (`*db.DB`, `*slog.Logger`, секцию конфига).
- [ ] Секция конфига: тип `<Name>Section`, теги `json`/`default`/`validate`/`config.Secret`,
      путь `flecta.<name>` (или явный `flecta.Path(...)` — исключение `web/health`
      не повторять).
- [ ] Для SQL-драйвера: `Dialect` с корректным `Name()` (влияет на миграции/outbox!),
      контрактный тест `drivertest.Run(t, d)`, интеграционные тесты под `FLECTA_TEST_*`
      + `t.Skip` без env.
- [ ] Покрытие ≥ 70% (security-драйверы ≥ 85%), `go vet`/`go test -race` зелёные,
      `gofmt` чистый.
- [ ] Документация: строка в `docs/modules.md`, `README.md` (таблица модулей),
      `DESIGN.md` (если меняется ядро), пример в `examples/` (по возможности).
- [ ] Версия/тег — в общей волне релиза; `go.sum` закоммичен; лицензия совместима.

## 10. Чек-лист API-совместимости перед релизом

- [ ] `go vet ./...` по всем 24 модулям; `gofmt -l .` пуст.
- [ ] Публичные идентификаторы: godoc-комментарии, нет «голых» экспортов без описания.
- [ ] Минимум по одному Example на критичные пакеты (сейчас 0 — блокер «публичного» релиза).
- [ ] Все breaking changes классифицированы и записаны в CHANGELOG + миграции;
      secure-дефолты не ослаблены.
- [ ] `DefaultFlectaVersion` (internal/cli/new.go:15) = релизной версии; тест обновлён.
- [ ] README/DESIGN/docs/modules/BENCHMARKS соответствуют коду (списки модулей/пакетов,
      покрытие, бенчмарки); нет устаревших «20 модулей»/«вне go.work».
- [ ] LICENSE/SECURITY.md/CHANGELOG/.gitignore/CI на месте; git-теги по формату
      multi-module; `go get` в чистом проекте работает.
- [ ] Инвариант zero-dep core подтверждён (`go list -deps` без внешних импортов).
- [ ] Ретроспектива: найденные расхождения docs↔code закрыты или заведены как задачи
      с владельцем и сроком.
