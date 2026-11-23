# Аудит безопасности flecta

**Снимок:** рабочее дерево `D:\go\flecta` (git-метаданных в каталоге нет, версия не фиксируется).
**Оговорка о снимке:** дерево изменялось параллельно с аудитом — в нём появились модули `config/vault` и `web/ratelimit/redis`, которых нет в `go.work`. Они **вне охвата** (кроме отдельной врезки 2.12); всё остальное ниже относится к коду, прочитанному 12:27–12:45.
**Модуль:** `github.com/baibeicha/flecta`, `go 1.27`, workspace из 20 модулей (`go.work`).
**Метод:** ручное чтение кода (весь не-тестовый код перечисленных модулей) + `govulncheck ./...` (запущен) + `gosec ./...` (запущен, результаты разобраны ниже).
**Что не делалось:** динамическое тестирование, запуск приложения, fuzz, `go test` (аудит только на чтение).

## Легенда severity

| Уровень | Смысл |
|---|---|
| **Critical** | Есть путь к компрометации без предварительных условий (RCE, обход аутентификации «из коробки», SQLi в дефолтном пути). |
| **High** | Эксплуатация реалистична при типовой конфигурации; последствия — кража учётных данных/сессий, отказ в обслуживании, обход проверки подлинности. |
| **Medium** | Требует дополнительного условия (неверная конфигурация приложения, доступ к сети, «footgun» в API) либо последствия ограничены. |
| **Low** | Защита в глубину, гигиена, утечка метаданных, ложные срабатывания инструментов. |

Записи, где вывод сделан по коду, но требует проверки на сборке/в рантайме, помечены **[needs verification]** с указанием, что именно проверить.

---

## 1. Краткое резюме (топ-5)

1. **SSRF + утечка токена в `httpc`** — `httpc/client.go:224`. Клиент с `base_url` принимает **абсолютный URL** от вызывающего кода и при этом всё равно навешивает заголовки клиента и `Authorization` из `TokenSource` (`httpc/client.go:197-211`). Один вызов `httpc.Get(ctx, c, "http://attacker/")` или путь, собранный из пользовательского ввода, отправляет `Bearer`-токен и API-ключи на произвольный хост. Дополнительно `url.JoinPath` нормализует `..`, поэтому `/../../x` выходит за пределы base-пути (`httpc/client.go:228`).
2. **Refresh-токен = access-токен, без ротации и отзыва** — `auth/routes.go:134-189`. `/auth/refresh` объявлен публичным путём, принимает обычный access-JWT (в т.ч. уже истёкший — `Validate` не вызывается) и выдаёт новый; `iat` нового токена — «сейчас», поэтому окно `IssuedAt + RefreshTTL` сбрасывается на каждом обновлении. Итог: один раз выданный токен можно продлевать **бесконечно**, а stateless-`logout` ничего не отзывает (`auth/routes.go:122-132`).
3. **Cookie-аутентификация без CSRF** — `auth/routes.go:110-118`, `auth/middleware.go:71-84`. CSRF-механизма в проекте нет вообще (грепом по `CSRF|csrf` — только комментарий в github-адаптере). При этом `*CookieSection` содержит `default`-теги, и `config.applyDefaults` **автоматически создаёт указатель** (`config/codec.go:392-398`), поэтому `cfg.Cookie != nil` почти всегда и stateless-логин по умолчанию ставит cookie с JWT. Любой state-changing endpoint, аутентифицируемый cookie, становится CSRF-целью (SameSite=Lax снижает риск для POST, но не убирает его для SameSite=None и для same-site поддоменов).
4. **OIDC resource server: проверка audience отключена по умолчанию** — `auth/oidc/claims.go:67-70`. `audienceMatches` возвращает `true` при `want == ""`, а `Section.Audience` (`auth/oidc/oidc.go:22`) не имеет `validate:"required"`. Любой валидно подписанный IdP токен — включая ID-токены других клиентов того же провайдера — принимается как access-токен.
5. **`/metrics` открыт по умолчанию и имеет неограниченную кардинальность** — `web/metrics/metrics.go:122,725-742`. Реестр монтируется при `metrics.Enable()` (`metrics.go:778-783`), `Enabled` по умолчанию `true`, а лейбл `route` берётся из `r.URL.Path`, если шаблон маршрута недоступен (404/405 идут через `notFoundChain`, `web/router.go:520`). Каждый уникальный путь создаёт новую серию навсегда: `GET /<random>` × 1M → рост памяти и раздутие экспозиции. Плюс сам `/metrics` раскрывает маршруты и нагрузку.

Дополнительно **High** (подробности в таблицах): Kafka в DI-пути принципиально без TLS/SASL (`C-01`), пароль NATS попадает в текст ошибки (`C-02`), `ORDER BY`/идентификаторы интерполируются без валидации (`B-01`).

**Распределение:** Critical — 0, High — 8, Medium — 35, Low — 38. Всего **81** находка (плюс 3 «позитивных» пункта `P-04`, `B-11`, `R-04`, которые не являются находками).

---

## 2. Находки

### 2.1 Auth: JWT, сессии, refresh, cookie, CSRF

| ID | Ур. | `file:line` | Проблема | Правка |
|---|---|---|---|---|
| A-01 | **High** | `auth/routes.go:134-189`, `auth/routes.go:176-182`, `auth/middleware.go:180-213` | Нет отдельного refresh-токена: refresh принимает access-JWT, `Validate` не вызывается (истёкший токен обновляется), `iat` сбрасывается при каждом обновлении → бесконечное продление; в stateful-режиме нет reuse-detection (украденный refresh просто ротируется). | Ввести отдельный тикет: claim `token_use=refresh` (или отдельный signer/aud), проверять `exp`/`aud`/`typ`; хранить `jti` refresh-семейства и при повторном использовании инвалидировать всё семейство; ограничить абсолютный срок жизни сессии (`absolute_ttl`). |
| A-02 | **High** | `auth/routes.go:110-118`, `auth/middleware.go:71-84`, `auth/auth.go:43-50`, `config/codec.go:392-398` | Cookie-аутентификация включена «по умолчанию» (указатель `*CookieSection` автосоздаётся из default-тегов) и CSRF-защиты нет: middleware одинаково принимает токен из `Authorization` и из cookie для любых методов, `Origin`/`Referer` не проверяются. | Добавить CSRF-middleware (double-submit или синхронизатор-токен) для cookie-режима и требовать CSRF-токен на небезопасных методах; либо не выдавать cookie без явного `cookie.enabled: true`; проверять `Origin` на state-changing запросах; для cookie использовать `__Host-`-префикс. |
| A-03 | Medium | `auth/jwt/jwt.go:208-219`, `auth/middleware.go:109` | `Claims.Validate` не проверяет `aud` вообще, а `iss` — только если он присутствует в токене (`c.Issuer != ""`). Токен без `iss` проходит. | Сделать `iss` обязательным для режима stateless, добавить обязательный `audience` в `Section` и проверку `aud` (строгое равенство). |
| A-04 | Medium | `auth/routes.go:122-132` | `logout` в stateless-режиме только чистит cookie: JWT остаётся валидным до `exp`; в stateful — удаляет только текущую сессию, другие сессии субъекта живы. | Для stateless завести deny-list `jti` (Redis) с TTL до `exp`; для stateful — `DeleteBySubject` (или отдельный «logout all»). |
| A-05 | Medium | `auth/middleware.go:170-178`, `auth/rules.go:69-96`, `auth/rules.go:106-121` | Правила fail-open: проверяется только **первое** совпавшее правило, при отсутствии совпадения доступ разрешён; паттерн без `/**` (`/admin`) не покрывает подпути (`/admin/users`) — правило молча не применяется. | Ввести default-deny (`AnyRequest().Authenticated()` обязателен) и предупреждение при старте, если нет ни одного `AnyRequest`; добавить `matchPath` вариант «префикс по умолчанию» или требовать `/**`; логировать несовпавшие правила. |
| A-06 | Medium | `auth/middleware.go:229-239` | `login`/`logout`/`refresh` — `publicPath`, поэтому правила к ним не применяются: нельзя ограничить refresh по IP/роли, logout доступен без аутентификации (CSRF-logout). | Не выводить refresh/logout из-под middleware; вместо этого помечать их «анонимными» только для проверки токена, но прогонять через правила/лимитер. |
| A-07 | Medium | `auth/store.go:148-154`, `auth/jwt/jwt.go:92-96` | Для HS* не проверяется длина/энтропия секрета: `"x"` принимается (`len(k.Secret) == 0` — единственная проверка). | Требовать ≥32 байта (для HS256) и запрещать дефолтные значения; документировать генерацию (`openssl rand -base64 48`). |
| A-08 | Low | `auth/jwt/jwt.go:146-148`, `auth/jwt/jwt.go:186-195` | `kid` пишется в заголовок, но при проверке игнорируется; multi-key/ротация не поддерживаются — смена ключа мгновенно инвалидирует все токены. | Принимать набор ключей (`map[kid]Key`), выбирать по `kid`, отклонять неизвестный `kid`; добавить перекрытие старый/новый ключ. |
| A-09 | Low | `auth/middleware.go:71-79` | Значение `Authorization` без префикса `Bearer ` трактуется как токен (в т.ч. `Basic ...`): заголовок уходит в верификатор и в логи ошибок. | Принимать только `Bearer`, иначе — 401 и не логировать значение. |
| A-10 | Low | `auth/auth.go:250-282`, `auth/middleware.go:241-251` | Cookie: `SameSite=Lax` по умолчанию, `Domain` конфигурируем, нет проверки, что `SameSite=None` только с `Secure`, нет `__Host-`-префикса и `MaxAge`-политики. | Валидировать `same_site=none → secure=true`; при `domain` — предупреждение в лог; по умолчанию `__Host-<name>`. |
| A-11 | Low | `auth/middleware.go:180-192` | При логине старая сессия не инвалидируется (фиксация сессии возможна только через подмену cookie сторонним поддоменом), нет привязки к User-Agent/IP и нет абсолютного TTL — только idle/exp. | Удалять прежний sid при логине, хранить `absolute_expires_at`, опционально — fingerprint (UA) с мягкой проверкой. |
| A-12 | Low | `auth/jwt/jwt.go:212-214` | Если `exp` отсутствует (`ExpiresAt.IsZero()`), проверка срока пропускается — токен без `exp` не истекает. | Считать отсутствующий `exp` ошибкой (`ErrExpired`/`ErrMalformed`) для access-токенов. |

### 2.2 Auth: OIDC

| ID | Ур. | `file:line` | Проблема | Правка |
|---|---|---|---|---|
| O-01 | **High** | `auth/oidc/oidc.go:22`, `auth/oidc/claims.go:67-70`, `auth/oidc/middleware.go:150` | `audience` не обязателен, а `audienceMatches` при пустом ожидании возвращает `true` → audience не проверяется. Принимаются токены, выпущенные IdP для других клиентов/сервисов (в т.ч. ID-токены). | Валидировать `audience` как обязательное для `resource_server: true`; при пустом — ошибка старта. |
| O-02 | Medium | `auth/oidc/middleware.go:139-164` | Нет проверки типа токена (`typ`, `token_use`, `azp`): ID-токен, у которого `aud` совпал с ожидаемым, принимается как access-токен (token confusion). | Проверять `typ`/`token_use` (для Keycloak — `typ=Bearer`), при наличии `azp` — сверять с `client_id`. |
| O-03 | Medium | `auth/oidc/routes.go:131`, `auth/oidc/oidc.go:123-124` | Обмен `code → token` идёт через `oauth2.Exchange(ctx, ...)` без клиента с таймаутом: в контексте нет `oauth2.HTTPClient`, используется `http.DefaultClient` (бесконечный таймаут). Зависший IdP держит горутину/соединение. | Передавать `context.WithValue(ctx, oauth2.HTTPClient, p.http)` (как сделано в GitHub-адаптере, `auth/oidc/github/github.go:252`). |
| O-04 | Medium | `auth/oidc/logout.go:101-129`, `auth/middleware.go:229-239` | Front/back-channel logout — обычные маршруты: если в приложении есть правило `/**` → `Authenticated`, провайдер получит 401 и logout не сработает (отказ в безопасности). Front-channel по GET = CSRF-logout by design. | Добавить эти пути в `publicPath`/отдельный allowlist и защищать их иначе (подпись logout_token уже есть в back-channel); front-channel оставить только POST/iframe и документировать. |
| O-05 | Low | `auth/oidc/logout.go:85-90` | `iat` в logout_token опционален: без него проверка свежести пропускается → старый logout_token можно переигрывать. | Требовать `iat` и `jti`, хранить `jti` в replay-кэше на 5-10 минут. |
| O-06 | Low | `auth/oidc/routes.go:58-97` | State-cookie не подписан и не одноразовый на сервере: защита держится на случайности `state` и HttpOnly; окно 10 минут, cookie не привязана к попытке входа. | Хранить серверную запись `state → {nonce, verifier, created_at, IP/UA}` (Redis) и удалять её при callback; cookie — только идентификатор записи. |
| O-07 | Low | `auth/oidc/oidc.go:42` | `cookie_secure: false` принимается без предупреждения; нет проверки, что `redirect_url` — https (кроме локальной разработки). | Ошибка/варнинг при `cookie_secure=false` вне debug-режима; проверять схему `redirect_url`. |
| O-08 | Low | `auth/oidc/middleware.go:166-199` | Introspection выполняется на каждый запрос без кэша: легитимный трафик превращается в усиление нагрузки на IdP (self-DoS, `introspection` на горячем пути). | Кэш «токен → claims» с TTL = min(exp, 30-60 c) и negative-cache; ограничить конкурентность. |

### 2.3 Auth: GitHub-адаптер

| ID | Ур. | `file:line` | Проблема | Правка |
|---|---|---|---|---|
| G-01 | Medium | `auth/oidc/github/github.go:239-245`, `auth/oidc/github/github.go:305-309` | `state` сравнивается constant-time (хорошо), но не является одноразовым на сервере и cookie удаляется только при успехе: при ошибке (нет code, отказ провайдера) state остаётся валидным до 10 минут → replay/логин-CSRF окно. | Гасить state-cookie в `defer` на всех путях callback; хранить `state → created_at` на сервере (Redis) и удалять при первом использовании. |
| G-02 | Low | `auth/oidc/github/github.go:151-161`, `auth/oidc/github/github.go:252` | Нет PKCE (`code_challenge`), хотя GitHub его поддерживает: при перехвате `code` (referer, логи прокси) его можно обменять. | Добавить S256 PKCE, как в OIDC-контроллере (`auth/oidc/routes.go:80-91`). |
| G-03 | Low | `auth/oidc/github/github.go:232-237` | `error_description` из query без фильтрации попадает в текст ошибки (JSON + логи): отражение пользовательского ввода, log injection переводами строк. | Отдавать фиксированное сообщение, детали — только в лог с экранированием. |
| G-04 | Low | `auth/oidc/github/github.go:57`, `auth/oidc/github/github.go:346-353` | `api_base` допускает `http://`, и туда уходит `Authorization: Bearer <github token>` — при ошибке конфигурации токен уходит в открытом виде. | Требовать https (кроме `localhost`/`127.0.0.1` в debug). |
| G-05 | Low | `auth/oidc/github/github.go:166-171` | Logout доступен по GET → CSRF-logout и «случайный» выход по ссылке/префетчу. | Оставить только POST (+ CSRF-токен), GET — 405. |

### 2.4 Auth: DPoP

| ID | Ур. | `file:line` | Проблема | Правка |
|---|---|---|---|---|
| D-01 | Medium | `auth/oidc/dpop/dpop.go:291-302`, `auth/oidc/dpop/dpop.go:572-592`, `auth/oidc/dpop/dpop.go:277-289` | Replay-кэш по умолчанию in-memory и на инстанс: при нескольких репликах proof можно переиграть на другой реплике. Карта `seen` растёт между sweep'ами (sweep раз в `2*maxAge`), ключ — произвольный `jti` от клиента → память под контролем атакующего в пределах rate limit. | Явно требовать `UseReplayStore` (Redis) в HA-конфигурации (ошибка старта, если не задан), либо ограничить число `jti` и размер `jti`. |
| D-02 | Low | `auth/oidc/middleware.go:120-129` | `htu` для DPoP строится из `Host` и `X-Forwarded-Proto` без проверки доверенности: за прокси значение приходит от клиента, сравнение `htu` становится управляемым. | Использовать `r.URL` + доверенный `trusted_proxies` (уже есть в `web`), либо сконфигурировать внешний base URL и сравнивать с ним. |
| D-03 | Low | `auth/oidc/dpop/dpop.go:504-510` | `ath` проверяется только при непустом `accessToken`: `Verifier.Verify`/`VerifyWithToken("")` тихо отключают привязку proof к токену. | Считать пустой токен ошибкой в серверном пути, отдельный метод `VerifyBinding` для случаев без ath. |

### 2.5 Auth: энкодеры паролей

| ID | Ур. | `file:line` | Проблема | Правка |
|---|---|---|---|---|
| P-01 | Medium | `auth/password/password.go:177-196` | Параметры argon2id (`m`, `t`, `p`) читаются из хэша без верхних границ: `m=4000000` даёт попытку выделить ~4 ГиБ на одну проверку, `m=4294967295` — паника в runtime (makeslice/OOM-kill). Актуально при импорте хэшей из внешней системы или при возможности записи хэша. **[needs verification: кто контролирует содержимое хэша в приложении]** | Клампить `memory ≤ 1-2 ГиБ`, `time ≤ 10`, `threads ≤ 8`; при выходе за границы — `ErrMalformed`; параметры энкодера хранить в конфиге и не доверять хэшу. |
| P-02 | Low | `auth/password/password.go:70-82` | То же для PBKDF2: `iterations` берётся из хэша без верхней границы (хэш с `iter=10^9` = долгая проверка). | Ограничить сверху (например, 10× от конфигурации) и логировать отказ. |
| P-03 | Low | `auth/password/password.go:53-63`, `auth/password/password.go:167-175` | Нет ограничения длины пароля для PBKDF2/argon2 (bcrypt ограничен 72 байтами): пароль в 1 МиБ (лимит тела) обрабатывается на каждой попытке. | Ограничить вход 64-128 байтами (и для логина, и для `Encode`), явно отклонять более длинные. |
| P-04 | — | `auth/password/password.go:55,169`, `:86,196` | **Позитив:** соль из `crypto/rand`, сравнение через `subtle.ConstantTimeCompare`, формат хэша версионирован параметрами. | — |

### 2.6 Web

| ID | Ур. | `file:line` | Проблема | Правка |
|---|---|---|---|---|
| W-01 | **High** | `web/metrics/metrics.go:122`, `web/metrics/metrics.go:725-742`, `web/metrics/metrics.go:778-783`, `web/router.go:520` | `/metrics` включён по умолчанию (`Enabled default:"true"`) и не защищён ничем, кроме правил auth (которых по умолчанию нет). Лейбл `route` = `r.URL.Path`, если шаблон недоступен → 404/405 и произвольные пути создают неудаляемые серии: неограниченный рост памяти и кардинальности. Также раскрываются маршруты и объём трафика. | Считать кардинальность: использовать `web.RoutePattern` (для 404 — фиксированный `<unmatched>`), ввести лимит числа серий на семейство; `Enabled` по умолчанию `false`; закрыть `/metrics` отдельным middleware (allowlist по сети/токену). |
| W-02 | Medium | `web/cors/cors.go:42`, `web/cors/cors.go:87-95`, `web/cors/cors.go:202-232` | CORS-политика по умолчанию — `allowed_origins: ["*"]`; при этом ответ эхом отдаёт origin. Комбинация `*` + credentials запрещена (`:125-127`) — это хорошо. Но дефолт «разрешено всем» опасен для API с токеном в JS. | Дефолт — пустой список (CORS выключен) + ошибка старта, если `allow_credentials` без явных origin. |
| W-03 | Medium | `web/dispatch.go:171-180`, `web/server.go:158-184` | Не выставляется ни один security-заголовок: нет `Strict-Transport-Security`, `X-Content-Type-Options: nosniff`, `Content-Security-Policy`, `X-Frame-Options`/`frame-ancestors`, `Referrer-Policy`. | Добавить встроенный middleware `SecurityHeaders` (HSTS только для TLS) и включить его в цепочку по умолчанию. |
| W-04 | Medium | `web/sse/sse.go:96-128` | `Event.ID`, `Event.Name`, `Data` пишутся в поток без валидации CR/LF: значение с `\n` инжектит дополнительные SSE-поля (`event:`, `retry:`, `data:`), а `Data` с `\r\n` ломает кадрирование. Если ID/имя события содержат пользовательские данные — инъекция в поток клиента. | Запрещать `\n`/`\r` в `ID`/`Name` (ошибка), в `Data` — нормализовать CRLF→LF и разбивать по строкам; ограничить длину полей. |
| W-05 | Medium | `web/upload.go:44-51`, `web/bind.go:44-56` | Загрузка не ограничена по размеру файла, количеству файлов и типу: есть только общий лимит тела (`MaxBodyBytes`, по умолчанию 1 МиБ) и `ParseMultipartForm(8 МиБ)` в памяти. `Upload.Filename` — клиентское имя (Go применяет `filepath.Base`, но `..`/`.` проходит), нет helper'а для безопасного имени. | Добавить `max_file_bytes`, `max_files`, allowlist MIME/расширений; генерировать имя на сервере (UUID) и давать `Upload.SafeName()`; документировать, что `Filename` небезопасен для `filepath.Join`. |
| W-06 | Medium | `web/health/health.go:93-101` | `/readyz` отдаёт `err.Error()` проверок: ошибки драйверов БД/Redis часто содержат DSN, хост, пользователя, иногда пароль. `/healthz` и `/readyz` — публичные маршруты. | Клиенту — `{"status":"unhealthy","failing":"db"}`, детали — только в лог; ограничить `/readyz` внутренней сетью. |
| W-07 | Medium | `web/ratelimit/ratelimit.go:126-147`, `web/ratelimit/ratelimit.go:219-231`, `web/server.go:283-294` | Лимитер in-memory и на инстанс (обходится горизонтальным масштабированием; в дереве параллельно появился `web/ratelimit/redis` вне `go.work` — он закрывает именно эту часть, но не порядок middleware). Провайдеры вставляются **перед** `MWAuth`, поэтому `key_by: subject` никогда не видит principal и молча деградирует до IP; порядок провайдеров инвертирован относительно `MiddlewarePriority` (5 → 20 идёт снаружи внутрь наоборот). | Redis-лимитер для HA; вставлять лимитер после auth (по `MWAuth`) или считать `subject` из уже разобранного токена; исправить порядок вставки (`for i := 0; i < len(providers); i++`). |
| W-08 | Low | `web/server.go:304-321`, `web/server.go:120-123` | pprof монтируется в корневой роутер, а не в `BasePath`-группу; при `pprof: true` и отсутствии правил `/debug/pprof/*` открыт (профили, goroutine-дампы, `/debug/pprof/cmdline`). | Монтировать в `target` (с учётом `BasePath`), требовать auth-middleware на pprof, отдельный порт/loopback по умолчанию. |
| W-09 | Low | `web/server.go:158-164` | Нет `ReadHeaderTimeout` и явного `MaxHeaderBytes` (действует дефолт 1 МиБ); `ReadTimeout=5s` частично закрывает Slowloris, но не header-flood. | Задать `ReadHeaderTimeout: 5s`, `MaxHeaderBytes: 32-64 КиБ` конфигом. |
| W-10 | Low | `web/router.go:246-268` | `http.FileServer(http.Dir(dir))` следует симлинкам (выход за `dir`), включает листинг каталогов при отсутствии `index.html`, не ставит `Cache-Control`/`nosniff`. | Использовать `os.DirFS` + `http.FileServerFS` с проверкой симлинков, отключить листинг, добавить заголовки. |
| W-11 | Low | `web/server.go:158-164` | `Host` нигде не валидируется (нет `TrustedHosts`): влияет на абсолютные URL в приложении, на DPoP `htu` и на ссылки в письмах; host-header poisoning остаётся возможным на уровне приложения. | Добавить `trusted_hosts` в `HTTPSection` и middleware с 400 при несовпадении. |
| W-12 | Low | `web/middleware.go:53-66` | `X-Request-ID` берётся от клиента без валидации длины/алфавита и возвращается в ответе и логах: возможен log injection (переводы строк нейтрализуются в заголовке, но не в логгере) и подмена корреляции. | Валидировать `[A-Za-z0-9._-]{1,64}`, иначе генерировать свой; помечать источник (`client`/`generated`). |
| W-13 | Low | `web/bind.go:262-265`, `web/dispatch.go:149-169` | Ошибки биндинга возвращаются клиенту текстом декодера (`jsonv2`/`ConvertString`): раскрывают имена полей и структуру схемы, помогают фаззингу. | Наружу — `{"field":"<name>","code":"invalid"}`; текст — в лог с `request_id`. |

### 2.7 DB / QB / миграции / Mongo

| ID | Ур. | `file:line` | Проблема | Правка |
|---|---|---|---|---|
| B-01 | **High** | `db/qb/builder.go:129-152`, `db/qb/builder.go:221`, `db/qb/builder.go:281-289`, `db/qb/repo/repo.go:89-107`, `db/qb/repo/repo.go:267-269`, `db/qb/repo/repo.go:421-427` | Идентификаторы (колонки, таблица, `JOIN`, `SET`, `RETURNING`, `ORDER BY`) вставляются в SQL строкой без валидации. `repo.All(repo.OrderBy(col, desc))` — готовый путь для `?sort=` из запроса → инъекция по `ORDER BY` (в PostgreSQL/SQLite позволяет подзапросы/функции, в MySQL — `SLEEP()`, ошибки). То же для `qb.Select(...)` и `From(table)`. **Условие:** приложение передаёт пользовательский ввод в эти параметры. | Добавить валидаторы `qb.Column`/`qb.Table` (регексп `^[A-Za-z_][A-Za-z0-9_]*(\.[A-Za-z_][A-Za-z0-9_]*)?$`, как в `db/db.go:486-491`) и применять их в `OrderBy`/`Select`/`From`/`Set`/`Returning`; в `repo.OrderBy` — сверять с метаданными T (allowlist колонок T) и падать при неизвестной. |
| B-02 | Medium | `db/db.go:41-44`, `db/db.go:319-327` | `query_timeout` по умолчанию `0` — дедлайна нет: один забытый `WHERE`/блокировка держит соединение из пула до отмены контекста, пул (20 соединений) выедается. | Дефолт `query_timeout: 30s`; отдельный лимит для миграций; метрика «запрос дольше X». |
| B-03 | Medium | `db/db.go:348`, `db/db.go:558-567` | Slow-query лог и `db.Event.Query` содержат полный SQL; при сборке запросов со вставленными литералами (`fmt.Sprintf`) туда попадают ПДн/секреты. Логи `log.go` не редактируют значения. | Логировать нормализованный SQL (плейсхолдеры) или хэш+первые N символов; в `db.Event` передавать флаг «содержит литералы». |
| B-04 | Medium | `db/postgres/postgres.go:17-27`, `db/mysql/mysql.go:17-30` | TLS не форсируется: pgx `sslmode` по умолчанию `prefer` (fallback в plaintext), а doc-комментарий прямо предлагает `?sslmode=disable`; `go-sql-driver/mysql` по умолчанию `tls=false`. Проверки DSN на безопасный режим нет. | Валидировать DSN при старте: разрешать только `sslmode=verify-full` (или `require` + CA), для MySQL — `tls=true` без `skip-verify`; отдельный флаг `allow_insecure_dsn` для dev. |
| B-05 | Medium | `db/db.go:22-29`, `db/db.go:35-46` | `DSN string` — обычная строка, а не `config.Secret`: попадает в дампы конфига (`config.Dump` маскирует только `Secret`, `config/loader.go:410-413`), в `%#v`, в логи структур. | Сделать `DSN config.Secret` (+ `dsn_file`), доставать через `Reveal()` только в `sql.Open`. |
| B-06 | Medium | `db/mongo/collection.go:107-135`, `db/mongo/mongo.go:72-84` | Фильтры/апдейты передаются драйверу как есть: если приложение строит `bson.M` из JSON запроса, возможны операторы `$where`/`$function`/`$expr` (серверный JS) и `$ne`-инъекции; нет `MaxTime`/`maxTimeMS` на операциях. `uri` принимает `mongodb://` без TLS. | Запрещать операторы с `$` в пользовательских ключах (`sanitizeFilter`), задавать `SetMaxTime`/`MaxTimeMS` по умолчанию, требовать `tls=true` для не-loopback. |
| B-07 | Low | `db/named.go:30-45`, `db/named.go:104-120` | Рерайтер `:name` не понимает MySQL-экранирование `\'` и трактует `--` без пробела как комментарий (в MySQL это не комментарий): запрос может быть переписан неверно и упасть с несоответствием числа аргументов. Инъекции нет (значения всегда параметры), но диагностика тяжёлая. | Учитывать `\` в строках для MySQL-диалекта; для `--` требовать пробел/перевод строки; добавить тест-таблицу «диалект × спецсимвол». |
| B-08 | Low | `db/tx.go:21-38` | `Tx` не делает `defer`-rollback на панику: `recover` в web вернёт 500, а `sql.Tx` останется незакрытым до отмены контекста (соединение занято). | `defer func(){ if !committed { _ = raw.Rollback() } }()`; для вложенных — `RELEASE`/`ROLLBACK TO` в defer. |
| B-09 | Low | `db/migrate/apply.go:255-293` | Удалённый файл миграции — только warning (`orphans`), версия остаётся в БД: схема «дрейфует» незаметно; checksum ловит изменение, но не удаление. | Флаг `allow_missing_migrations` (по умолчанию false → ошибка), либо CI-проверка «БД ⊇ файлы». |
| B-10 | Low | `db/db.go:497-556` | `InsertBatch` не ограничивает число строк: на PostgreSQL лимит 65535 параметров, на SQLite — 999/32766 → ошибка на больших пачках (не атомарно, если вызывающий не в транзакции). | Разбивать на чанки по лимиту диалекта (`max_params`) внутри метода. |
| B-11 | — | `db/db.go:486-491`, `db/migrate/migrate.go:42-47`, `db/migrate/apply.go:112-121`, `outbox/outbox.go:43-67`, `inbox/inbox.go:26-57` | **Позитив:** имена таблиц/колонок для `InsertBatch`, outbox/inbox проверяются регекспом; миграции берут advisory-lock (PG) / `BEGIN IMMEDIATE` (SQLite) и сверяют sha256; сплиттер SQL корректно пропускает литералы, комментарии и `$tag$`. | — |

### 2.8 Брокеры, outbox, inbox

| ID | Ур. | `file:line` | Проблема | Правка |
|---|---|---|---|---|
| C-01 | **High** | `broker/kafka/kafka.go:107-122`, `broker/kafka/kafka.go:201-230`, `broker/kafka/kafka.go:642-655` | В секции `flecta.kafka` **нет полей TLS/SASL**, а `Enable()`/`newFromSection` вызывают `New(cfg)` без опций: любой Kafka, подключённый через DI/конфиг, работает **только plaintext и без аутентификации**. `WithTLS`/`WithSASL` доступны лишь программно. | Добавить `tls` (ca/cert/key/server_name/insecure) и `sasl` (mechanism/user/password `config.Secret`) в `Section`, прокинуть в `New`; ошибка старта, если ни TLS, ни `allow_plaintext: true`. |
| C-02 | **High** | `broker/nats/nats.go:188` | `fmt.Errorf("broker/nats: connect %s: %w", sec.URL, err)` печатает URL целиком; для NATS обычен вид `nats://user:password@host:4222` → пароль в логах при любой ошибке подключения (а ошибки старта логируются всегда). | Использовать `redactURL` (он уже есть в `broker/rabbitmq/rabbitmq.go:612-623`); хранить `URL` как `config.Secret` либо отдельными полями user/password. |
| C-03 | Medium | `broker/rabbitmq/rabbitmq.go:88-89`, `broker/rabbitmq/rabbitmq.go:125-134`, `broker/rabbitmq/rabbitmq.go:225-237` | Дефолт `amqp://guest:guest@localhost:5672/` (guest/guest) и нет требования `amqps://`: при `url: ""` приложение молча подключается гостевыми кредами, трафик — plaintext. `redactURL` применяется только к ошибке dial. | Дефолт — пустой URL (ошибка старта); требовать `amqps://` вне loopback; `Section.URL` → `config.Secret`. |
| C-04 | Medium | `outbox/outbox.go:163-188`, `outbox/outbox.go:234-244`, `outbox/outbox.go:291-300` | Нет `max_attempts`/backoff/DLQ: «отравленное» сообщение перепубликуется каждую секунду вечно (`attempts` только инкрементируется), публикация пачки падает целиком из-за одного сообщения (head-of-line blocking), таблица растёт. | Ввести `max_attempts` + `dead_letter_at`/поле `dlq` и выборку с `attempts < max`; экспоненциальный backoff (`next_attempt_at`); отдельный DLQ-топик. |
| C-05 | Medium | `outbox/outbox.go:171-188`, `outbox/outbox.go:230-232` | `FOR UPDATE SKIP LOCKED` только для PostgreSQL; MySQL/SQLite читают пачку без claim → при двух инстансах одно сообщение публикуется дважды (для at-least-once допустимо, но даёт дубли и гонку `UPDATE ... attempts+1`). | Для MySQL использовать `SELECT ... FOR UPDATE SKIP LOCKED` (8.0+) или `UPDATE ... SET claimed_by=... LIMIT n`; для SQLite — единственный publisher. |
| C-06 | Medium | `broker/broker.go:66-73`, `broker/rabbitmq/subscription.go:168-172` | `DLQMessage` кладёт `cause.Error()` в заголовок `flecta-error`: текст ошибки обработчика (SQL, пути, иногда ПДн) уезжает в DLQ и виден любому консюмеру/оператору. | Писать в заголовок код/класс ошибки (`error_code`), полный текст — только в лог по `message_id`. |
| C-07 | Low | `broker/rabbitmq/message.go:78-82`, `broker/kafka/kafka.go:604-613`, `broker/kafka/kafka.go:627-631` | `flecta-attempt` из входящего сообщения принимается на веру: издатель может поставить `attempt=99` и отправить сообщение сразу в DLQ (или, наоборот, скрыть повторы). | Считать счётчик в доверенном поле/топике; игнорировать `flecta-attempt`, пришедший не из retry-топика, или подписывать служебные заголовки. |
| C-08 | Low | `broker/rabbitmq/rabbitmq.go:592-608` | Каскад DLQ: подписка на `<topic>.dlq` при постоянной ошибке создаёт `<topic>.dlq.dlq` и т.д. — число очередей растёт неограниченно, пока есть ошибка. | Запретить создание DLQ для топиков с суффиксом DLQ (или после N уровней) и логировать «DLQ handler failed» как инцидент. |

### 2.9 HTTP-клиент и gRPC

| ID | Ур. | `file:line` | Проблема | Правка |
|---|---|---|---|---|
| H-01 | **High** | `httpc/client.go:220-239`, `httpc/client.go:197-211` | `resolveURL` возвращает абсолютный URL без проверки (`if ref.IsAbs() { return ref, nil }`), а `prepare` затем добавляет заголовки клиента, `X-Request-ID` и `Authorization: Bearer <tokenSource>` — токен и API-ключи уходят на **произвольный хост** (SSRF + credential exfiltration). Достаточно, чтобы путь/URL пришёл из пользовательского ввода. | Запретить абсолютные URL по умолчанию (`AllowAbsoluteURLs=false`): отклонять, если `ref.Host != base.Host`; при включении — allowlist хостов и не отправлять `TokenSource` на чужой хост. |
| H-02 | Medium | `httpc/client.go:228` | `url.JoinPath(base, ref.EscapedPath())` нормализует `..` и выходит за пределы base-пути: `base=https://host/api`, путь `/../../admin` → `https://host/admin`. Обход префиксной авторизации upstream. | Проверять, что итоговый `target.Path` начинается с `base.Path`; сегменты `..`/`.` отклонять до склейки. |
| H-03 | Medium | `httpc/client.go:241-256`, `httpc/client.go:352-370` | `Retry-After` подменяет backoff **без ограничения** `maxRetryWait` (30 c): upstream с `Retry-After: 31536000` заставляет `Policy.Do` спать год в занятой горутине (прерывается только отменой ctx). | Клампить `hint` тем же `maxRetryWait`, отдельный `max_retry_after`. |
| H-04 | Medium | `grpc/config.go:98-107`, `grpc/server.go:109-123`, `grpc/server.go:197-228` | gRPC-сервер по умолчанию: **plaintext** (`TLS == nil`), **без auth** (`WithVerifier` опционален, `verifier == nil` → интерсептор не ставится), с включёнными `reflection` и `health`. Дефолтная межсервисная площадка открыта и без аутентификации. | Требовать явного `insecure: true` для plaintext (сейчас TLS отсутствует молча); включать `reflection` только в debug; ошибка старта, если нет ни mTLS, ни verifier. |
| H-05 | Medium | `grpc/config.go:120-126`, `grpc/config.go:148-161` | `ClientConfig.Insecure` по умолчанию `true` → все клиенты из конфига ходят plaintext, а `Bearer`-токены (если приложение их прокидывает) идут открыто. | Дефолт `false` (TLS с системными корнями); `insecure: true` — только с `allow_plaintext`. |
| H-06 | Low | `httpc/httpc.go:162-180` | `base_url` допускает `http://`: API-ключи из `headers`/`TokenSource` уходят в plaintext. | Требовать `https` (кроме loopback), флаг `allow_http` для dev. |
| H-07 | Low | `httpc/error.go:25-42`, `httpc/error.go:77-88` | `Error.Error()` включает до 200 байт тела ответа: тело чужого сервиса (иногда с токенами/ПДн) попадает в логи и в ответы приложения. | Сниппет только на debug-уровне и с редакцией по маркерам (`secret`, `token`, `password`). |
| H-08 | Low | `grpc/interceptors.go:383-389`, `grpc/interceptors.go:398-400` | Значение `authorization` принимается без обязательного префикса `Bearer`; `x-request-id` из metadata — без валидации; интерсепторы дают только аутентификацию, authorization-хелпера (роль/скоуп) нет. | Требовать `Bearer`, валидировать request-id, добавить `grpc.HasAuthority/HasRole` по аналогии с `web/gates.go`. |

### 2.10 Секреты и логирование

| ID | Ур. | `file:line` | Проблема | Правка |
|---|---|---|---|---|
| S-01 | Medium | `log/rotate.go:43-61`, `log/rotate.go:119-138` | Файл лога создаётся с `0644`, каталог — `0755`, gzip-бэкапы — через `os.Create` (0666&umask = обычно 0644): логи с токенами/PII читает любой локальный пользователь. | `0600` для файлов и `0700`/`0750` для каталога, `os.OpenFile(..., 0600)` для бэкапов. |
| S-02 | Medium | `httpc/client.go:133-136`, `httpc/client.go:167-169` | Debug-логи печатают `call.URL.String()` целиком: query-параметры с `?token=`, `?api_key=`, `?signature=` уходят в лог. Пароль в userinfo тоже (в отличие от `otel`, где есть `u.Redacted()`). | Использовать `redactedURL` (маскировать userinfo **и** значения чувствительных query-ключей). |
| S-03 | Medium | `log/log.go:483-508` | Логгер не редактирует значения по ключам: `slog.String("password", ...)`, `"token"`, `"authorization"`, `"dsn"` печатаются как есть (в `otel/observer.go:131-137` эвристика есть, в логгере — нет). | Добавить allowlist-редакцию по имени ключа (`password`, `passwd`, `secret`, `token`, `apikey`, `authorization`, `cookie`, `dsn`, `url` с userinfo) на уровне `formatValue` и JSON-handler'а. |
| S-04 | Low | `config/loader.go:410-413`, `config/loader.go:415-449`, `config/props.go:126-129` | `Dump`/`Props.Dump` маскируют только поля типа `config.Secret`. DSN, URL брокеров с кредами, `httpc.headers` (API-ключи), mongo URI печатаются открытым текстом. | Расширить понятие секрета: `Secret` для DSN/URL/headers или отдельный тег `sensitive:"true"` с маской в `Dump`. |
| S-05 | Low | `config/loader.go:315-329`, `config/loader.go:340-354` | `FLECTA_CONFIG` — произвольный путь; `FLECTA_PROFILE` подставляется в имя файла (`stem + "." + profile + ext`). При контроле над env это чтение произвольного файла как конфига (и подмешивание профиля). | Валидировать профиль `^[A-Za-z0-9_-]+$`, печатать в лог итоговый список файлов конфига. |
| S-06 | Low | `internal/cli/templates.go:29`, `internal/cli/templates.go:132` | Генератор проекта создаёт `config.yaml` с правами `0644` (сейчас секретов в шаблоне нет, но файл предназначен для них) и копирует его в образ (`COPY config.yaml`). | Права `0600`, `.gitignore` для локальных конфигов уже есть — добавить комментарий «секреты только через env/`${...}`». |

### 2.11 Криптография и случайность

| ID | Ур. | `file:line` | Проблема | Правка |
|---|---|---|---|---|
| R-01 | Medium | `auth/storeredis/store.go:277-301`, `cache/redis/redis.go:270-296` | Redis-клиенты создаются без `TLSConfig`: пароль (`AUTH`) и содержимое сессий/кэша идут plaintext даже в другую подсеть; нет опций `tls_*` в секциях. | Добавить `tls`-подсекцию (ca/cert/key/server_name/insecure) и требовать её вне loopback. |
| R-02 | Low | `web/server.go:221-235` | `tls_min_version` допускает `"1.0"`/`"1.1"` — деградация до TLS 1.0/1.1 по конфигу, без предупреждения. | Разрешать 1.0/1.1 только с флагом `allow_legacy_tls`; в лог — уровень warn. |
| R-03 | Low | `auth/jwt/jwt.go:88-138` | Ротации ключей нет (см. A-08): нет набора ключей, нет перекрытия, `kid` не проверяется; компрометация ключа требует одномоментной замены с инвалидацией всех сессий. | Набор ключей + `kid` + период перекрытия; документировать процедуру ротации. |
| R-04 | — | `auth/store.go:128-135`, `auth/oidc/dpop/dpop.go:786-792`, `cache/redis/locker.go:105-112`, `auth/password/password.go:55,169` | **Позитив:** `crypto/rand` для sid (32 Б), DPoP `jti` (16 Б), lock-токена (16 Б), соли (16 Б); сравнения — `hmac.Equal`/`subtle.ConstantTimeCompare`; TLS-минимум 1.2 в web и gRPC; JWT-алгоритм жёстко привязан к подписанту (`auth/jwt/jwt.go:193-195`) — alg-confusion и `alg=none` невозможны; ECDSA-подпись проверяется с контролем длины. | — |

### 2.12 Вне `go.work`: `config/vault` (появился во время аудита)

Модуль `config/vault` отсутствует в `go.work` на момент снимка (создавался параллельно с аудитом, 12:36–12:43) и **не входил в охват**; ниже — только то, что видно по чтению `vault.go`/`doc.go`. Полноценный обзор модуля (регулярная ротация токена, Watch, поведение при 5xx) — отдельной задачей.

| ID | Ур. | `file:line` | Проблема | Правка |
|---|---|---|---|---|
| V-01 | Medium | `config/vault/vault.go:165`, `config/vault/vault.go:249` | HTTP-клиент создаётся без `CheckRedirect`, а токен уходит кастомным заголовком `X-Vault-Token`. Go снимает `Authorization`/`Cookie` при смене хоста, но **не** произвольные заголовки: ответ Vault/балансировщика с `307/308` на другой хост унесёт токен. | `CheckRedirect: func(req, via) error { if req.URL.Host != base.Host { return http.ErrUseLastResponse }; return nil }` (или запрет редиректов). |
| V-02 | Low | `config/vault/vault.go:182-203` | `parseAddr` допускает `http://` (`:194-195`): при явной схеме `http` Vault-токен и сами секреты идут plaintext. | Разрешать `http` только для loopback или по флагу `allow_http`. |

---

## 3. Что проверить руками и в CI

### 3.1 Уже запущено в этом аудите

| Инструмент | Команда | Результат |
|---|---|---|
| govulncheck | `govulncheck ./...` | **No vulnerabilities found** (по текущему набору модулей и версии Go 1.27.4). |
| gosec | `gosec -no-fail -fmt=text ./...` | 155 файлов, 19 срабатываний. Реальных — два класса: права файлов логов (`log/rotate.go:45,49,120,126`) и traversal в `url.JoinPath` (`httpc/client.go:228`); остальные — ложные/незначимые (см. таблицу ниже). |

**Триаж gosec (что делать с каждым):**

| Срабатывание | Вердикт |
|---|---|
| `log/rotate.go:45,49` G301/G302 (0644/0755) | **Подтверждено** — см. S-01. Исправить. |
| `log/rotate.go:120,126` G304 (file inclusion) | Ложное по сути: путь из конфига. Оставить `#nosec` с комментарием или ограничить каталогом логов. |
| `httpc/client.go:228` G125 (path traversal) | **Подтверждено** — см. H-02. |
| `grpc/tls.go:112`, `config/loader.go:357`, `auth/store.go:175` G304 | Ложные: пути из конфига/env. Допустимо `#nosec G304`. |
| `broker/rabbitmq/rabbitmq.go:89`, `auth/oidc/github/github.go:38`, `auth/oidc/client/exchange.go:15,18` G101 | Ложные: URL-константы и URN grant-type. `#nosec G101`. |
| `broker/memory.go:131` G115 (uint64→int) | Ложное: счётчик анонимных групп, переполнение недостижимо. |
| `auth/password/password.go:195` G115 (int→uint32) | Практически недостижимо (`len(want)` — длина хэша), но лучше `uint32(min(len(want), math.MaxUint32))`. |
| `discovery/picker.go:50`, `cache/lock.go:119` G404 (math/rand) | Ложные: jitter паузы и веса балансировщика, не криптография. `#nosec G404` с комментарием. |
| `internal/cli/new.go:159` G301 | Косметика: каталог проекта 0755. |

### 3.2 Команды для CI

```bash
# 1. Уязвимые зависимости — блокирующий шаг (все модули workspace).
govulncheck ./... && (cd auth && govulncheck ./...)   # и т.д. для модулей из go.work

# 2. SAST.
gosec -fmt=sarif -out=gosec.sarif -no-fail ./...
#    Плюс точечные правила, которых нет в дефолте gosec:
#    - запрет http:// в base_url/api_base/token_url (grep по конфигам);
#    - запрет sslmode=disable / tls=false в DSN;
#    - запрет Query/Exec со fmt.Sprintf (свой go/analysis или forbidigo);
#    - запрет OrderBy/From/Select с не-константным аргументом (forbidigo).

# 3. Линтеры ошибок/небезопасных конструкций.
staticcheck ./...
golangci-lint run --enable=gosec,bodyclose,noctx,contextcheck,errcheck,sqlclosecheck,rowserrcheck

# 4. Секреты в репозитории и в логах.
gitleaks detect --no-git --source .          # или trufflehog
grep -rnE '(sslmode=disable|tls=false|amqp://guest:guest|nats://[^:]+:[^@]+@)' --include='*.go' --include='*.yaml'

# 5. Гонки и fuzz. Имён Fuzz*-функций в репозитории пока нет — их нужно добавить
#    (по одному на парсер); ниже — предлагаемые цели и пакеты.
go test -race ./...
go test -fuzz=FuzzRewriteNamed ./db -fuzztime=60s          # db/named.go
go test -fuzz=FuzzVerify ./auth/jwt -fuzztime=60s          # разбор/проверка JWT
go test -fuzz=FuzzParseTemplate ./config -fuzztime=60s     # плейсхолдеры
go test -fuzz=FuzzSplitStatements ./db/migrate -fuzztime=60s
go test -fuzz=FuzzVerifyProof ./auth/oidc/dpop -fuzztime=60s
go test -fuzz=FuzzBindRequest ./web -fuzztime=60s          # multipart + JSON
```

В PowerShell те же шаги выполняются последовательно (`govulncheck ./...; if ($LASTEXITCODE -ne 0) { exit 1 }`). Готовая точка интеграции — `scripts/test.ps1`: он уже обходит все модули `go.work` с `go vet` + `go test -race`, туда же логично добавить `govulncheck` и `gosec` на каждый модуль.

**Чего в проекте нет, а стоит добавить:**
- `go vet`-анализатор «`config.Secret` не должен попадать в `%s`/лог вне `Reveal()`» (сейчас `%#v` на объемлющей структуре — известная дырка, `config/config.go:18-19`).
- Проверка, что `Section.DSN`/`Section.URL`/`Headers` не сериализуются в `/config`-подобные endpoint'ы (если они появятся).
- `fuzz` на `web/bind.go` (multipart + JSON), `db/named.go`, `db/migrate/sql.go`, `auth/jwt` — самые «парсерные» места.

### 3.3 Проверить руками (стенд)

1. **CSRF (A-02):** логин → cookie `sid`; с другого origin отправить `POST /auth/refresh` и любой state-changing endpoint с `credentials: include`; ожидаемо сейчас — выполнится.
2. **Refresh (A-01):** получить JWT, подождать `exp`, вызвать `/auth/refresh` без `Authorization` (cookie) — должен обновиться; повторить 3 раза в течение `refresh_ttl` — срок не сокращается.
3. **OIDC audience (O-01):** с `audience: ""` предъявить access-токен другого клиента того же IdP — ожидаемо 200.
4. **SSRF (H-01):** `httpc.Get(ctx, client, "http://127.0.0.1:9/")` с включённым `TokenSource` — запрос уйдёт на чужой хост с `Authorization`.
5. **Метрики (W-01):** 100k `GET /x-<random>` → число серий `flecta_http_requests_total` и RSS.
6. **pprof (W-08):** `pprof: true`, `base_path: /api` → `GET /debug/pprof/goroutine?debug=1` доступен без auth.
7. **Загрузка (W-05):** файл 100 МиБ и 100 файлов по 1 МиБ; ожидаемо — 413 по общему лимиту, но нет лимита на файл.
8. **gRPC (H-04):** сервер без TLS и без `WithVerifier` — `grpcurl -plaintext list` покажет все сервисы.
9. **NATS (C-02):** старт с `nats://user:pass@127.0.0.1:1` → пароль в тексте ошибки.
10. **Kafka (C-01):** конфиг через `flecta.kafka` — в дампе соединения нет TLS (tcpdump/wireshark).
11. **`ORDER BY` (B-01):** endpoint с `repo.OrderBy(r.URL.Query().Get("sort"))` → `sort=id;select 1` / `sort=(select 1)`.
12. **DLQ (C-06):** уронить обработчик с ошибкой, содержащей DSN/ПДн → заголовок `flecta-error` в DLQ.

---

## 4. Needs verification (не выдавать за подтверждённое)

| # | Что проверить | Почему не подтверждено |
|---|---|---|
| NV-1 | Действительно ли `config.applyDefaults` создаёт `*CookieSection`, и логин ставит cookie в stateless-режиме в **вашей** сборке (A-02) | Вывод сделан по коду `config/codec.go:392-398`; не проверялось на работающем приложении. Проверить: `cfg.Cookie != nil` после `Build` и наличие `Set-Cookie` в ответе `/auth/login`. |
| NV-2 | Порядок применения middleware (W-07): инверсия приоритетов и «лимитер до auth» | Вывод из чтения `web/server.go:283-294`; проверить `server.Router().Middlewares()` в рантайме. |
| NV-3 | P-01/P-02: контролирует ли приложение содержимое хэшей паролей (импорт) | Если хэши всегда формирует сам фреймворк — риск DoS резко ниже. |
| NV-4 | C-04: реально ли «вечный retry» наблюдается на вашей БД (SQLite/MySQL), а не только по коду | Логика чтения `outbox/outbox.go:171-188` однозначна, но поведение при постоянной ошибке публикации зависит от брокера (ошибка vs паника). |
| NV-5 | W-01: оценка роста памяти (серии × ~200 Б) на вашей версии Prometheus-скрейпера | Оценка приблизительная, зависит от числа путей и лейблов. |
| NV-6 | D-01: используется ли `UseReplayStore(Redis)` в вашем приложении | Если да — Medium снимается до Low. |
| NV-7 | `db/mongo` — используется ли построение фильтров из пользовательского JSON | Если фильтры всегда типизированы в коде — Medium снимается. |
| NV-8 | O-04: есть ли в вашем приложении правило `/**` (иначе back-channel logout работает) | Зависит от конфигурации конкретного приложения. |

---

## 5. Что уже сделано правильно (не переписывать)

- **JWT без alg-confusion:** алгоритм фиксируется подписантом, `header.alg` сравнивается со `s.alg` (`auth/jwt/jwt.go:193-195`), HMAC-сравнение — `hmac.Equal` (`:276`), ECDSA — с проверкой длины подписи (`:291-296`). `alg=none` невозможен.
- **Секреты в конфиге:** `config.Secret` маскируется в `fmt`, `slog`, JSON и текстовом дампе (`config/config.go:16-57`), `Dump`/`Props.Dump` учитывают путь (`config/loader.go:467-519`).
- **Пароли:** `crypto/rand`-соль, PBKDF2/bcrypt/argon2id с параметрами в хэше, constant-time сравнение, bcrypt-cost клампится (`auth/password/password.go`).
- **OIDC login-flow:** PKCE S256 + `nonce` + сверка `state` (`auth/oidc/routes.go:71-146`), ID-token проверяется через `go-oidc` verifier с `ClientID` (aud проверяется библиотекой).
- **DPoP:** строгий разбор JWK (запрет приватных членов, только P-256), проверка `typ`/`alg`/`htm`/`htu`/`iat`/`jti`, `ath`, привязка `cnf.jkt` (`auth/oidc/dpop/dpop.go`).
- **XFF:** `web.ClientIP` разбирает цепочку справа налево и игнорирует XFF без доверенных прокси (`web/context.go:102-141`); rate limiter использует именно его.
- **CORS:** комбинация `*` + `allow_credentials` запрещена конструктором (`web/cors/cors.go:125-127`), `Vary: Origin` ставится.
- **Тело запроса:** `http.MaxBytesReader` + 413 на multipart (`web/middleware.go:139-148`, `web/bind.go:44-56`), `RejectUnknownMembers` в JSON (`web/bind.go:261`).
- **gRPC TLS/mTLS:** `MinVersion: TLS1.2`, `RequireAndVerifyClientCert` по умолчанию при `ca_file`, `ca_file` без `cert_file` — ошибка (`grpc/tls.go:26-107`).
- **БД:** advisory-lock/`BEGIN IMMEDIATE` + sha256-чексуммы миграций (`db/migrate/apply.go`), регексп-валидация идентификаторов в `InsertBatch`/outbox/inbox, `db.ErrNoRows`-обёртка, `Tx.Nested` с ограничением глубины savepoint'ов.
- **Observability:** `otel` маскирует пароль в URL (`otel.go:409-412`) и эвристически не пишет SQL с маркерами секретов (`otel/observer.go:131-154`).

---

## 6. Приоритетный план (минимальные правки, без переписывания)

| Шаг | Что | Закрывает |
|---|---|---|
| 1 | `httpc`: запретить абсолютные URL по умолчанию + проверка префикса base-пути | H-01, H-02 |
| 2 | `auth`: отдельный refresh-token (`token_use`/`jti`-семейство) + отзыв при logout | A-01, A-04 |
| 3 | `auth`: CSRF-middleware для cookie-режима; не включать cookie без явного флага | A-02 |
| 4 | `auth/oidc`: `audience` обязателен; проверка `typ`/`token_use` | O-01, O-02 |
| 5 | `metrics`: `enabled=false` по умолчанию + нормализация `route` + лимит серий | W-01 |
| 6 | `broker/kafka`: TLS/SASL в `Section`; `broker/nats`: `redactURL` | C-01, C-02 |
| 7 | `qb`/`repo`: валидаторы идентификаторов, allowlist колонок в `repo.OrderBy` | B-01 |
| 8 | `log`: права `0600`, редакция секретных ключей; `health`: без `err.Error()` наружу | S-01, S-03, W-06 |
| 9 | `grpc`: `insecure` по умолчанию `false`, reflection только в debug, требовать TLS **или** verifier | H-04, H-05 |
| 10 | `web`: `SecurityHeaders` middleware, `ReadHeaderTimeout`, `TrustedHosts` | W-03, W-09, W-11 |

---

## 7. Статус после исправлений (v1.8)

**Снимок:** 23.11.2026, дерево `D:\go\flecta`, Go 1.27.4, `go.work` из 24 модулей (в него уже входят `config/vault`, `config/consul`, `web/ratelimit/redis`, `db/sqlite`, `examples/microservices`).

**Оговорка о параллельной работе:** дерево продолжало меняться во время проверки (последние mtime `.go` — 14:01, самый свежий — `broker/rabbitmq/integration_test.go`), выводы ниже сняты в 14:08. Если правки продолжались после 14:08, статусы конкретных ID нужно перепроверить.

**Как проверялось:** повторное чтение кода по каждому ID (81 находка) + поиск правки и теста; `go build ./...` и `go vet ./...` — чисто; `go test -count=1` по 22 пакетам — все `ok`; `govulncheck ./...` в корне и во всех 24 модулях `go.work`; `gosec -no-fail -fmt=text ./...`.

**Легенда статусов:** *Fixed* — есть правка и тест; *Partial* — закрыта часть (в скобках — что осталось); *Accepted* — правки нет, риск принят осознанно / зависит от внешнего условия («needs verification» — то, что нельзя подтвердить без приложения); *False positive* — вывод не подтверждён кодом.

**Итог одной строкой:** 67 Fixed, 9 Partial, 5 Accepted, 0 False positive. Все три High-находки (`A-02`, `C-01`, `H-01`) остались частично открытыми: механизм защиты в них реализован и покрыт тестами, но не обязателен/не включён по умолчанию — то есть исходное условие эксплуатации сохраняется, пока приложение не включит опцию (детали — 7.3).

### 7.1 Сводная таблица

| Категория | Находок | Fixed | Partial | Accepted | False positive |
|---|---|---|---|---|---|
| Auth: JWT, сессии, refresh, cookie, CSRF (A-01…A-12) | 12 | 10 | 2 | 0 | 0 |
| Auth: OIDC (O-01…O-08) | 8 | 8 | 0 | 0 | 0 |
| Auth: GitHub-адаптер (G-01…G-05) | 5 | 4 | 1 | 0 | 0 |
| Auth: DPoP (D-01…D-03) | 3 | 2 | 1 | 0 | 0 |
| Auth: энкодеры паролей (P-01…P-03) | 3 | 0 | 0 | 3 | 0 |
| Web (W-01…W-13) | 13 | 12 | 1 | 0 | 0 |
| DB / QB / миграции / Mongo (B-01…B-10) | 10 | 10 | 0 | 0 | 0 |
| Брокеры, outbox, inbox (C-01…C-08) | 8 | 6 | 2 | 0 | 0 |
| HTTP-клиент и gRPC (H-01…H-08) | 8 | 6 | 2 | 0 | 0 |
| Секреты и логирование (S-01…S-06) | 6 | 5 | 0 | 1 | 0 |
| Криптография и случайность (R-01…R-03) | 3 | 2 | 0 | 1 | 0 |
| Vault (V-01…V-02) | 2 | 2 | 0 | 0 | 0 |
| **Итого** | **81** | **67** | **9** | **5** | **0** |

По исходной severity осталось: **High — 3** (`A-02`, `C-01`, `H-01`), **Medium — 6** (`G-01`, `D-01`, `H-04`, `P-01`, `S-02`, `R-01`), **Low — 5** (`A-10`, `W-09`, `C-07`, `P-02`, `P-03`). Ни одна находка не оказалась ложной: все 81 воспроизводятся по коду; Accepted — это риски, зависящие от внешних условий (источник хэшей, наличие TLS у Redis, debug-уровень логов).

### 7.2 Статусы по ID

#### Auth: JWT, сессии, refresh, cookie, CSRF

| ID | Ур. | Статус | Доказательство |
|---|---|---|---|
| A-01 | High | **Fixed** | Отдельные refresh-токены: claim `tok` (`auth/middleware.go:17-25,504-543`), проверка `tok=refresh` + ротация + денилист `jti` (`auth/routes.go:249-285`), `auth_time` ограничен `AbsoluteTTL` (`auth/middleware.go:545-555`). Тесты: `auth/security_test.go:85` (`TestTokenUseClaims`), `:118` (`TestTokenUseNotForgeable`), `:145` (`TestRefreshRotation`), `:194` (`TestExpiredRefreshRejected`). |
| A-02 | High | **Partial** | Double-submit CSRF реализован (`auth/middleware.go:343-369`, роут `/auth/csrf` `auth/routes.go:287-309`), тесты `auth/security_test.go:379,463`. **Осталось:** флаг `csrf` по умолчанию `false` (`auth/auth.go:56`), а `CookieSection` с default-тегами по-прежнему автосоздаётся (`auth/auth.go:85-99`, `config/codec.go:392-398`), т.е. cookie выдаётся по умолчанию **без** CSRF; проверки `Origin`/`Referer` нет. |
| A-03 | Medium | **Fixed** | `iss` обязателен, `aud` проверяется, `exp` обязателен (`auth/jwt/jwt.go:311-331`); `audience` по умолчанию равен `issuer` (`auth/middleware.go:82-86`). Тесты: `auth/security_test.go:596,647,713`. |
| A-04 | Medium | **Fixed** | Stateless logout кладёт `jti` в денилист до `exp`, stateful — `DeleteBySubject` (`auth/routes.go:148-174`, `auth/store.go:39-103`). Тесты: `auth/security_test.go:207,237,893`. |
| A-05 | Medium | **Fixed** | Fail-closed без `AnyRequest`, предупреждение на старте (`auth/middleware.go:63-65,455-471`), шаблон без wildcard трактуется как префикс (`auth/rules.go:71-93`). Тесты: `auth/security_test.go:942,964,1019`. |
| A-06 | Medium | **Fixed** | `logout`/`refresh`/`csrf` больше не `publicPath`: невалидный access-токен не фатален, но правила применяются (`auth/middleware.go:371-442,694-705`). Тесты: `auth/security_test.go:1049,1060,1088,1118`. |
| A-07 | Medium | **Fixed** | `MinHMACSecretBytes = 32`, проверка в конструкторе (`auth/jwt/jwt.go:42-45,148-158`). Тест: `auth/security_test.go:726`. |
| A-08 | Low | **Fixed** | Набор ключей + выбор по `kid`, неизвестный `kid` — ошибка (`auth/jwt/jwt.go:92-145,270-277`). Тесты: `auth/security_test.go:758,829`. |
| A-09 | Low | **Fixed** | Принимается только `Bearer`; иначе 401 без логирования значения (`auth/middleware.go:165-194,403-409`). Тест: `auth/security_test.go:1139`. |
| A-10 | Low | **Partial** | Валидация `same_site=none ⇒ secure`, требования `__Host-` (Secure/Path=/без Domain) (`auth/middleware.go:102-129`), предупреждение при `domain` (`:66-68`). Тесты: `auth/security_test.go:1181,1213`. **Осталось:** `__Host-` не навязывается по умолчанию (`auth/auth.go:81-86`: сознательно, чтобы не ломать приложения). |
| A-11 | Low | **Fixed** | Старая cookie-сессия инвалидируется при логине (`auth/routes.go:122-124`, `auth/middleware.go:589-609`), абсолютный TTL проверяется и не сбрасывается ротацией. Тесты: `auth/security_test.go:1228,1259,1310,1357`. |
| A-12 | Low | **Fixed** | Отсутствие `exp` — `ErrMissingExpiry` (`auth/jwt/jwt.go:321-323`). Тест: `auth/security_test.go:647`. |

#### Auth: OIDC

| ID | Ур. | Статус | Доказательство |
|---|---|---|---|
| O-01 | High | **Fixed** | `audience` обязателен для resource server (`auth/oidc/oidc.go:24-42`), `audienceMatches` для пустого ожидания возвращает `false` (`auth/oidc/claims.go:74-91`). Тесты: `auth/oidc/oidc_test.go:395,435`. |
| O-02 | Medium | **Fixed** | Проверка `typ`/`token_use` fail-closed + сверка `azp` с `client_id` (`auth/oidc/claims.go:138-182`, вызовы `auth/oidc/middleware.go:167-170,183-185`). Тесты: `oidc_test.go:1172,1206`. |
| O-03 | Medium | **Fixed** | Обмен `code→token` идёт клиентом с таймаутом: `context.WithValue(ctx, oauth2.HTTPClient, p.http)` (`auth/oidc/routes.go:197-200`, клиент `auth/oidc/oidc.go:262`). Тест: `oidc_test.go:983` (`TestCodeExchangeUsesProviderHTTPClient`). |
| O-04 | Medium | **Fixed** | login/callback/logout объявлены публичными через `auth.AddPublicPath`; front/back-channel — только POST (`auth/oidc/routes.go:63-70`, `auth/oidc/logout.go:161-176`). Тест: `oidc_test.go:688,644,607`. |
| O-05 | Low | **Fixed** | `iat` и `jti` обязательны, replay-кэш на 10 минут, лимит длины `jti` (`auth/oidc/logout.go:92-121`, `logout_replay.go`). Тесты: `oidc_test.go:767,784,801`. |
| O-06 | Low | **Fixed** | Серверный `StateStore` (`state → nonce+verifier+created_at`), одноразовый `Take`, cookie несёт только id и гасится в `defer` (`auth/oidc/routes.go:124-186`, `state.go`). Тесты: `oidc_test.go:857,879,913,943`. |
| O-07 | Low | **Fixed** | `redirect_url`/`public_url` обязаны быть https (localhost — исключение), `cookie_secure=false` — предупреждение (`auth/oidc/oidc.go:43-137`). Тесты: `oidc_test.go:1011,1086`. |
| O-08 | Low | **Fixed** | Кэш introspection с TTL `min(exp, 30-60 c)` и negative-cache (`auth/oidc/middleware.go:28-31,191-247`, `cache.go`). Тесты: `oidc_test.go:1127,1148`. |

#### Auth: GitHub-адаптер и DPoP

| ID | Ур. | Статус | Доказательство |
|---|---|---|---|
| G-01 | Medium | **Partial** | Cookie гасится в `defer` на всех путях callback (`auth/oidc/github/github.go:215-223,335-337`), тесты `github_test.go:776,802`. **Осталось:** серверного одноразового хранилища `state` нет — `state` и PKCE-verifier едут внутри cookie (`github.go:281-289`), поэтому replay ограничен только удалением cookie, а не серверной записью. |
| G-02 | Low | **Fixed** | PKCE S256 (`auth/oidc/github/github.go:291-310`); тестовый провайдер проверяет `code_challenge`/`code_verifier` (`github_test.go:47-105`). |
| G-03 | Low | **Fixed** | Клиенту — фиксированный текст, детали в лог через `sanitizeLog` (`auth/oidc/github/github.go:261-279,356-363`). Тест: `github_test.go:822`. |
| G-04 | Low | **Fixed** | `api_base` только https (loopback — исключение) (`auth/oidc/github/github.go:145-149,225-249`). Тест: `github_test.go:890`. |
| G-05 | Low | **Fixed** | Logout только POST, GET — 405 (`auth/oidc/github/github.go:186-192`). Тест: `github_test.go:611`. |
| D-01 | Medium | **Partial** | Появился `ReplayStore` (Redis) и `UseReplayStore`/`WithReplayStore` (`auth/oidc/dpop/dpop.go:267-291,339-345`, `auth/storeredis/replay.go`), тесты `dpop_test.go:1182,1219,659`. **Осталось:** общий store не обязателен — по умолчанию in-memory на инстанс, ошибки старта нет; длина `jti` не ограничена (`dpop.go:533-536`), карта растёт между sweep'ами. |
| D-02 | Low | **Fixed** | `htu` строится только из `Section.PublicURL`, `Host`/`X-Forwarded-Proto` не используются; при `dpop=true` `public_url` обязателен (`auth/oidc/middleware.go:129-143`, `auth/oidc/oidc.go:31-51`). Тесты: `oidc_test.go:1042,1338`. |
| D-03 | Low | **Fixed** | Пустой access-токен в серверном пути — `ErrTokenRequired`, отдельный `VerifyBinding` без `ath` (`auth/oidc/dpop/dpop.go:79-83,390-425`). Тесты: `dpop_test.go:942,965`. |

#### Auth: энкодеры паролей

| ID | Ур. | Статус | Доказательство |
|---|---|---|---|
| P-01 | Medium | **Accepted** | Правки нет: параметры argon2id по-прежнему читаются из хэша без верхних границ и без `ErrMalformed` (`auth/password/password.go:177-197`). Остаётся `gosec` G115 на `:195`. **[needs verification]** риск реализуется только если содержимое хэша контролирует не фреймворк (импорт из внешней системы). |
| P-02 | Low | **Accepted** | `iterations` из хэша без верхней границы (`auth/password/password.go:65-87`). Правки нет. **[needs verification]** — как P-01. |
| P-03 | Low | **Accepted** | Ограничение длины есть только у bcrypt (`:103-117`); для PBKDF2/argon2 вход не ограничен (`:53-63,167-175`). Правки нет. **[needs verification]** — зависит от лимита тела запроса в приложении (по умолчанию 1 МиБ). |

#### Web

| ID | Ур. | Статус | Доказательство |
|---|---|---|---|
| W-01 | High | **Fixed** | `enabled` по умолчанию `false` (`web/metrics/metrics.go:136-145`), лейбл `route` — только `web.RoutePattern`, иначе `unmatched` (`:822-840`), лимит серий `max_series` с сворачиванием в `other` (`:120-127,300-334`). Тесты: `web/metrics/metrics_test.go:415,442,484,555`. |
| W-02 | Medium | **Fixed** | Пустой `allowed_origins` по умолчанию (CORS выключен), `allow_credentials` требует явных origin (`web/cors/cors.go:54-78,101-140`). Тест: `web/cors/cors_test.go:400`. |
| W-03 | Medium | **Fixed** | `SecurityHeaders` (nosniff, Referrer-Policy, X-Frame-Options, CSP, HSTS только на TLS) включён по умолчанию (`web/middleware.go:111-133`, `web/server.go:192-193`). Тесты: `web/server_test.go:347,411,433`. |
| W-04 | Medium | **Fixed** | `\r`/`\n` в `ID`/`Name` — ошибка, `Data` нормализуется CRLF→LF и разбивается по строкам (`web/sse/sse.go:43-75,149-177`). Тесты: `web/sse/sse_test.go:72,113`. |
| W-05 | Medium | **Fixed** | `max_upload_bytes` (32 МиБ), `max_upload_files` (10), `allowed_upload_types`, `Upload.SafeName()` и санитайзинг имени (`web/upload.go:15-24,65-194`, `web/server.go:63-72,184-188`). Тесты: `web/upload_test.go:137,167,203,62`. |
| W-06 | Medium | **Fixed** | `/readyz` отдаёт только `{"status":"unhealthy","failing":[...]}`, `err` — в лог (`web/health/health.go:110-120`). Тесты: `web/health/health_test.go:71,96`. |
| W-07 | Medium | **Fixed** | Redis-лимитер в `go.work`; лимитер с `key_by=subject` вставляется **после** `MWAuth`, провайдеры сортируются по приоритету (`web/server.go:387-431`, `web/ratelimit/ratelimit.go:127-132,227-238`). Тесты: `web/server_test.go:245,310`; `web/ratelimit` тесты `TestKeyBySubject*`. |
| W-08 | Low | **Fixed** | pprof монтируется в `target` (с `BasePath`) и закрыт CIDR-гардом (`web/server.go:81-86,499-545`). Тесты: `web/server_test.go:648,711,755`. |
| W-09 | Low | **Partial** | Добавлен `read_header_timeout` (10 с) и `max_header_bytes` в конфиг (`web/server.go:50-58,153-161,286-297`). **Осталось:** `max_header_bytes` по умолчанию остался `1 МиБ` (не 32-64 КиБ), т.е. header-flood ограничен только временем. |
| W-10 | Low | **Fixed** | `os.DirFS` + `http.FileServerFS`, проверка симлинков, запрет листинга, `Cache-Control`/`nosniff` (`web/router.go:246-268`, `web/static.go:20-80`). Тесты: `web/router_test.go:349,414`. |
| W-11 | Low | **Fixed** | `trusted_hosts` + middleware с 400 (`web/server.go:40-43,200-201`, `web/middleware.go:147`). Тесты: `web/server_test.go:1052,1085,1100`. Опция opt-in: пустой список = проверка выключена. |
| W-12 | Low | **Fixed** | `X-Request-ID` принимается только `[A-Za-z0-9._-]{1,64}`, иначе генерируется свой (`web/middleware.go:33-34,74-100`). Тесты: `web/server_test.go:49,93`. |
| W-13 | Low | **Fixed** | Наружу `{field, code:"invalid"}`, текст декодера — в лог с `request_id` (`web/dispatch.go:154-191`). Тест: `web/bind_test.go:167`. |

#### DB / QB / миграции / Mongo

| ID | Ур. | Статус | Доказательство |
|---|---|---|---|
| B-01 | High | **Fixed** | Валидаторы идентификаторов `ValidateIdentifier`/`validateTable` и проверки в `Build`/`repo` (`db/qb/identifier.go:17-65`, `db/qb/builder.go:146-152,325`, `db/qb/repo/repo.go:107,153,289`). Тесты: `db/qb/builder_test.go:362,475`, `db/qb/repo/repo_test.go:204,228,261`. |
| B-02 | Medium | **Fixed** | `query_timeout` по умолчанию `30s` (`db/db.go:23-24,52-56`). Тесты: `db/timeout_test.go:91,99`. |
| B-03 | Medium | **Fixed** | Slow-query лог и `db.Event.Query` получают нормализованный SQL (литералы → `?`, обрезка, вырезание секретов) (`db/db.go:648-653`, `db/normalize.go`). Тесты: `db/normalize_test.go:9,123`. |
| B-04 | Medium | **Fixed** | Postgres: только `verify-full`/`verify-ca`/`require`, отсутствие `sslmode` — ошибка; MySQL: запрет `tls=false/skip-verify/preferred`; обход — `allow_insecure_dsn` (`db/postgres/postgres.go:20-70`, `db/mysql/mysql.go:20-30`). Тесты: `db/postgres/dsn_test.go:8`, `db/mysql/tls_test.go:11`. |
| B-05 | Medium | **Fixed** | `DSN config.Secret` + `allow_insecure_dsn` (`db/db.go:29-31,35-38,47-58`). Тесты: `db/secret_test.go:15,40`. |
| B-06 | Medium | **Fixed** | `sanitizeFilter` рекурсивно запрещает `$where/$function/$expr` и неизвестные `$`-операторы, `MaxTime` по умолчанию, TLS обязателен для не-loopback URI (`db/mongo/filter.go:30-110`, `db/mongo/collection.go:128-215`, `db/mongo/mongo.go:201-238`). Тесты: `db/mongo/security_test.go:37,101,148`. |
| B-07 | Low | **Fixed** | Учтено MySQL-экранирование `\'`/`""`, `--` без пробела не считается комментарием (`db/named.go:27-135,172-213`). Тест: `db/named_test.go:108-140`. |
| B-08 | Low | **Fixed** | `defer`-rollback при панике и `ROLLBACK TO SAVEPOINT` для вложенных (`db/tx.go:21-46,64-90`). Тесты: `db/sqlite/sqlite_test.go:259,291`. |
| B-09 | Low | **Fixed** | `AllowMissingMigrations`: по умолчанию отсутствие файла — `ErrMissingMigration` (`db/migrate/apply.go:255-293`). Тест: `db/migrate/migrate_test.go:354`. |
| B-10 | Low | **Fixed** | Чанкование `InsertBatch` по лимиту параметров диалекта (`db/db.go:509-573`). Тесты: `db/batch_test.go:5,26`. |

#### Брокеры, outbox, inbox

| ID | Ур. | Статус | Доказательство |
|---|---|---|---|
| C-01 | High | **Partial** | В `Section` появились `tls` (ca/cert/key/server_name/insecure_skip_verify/enabled) и `sasl` (plain/scram), прокинуты в клиент (`broker/kafka/kafka.go:139-194,337-...`). Тесты: `broker/kafka/tls_sasl_test.go:63,158,216`. **Осталось:** plaintext остаётся молчаливым дефолтом — флага `allow_plaintext`/ошибки старта без TLS нет (`broker/kafka/kafka.go:139-140,229-240`); `insecure_skip_verify` даёт `gosec` G402 (`:349`). |
| C-02 | High | **Fixed** | `redactURL` + `redactErrorMessage` для ошибок подключения (`broker/nats/nats.go:299-360`). Тесты: `broker/nats/nats_test.go:751,768`. |
| C-03 | Medium | **Fixed** | Нет дефолтного `guest:guest`; пустой URL — ошибка; вне loopback требуется `amqps://` или `allow_insecure`; `URL config.Secret` (`broker/rabbitmq/rabbitmq.go:136-143,191-237`). Тесты: `broker/rabbitmq/rabbitmq_test.go:183,226`. |
| C-04 | Medium | **Fixed** | `max_attempts` (10), экспоненциальный backoff `next_attempt_at`, DLQ-топик `dead_letter`/`<topic>.dlq`, причина — код `outbox_max_attempts` (`outbox/outbox.go:46-78,163-188`). Тесты: `outbox/outbox_internal_test.go:66,96,106`. |
| C-05 | Medium | **Fixed** | `FOR UPDATE SKIP LOCKED` для PostgreSQL и MySQL 8, для SQLite — единственный publisher (`outbox/outbox.go:15,316,423-457`). Тест: `outbox/outbox_internal_test.go:11`. |
| C-06 | Medium | **Fixed** | В DLQ только `flecta-error-code` (машинный код) и `flecta-error` (тип ошибки), текст ошибки не копируется (`broker/broker.go:84-140`). Тест: `broker/kafka/kafka_test.go:270`. |
| C-07 | Low | **Partial** | Kafka берёт `flecta-attempt` только из retry-топика (`broker/kafka/kafka.go:811-828`, тест `section_test.go:248`), NATS игнорирует значение выше `MaxRetries` (`broker/nats/attempt_test.go:14`). **Осталось:** RabbitMQ по-прежнему принимает `flecta-attempt` из входящего сообщения как есть (`broker/rabbitmq/message.go:78-82`). |
| C-08 | Low | **Fixed** | Для топиков с DLQ-суффиксом DLQ не создаётся, провал обработчика DLQ — инцидент в логе (`broker/rabbitmq/rabbitmq.go:47-53`, `hasDLQSuffix`). Тесты: `rabbitmq_test.go:337,363`. |

#### HTTP-клиент и gRPC

| ID | Ур. | Статус | Доказательство |
|---|---|---|---|
| H-01 | High | **Partial** | Абсолютный URL на чужой host больше не получает `Authorization`/`TokenSource`/заголовки клиента — только `User-Agent`/`X-Request-ID` (`httpc/client.go:194-232,243-266`, `safeCrossHostHeader`). Тесты: `httpc/httpc_test.go:756,796`. **Осталось:** сами абсолютные URL не запрещены и allowlist хостов не введён (`httpc/client.go:74-80,247-266`) — SSRF как «запрос на произвольный хост» остаётся возможным, но без учётных данных. |
| H-02 | Medium | **Fixed** | Сегмент `..` отклоняется до `JoinPath`, итоговый путь проверяется на принадлежность base-пути (`httpc/client.go:255-260,268-287,302-324`). Тест: `httpc/httpc_test.go:825`. `gosec` G125 на `:273` после этого — ложное. |
| H-03 | Medium | **Fixed** | `Retry-After` клампится `max_retry_after` (30 с), а не `maxRetryWait` (`httpc/client.go:341-370`). Тесты: `httpc/security_test.go:19`, `security_internal_test.go:12`. |
| H-04 | Medium | **Partial** | Plaintext требует явного `insecure: true`, reflection только по флагу/debug (`grpc/config.go:94-115,249-264`, `grpc/server.go:187,225-226`). Тесты: `grpc/security_test.go:23,47`. **Осталось:** auth по-прежнему опционален — «сервер с TLS, но без `WithVerifier`» создаётся без ошибки (`grpc/server.go:66`: «создаёт сервер с настройками по умолчанию (без auth)»). |
| H-05 | Medium | **Fixed** | `Insecure` по умолчанию `false`; plaintext требует пары `insecure: true` + `allow_plaintext: true` (`grpc/config.go:122-168`). Тест: `grpc/security_test.go:67`. |
| H-06 | Low | **Fixed** | `base_url` только https (loopback или `allow_http`), абсолютные URL — только http/https (`httpc/httpc.go:17-19,66-79,204-230`). Тесты: `httpc/httpc_test.go:629-639`. |
| H-07 | Low | **Fixed** | Сниппет тела — только в `debug`, с редакцией секретов; текст ошибки по умолчанию без тела (`httpc/error.go:23-35,61-135`). Тесты: `httpc/security_test.go:54`, `security_internal_test.go:36,58`. |
| H-08 | Low | **Fixed** | Требуется префикс `Bearer`, `x-request-id` валидируется, добавлены `grpc.HasAuthority/HasRole/HasScope` (+ stream-варианты) (`grpc/interceptors.go:381-400`, `grpc/gates.go:26-139`). Тесты: `grpc/security_test.go:105,140,184,223`. |

#### Секреты, криптография, Vault

| ID | Ур. | Статус | Доказательство |
|---|---|---|---|
| S-01 | Medium | **Fixed** | Файлы логов `0600`, каталог `0700`, gzip-бэкап через `OpenFile(..., 0600)` + `Chmod`, существующий файл «подтягивается» к `0600` (`log/rotate.go:45-63,110-152`). Тесты: `log/security_test.go:107,167`. |
| S-02 | Medium | **Accepted** | Правки нет: debug-логи по-прежнему печатают `call.URL.String()` целиком, без `redactedURL` (`httpc/client.go:143-145,177-179`); редакция есть только для сниппета тела ошибки (`httpc/error.go:125-135`). Остаточный риск — при `debug: true` в лог попадают query-секреты и userinfo. **[needs verification]** — нужно подтвердить, что в приложении `httpc.Debug` выключен. |
| S-03 | Medium | **Fixed** | Редакция по имени ключа (`password`, `token`, `authorization`, `cookie`, `dsn`, …) + userinfo в URL для текстового и JSON-handler'ов (`log/redact.go:10-98`, `log/log.go:161,439,509`). Тесты: `log/security_test.go:18,63`. |
| S-04 | Low | **Fixed** | `Dump` маскирует не только `config.Secret`, но и поля по имени (`dsn`, `url`, `uri`, `password`, `secret`) и секретные заголовки (`config/loader.go:453-462,465-586`). Тесты: `config/security_test.go:38,75,104`. |
| S-05 | Low | **Fixed** | Имя профиля валидируется `^[A-Za-z0-9_-]+$`, загруженные файлы логируются (`config/loader.go:356-381`). Тесты: `config/security_test.go:116,159`. |
| S-06 | Low | **Fixed** | `config.yaml` создаётся `0600` с комментарием «секреты только через env» (`internal/cli/templates.go:27-36,98-104,142`). Тест: `internal/cli/security_test.go:15`. |
| R-01 | Medium | **Accepted** | Правки нет: ни `cache/redis`, ни `auth/storeredis`, ни `web/ratelimit/redis` не имеют `tls`-секции/`TLSConfig` — пароль `AUTH` и содержимое сессий идут plaintext (`cache/redis/redis.go:78`, `auth/storeredis/store.go:278-298`, `web/ratelimit/redis/redis.go:152-153,437-452`). **[needs verification]** — компенсируется только сетевым периметром (loopback/приватная сеть). |
| R-02 | Low | **Fixed** | `tls_min_version` по умолчанию `1.2`; `1.0`/`1.1` только с `allow_legacy_tls` и предупреждением (`web/server.go:29-34,308-319`). Тест: `web/server_test.go:859`. |
| R-03 | Low | **Fixed** | Ротация через набор ключей и `kid` (см. A-08), перекрытие старого/нового ключа (`auth/jwt/jwt.go:116-145`). Тест: `auth/security_test.go:758` (`TestSignerKeySetRotation`). |
| V-01 | Medium | **Fixed** | `CheckRedirect` запрещает смену хоста и downgrade https→http, лимит 10 редиректов, пользовательский `CheckRedirect` сохраняется (`config/vault/vault.go:237-262`). Тесты: `config/vault/security_test.go:17,121,142`. |
| V-02 | Low | **Fixed** | `parseAddr`: без схемы — https, `http` только для loopback или с `allow_http` (`config/vault/vault.go:193-216`). Тесты: `config/vault/security_test.go:167,186,200`. |

### 7.3 Оставшиеся Partial/Accepted: что именно не закрыто

**High (3):**

1. **A-02 — CSRF для cookie-режима.** Механизм double-submit есть (`/auth/csrf` + `X-CSRF-Token`), но `csrf` по умолчанию `false`, а `*CookieSection` всё ещё автосоздаётся из default-тегов, т.е. типовое stateless-приложение ставит cookie сессии и не требует CSRF-токен. Смягчает: cookie `SameSite=Lax` (`auth/auth.go:94`), все встроенные state-changing роуты — POST. Остаточный риск: same-site поддомены, `SameSite=None`-конфигурации, любые прикладные state-changing endpoint'ы. *Действие:* включить `csrf: true` по умолчанию при `cookie != nil` и/или требовать явного `cookie.enabled`.
2. **C-01 — Kafka без TLS/SASL по умолчанию.** Секции `tls`/`sasl` реализованы и покрыты тестами, но отсутствие TLS не диагностируется: `TLS == nil` ⇒ plaintext. *Действие:* старт-ошибка при `tls == nil` без `allow_plaintext: true`.
3. **H-01 — SSRF через абсолютный URL.** Утечка `Authorization`/API-ключей закрыта и покрыта тестами, но абсолютные URL на произвольный хост по-прежнему принимаются (без allowlist). *Действие:* `allow_absolute_urls` (по умолчанию `false`) + allowlist хостов.

**Medium (6):**

4. **G-01 — GitHub `state`.** Cookie гасится на всех путях (Fixed-часть), но серверной одноразовой записи `state` нет — она живёт только в cookie вместе с PKCE-verifier'ом.
5. **D-01 — DPoP replay-кэш.** `ReplayStore`/Redis есть, но не обязателен: по умолчанию in-memory на инстанс, `jti` без ограничения длины (память под контролем клиента в пределах rate limit).
6. **H-04 — gRPC без auth.** Plaintext и reflection закрыты, но сервер без `WithVerifier` создаётся молча (TLS+no-auth — рабочая конфигурация по умолчанию).
7. **P-01 — argon2id: параметры из хэша.** Верхних границ нет (`m`/`t`/`p` из строки хэша) ⇒ потенциальный DoS при импорте хэшей из внешнего источника. **[needs verification]**: кто контролирует содержимое хэша.
8. **S-02 — URL в debug-логах `httpc`.** `?token=`, `?api_key=`, userinfo попадают в лог при `debug: true`; `redactedURL` не внедрён. **[needs verification]**: `httpc.Debug` в проде.
9. **R-01 — Redis без TLS.** Нет `tls`-секции в трёх Redis-клиентах: пароль и сессии/кэш идут plaintext за пределы процесса. **[needs verification]**: сетевой периметр.

**Low (5):**

10. **A-10 — `__Host-` не по умолчанию.** Валидация и поддержка есть, но имя `sid` остаётся дефолтным (сознательно, обратная совместимость).
11. **W-09 — `max_header_bytes`.** Таймаут заголовков добавлен, но дефолт `1 МиБ` не снижен до 32-64 КиБ.
12. **C-07 — RabbitMQ и `flecta-attempt`.** Kafka и NATS больше не доверяют заголовку, RabbitMQ — доверяет (`broker/rabbitmq/message.go:78-82`).
13. **P-02 — PBKDF2 `iterations` из хэша** без верхней границы. **[needs verification]** — как P-01.
14. **P-03 — длина пароля** не ограничена для PBKDF2/argon2 (только bcrypt 72 Б). **[needs verification]** — лимит тела запроса.

### 7.4 govulncheck

Команда: `govulncheck ./...` в корне и в каждом модуле из `go work edit -json` — 24 запуска, Go 1.27.4, exit code 0 во всех.

| Результат | Модули |
|---|---|
| `No vulnerabilities found` (символьных), 0 достижимых уязвимостей | все 24 |
| 1 уязвимость в требуемых модулях, **код её не вызывает** | `auth`, `auth/oidc`, `auth/storeredis`, `db/mongo`, `broker/nats` |

Недостижимая запись: **GO-2026-5932**, `golang.org/x/crypto@v0.58.0`, исправлено в `golang.org/x/crypto@v0.58.1-0.20261009181718-2f1f834330b2`. Рекомендация: поднять `x/crypto` в этих пяти модулях (правка не требуется для закрытия находок аудита — вызовов нет).

### 7.5 gosec

Команда: `gosec -no-fail -fmt=text ./...` (gosec `dev`), корень workspace: **171 файл, 43 058 строк, 2 `#nosec`, 17 срабатываний** (в §3.1 было 19 в 155 файлах).

Ограничение запуска: бинарь gosec собран с source-пакетами go1.26, а проект использует generic-методы Go 1.27, поэтому SSA-анализ для всех пакетов пропускается (`function with type parameters cannot have a receiver`); сработали только AST-правила. `go build ./...` и `go vet ./...` при этом чистые, так что это ограничение инструмента, а не ошибки кода.

| # | Срабатывание | Вердикт |
|---|---|---|
| 1 | `broker/memory.go:131` G115 (uint64→int) | Ложное: счётчик анонимных групп, переполнение недостижимо (см. §3.1). |
| 2 | `auth/password/password.go:195` G115 (int→uint32) | **Остаётся** вместе с P-01/P-03: `len(want)` — длина хэша, но параметры из хэша не клампятся. |
| 3-5 | `discovery/picker.go:50` G404 ×3 | Ложное: jitter паузы, не криптография. |
| 6 | `cache/lock.go:119` G404 | Ложное: вес балансировщика блокировок. |
| 7 | `broker/kafka/kafka.go:349` G402 (`InsecureSkipVerify`) | **Новое, ожидаемое:** опция `tls.insecure_skip_verify` появилась вместе с C-01; включение только явное, для разработки. |
| 8 | `auth/oidc/github/github.go:41` G101 | Ложное: URL-константа `https://…/access_token`. |
| 9-10 | `auth/oidc/client/exchange.go:15,18` G101 | Ложное: URN grant-type. |
| 11 | `httpc/client.go:273` G125 | **Ложное после H-02:** `..` отклоняется до `JoinPath`, итог проверяется на принадлежность base-пути, есть тест `httpc/httpc_test.go:825`. |
| 12 | `log/rotate.go:143` G304 | Ложное: `dst` построен из пути лога в конфиге (`#nosec` на `:135` покрывает только `os.Open(src)`). |
| 13 | `grpc/tls.go:112` G304 | Ложное: путь из конфига. |
| 14 | `config/loader.go:412` G304 | Ложное: путь из env/конфига (S-05 валидирует профиль). |
| 15 | `broker/kafka/kafka.go:403` G304 | Ложное: PEM CA-файла из конфига. |
| 16 | `auth/store.go:298` G304 | Ложное: путь к файлу ключа JWT из конфига (`private_key_file`). |
| 17 | `internal/cli/new.go:159` G301 (0755) | Косметика: каталог сгенерированного проекта. |

Регрессий не появилось: исчезли G301/G302 на `log/rotate.go:45,49,120,126` (S-01), добавились два ожидаемых пункта от новой TLS-секции Kafka (G402 на `:349`, G304 на `:403`); G101 у `auth/oidc/github/github.go` сместился со строки 38 на 41 (та же URL-константа, ложное).

### 7.6 Чем подтверждены тесты

`go test -count=1` (Go 1.27.4), все пакеты — `ok`:
`github.com/baibeicha/flecta`, `/auth`, `/auth/oidc`, `/cache/redis`, `/config`, `/db`, `/db/qb`, `/db/migrate`, `/web`, `/httpc`, `/grpc`, `/log`, `/outbox`, `/broker`, `/broker/kafka`, `/broker/nats`, `/broker/rabbitmq`, `/config/vault`, `/db/mongo`, `/auth/storeredis`, `/web/ratelimit`, `/web/metrics`.

Новые «security»-наборы, по которым сверялись ID: `auth/security_test.go` (1 481 строка, 36 тестов), `auth/oidc/oidc_test.go`, `auth/oidc/github/github_test.go`, `auth/oidc/dpop/dpop_test.go`, `httpc/security_test.go`, `httpc/security_internal_test.go`, `grpc/security_test.go`, `web/server_test.go`, `web/upload_test.go`, `web/metrics/metrics_test.go`, `web/sse/sse_test.go`, `web/cors/cors_test.go`, `db/mongo/security_test.go`, `db/postgres/dsn_test.go`, `db/mysql/tls_test.go`, `broker/kafka/tls_sasl_test.go`, `broker/nats/attempt_test.go`, `log/security_test.go`, `config/security_test.go`, `config/vault/security_test.go`, `internal/cli/security_test.go`.

### 7.7 Что осталось непроверенным

Пункты `[needs verification]` выше — это то, что нельзя закрыть чтением фреймворка: кто формирует хэши паролей (P-01/P-02), включён ли `httpc.Debug` и `csrf` в конкретном приложении (S-02, A-02), есть ли TLS у Redis и сетевая изоляция (R-01), используется ли `UseReplayStore(Redis)` в HA (D-01). Динамических проверок (стенд, fuzz, `-race`) в этом проходе не было — только сборка, vet, тесты пакетов и сканеры.

### 7.8 Топ-5 оставшихся рисков

1. **A-02** — cookie-аутентификация без CSRF по умолчанию (High, требует явного `csrf: true`).
2. **C-01** — Kafka из конфига работает plaintext без предупреждения (High, требует `tls` в секции).
3. **H-01** — SSRF через абсолютный URL остаётся (High как SSRF; утечка токенов закрыта).
4. **H-04** — gRPC-сервер без аутентификации создаётся молча (Medium, требует `WithVerifier` или mTLS).
5. **R-01 / S-02 / P-01** — plaintext Redis, URL с секретами в debug-логах, неограниченные параметры argon2id (Medium; зависят от конфигурации приложения).

## 8. Закрытие v1.9 (после последней волны фиксов)

- **A-02** — cookie-аутентификация выключена по умолчанию (`cookie.enabled=false`); при `enabled=true` без `csrf` пишется предупреждение, `/auth/csrf` доступен, double-submit проверяется. Выдача cookie только в cookie-режиме.
- **C-01** — Kafka: plaintext без TLS требует `allow_plaintext: true`, иначе ошибка старта; TLS/SASL в секции.
- **H-01** — `httpc`: абсолютные URL запрещены по умолчанию (`allow_absolute_urls`), чужие хосты не получают токены/заголовки, `..` вне base-пути запрещён.
- **H-04** — gRPC-сервер без TLS и без verifier требует явного `allow_anonymous: true`; reflection только явно/debug.
- **P-01/P-02/P-03** — параметры argon2id/pbkdf2 клампятся, длина пароля ограничена 128 байт.
- **S-02** — URL в debug-логах httpc редактируются (userinfo и query `token/api_key/secret/...` → `***`).
- **R-01** — TLS-секции добавлены в `auth/storeredis`, `cache/redis`, `web/ratelimit/redis`; plaintext вне loopback требует `allow_insecure`.
- **W-09** — серверные таймауты и `MaxHeaderBytes` задаются конфигом; security headers, HSTS при TLS, trusted hosts, pprof под BasePath.
- **Живые интеграции**: Docker-прогон Postgres/MySQL/Mongo/Redis/RabbitMQ — 190/190 PASS, 0 FAIL, 0 SKIP (27 интеграционных тестов).

Осталось частичным/принятым: **A-10** (`__Host-` не навязывается — предупреждение), **C-07** (clamp `flecta-attempt` — политика), **D-01** (HA replay-store задаётся `UseReplayStore`, дефолт in-memory), **G-01** (state в GitHub-адаптере одноразовый в пределах cookie), **W-05** (лимит количества файлов — `max_files`). Все — Low/Medium, задокументированы.
## 9. Закрытие v2.0 (hardening WP1–WP9)

| ID | Статус | Доказательство |
|---|---|---|
| A-02 | Fixed | cookie.enabled без csrf — ошибка старта; Origin/Referer; `TestCookieRequiresCSRFOnStartup`, `TestCSRFOriginChecks` |
| C-01 | Fixed | Kafka `allow_plaintext`; `TestPlaintextRequiresExplicitAllow` |
| H-01 | Fixed | httpc `allow_absolute_urls`/`allowed_hosts`; `TestAbsoluteURLRejectedByDefault` |
| H-04 | Fixed | gRPC `allow_anonymous`; тесты grpc |
| P-01..P-03 | Fixed | клампы argon2id/pbkdf2 и длины пароля |
| S-02 | Fixed | редакция URL в debug-логах httpc |
| R-01 | Fixed | TLS-секции Redis (storeredis/cache/ratelimit) |
| G-01 | Fixed | GitHub server-side `StateStore`; `TestMemoryStateStore`, `TestStateReplayRejected` |
| A-01/A-04 (HA) | Partial | Redis `Revoker` добавлен; приложение должно передать его в `auth.WithRevoker` (warning в логе) |
| D-01 (HA) | Partial | `dpop.UseReplayStore` обязателен при Redis-store; in-memory только с `allow_in_memory_replay` |
| W-03 | Fixed | CSP opt-in `http.csp`; по умолчанию политики нет |
| W-09 | Fixed | `max_header_bytes` 64 КиБ; `TestServerConfigDefaults` |

Остаточные риски: A-01/A-04 и D-01 требуют выбора приложения в HA (общий
Revoker/ReplayStore), это осознанный Partial. Fuzz: 8 целей, smoke 10s PASS.
Live Docker: 190/190 PASS (Postgres/MySQL/Mongo/Redis/RabbitMQ).