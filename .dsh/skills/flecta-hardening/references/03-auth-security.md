# 03 — Безопасность auth-модуля flecta (рабочий чеклист)

Назначение: проверять и укреплять `auth/` (JWT, сессии, refresh, cookie/CSRF, rules/gates, OIDC,
GitHub, DPoP, password, storeredis, apikey) при аудите приложения на flecta.
Снимок дерева: 2026-11-23. `SECURITY_AUDIT.md` по ряду пунктов устарел (§7.2 R-01, P-01..P-03,
A-02, W-03 — см. `.research/flecta-websec-analysis.md` §3); верить коду.

Запуск из `D:\go\flecta`, PowerShell 5.1 (`pwsh` нет):
`powershell -NoProfile -ExecutionPolicy Bypass -Command "go test -count=1 ./auth/..."`.

## 1. Threat model (auth)

| # | Угроза | Ожидаемое свойство | Где в коде |
|---|---|---|---|
| A1 | Кража access-токена | короткий TTL (15m), `iss/aud/exp` обязательны, deny jti | `auth/auth.go:43`; `auth/jwt/jwt.go:307-331`; `auth/middleware.go:254-292` |
| A2 | Кража refresh-токена | refresh нельзя использовать как access; ротация; reuse-детект; AbsoluteTTL | `auth/routes.go:199-288`; `auth/middleware.go:527-566,340-362` |
| A3 | Подделка JWT / alg confusion | alg allowlist, alg ключа = alg токена, HS ≥32 Б, kid | `auth/jwt/jwt.go:42-45,147-201,283-287` |
| A4 | Session fixation | старый sid отзывается при логине | `auth/routes.go:122-124`; `auth/middleware.go:612-632` |
| A5 | CSRF на cookie-сессии | double-submit `X-CSRF-Token` == cookie, только для unsafe-методов; cookie-режим выключен по умолчанию | `auth/auth.go:52-57,95-98`; `auth/middleware.go:364-392` |
| A6 | Кража cookie | Secure/HttpOnly, SameSite=Lax, `__Host-` (если задан), Domain пуст | `auth/auth.go:100-113`; `auth/middleware.go:634-694` |
| A7 | Обход правил доступа | fail-closed: правила заданы и не совпали → 403; login публичен | `auth/rules.go:71-141`; `auth/middleware.go:478-494` |
| A8 | Token confusion OIDC (ID-токен вместо access) | `aud` обязателен; `typ/token_use` fail-closed; `azp == client_id` | `auth/oidc/oidc.go:39-42`; `auth/oidc/claims.go:74-183` |
| A9 | CSRF/state replay в OIDC login | серверный state, одноразовый Take, PKCE S256, nonce, cookie с id | `auth/oidc/routes.go:124-217`; `auth/oidc/state.go` |
| A10 | Replay logout_token | `iat`/`jti` обязательны, replay-кэш, `nonce` запрещён | `auth/oidc/logout.go:78-121` |
| A11 | Replay DPoP proof | htm/htu/iat-окно/jti, `ath`, `cnf.jkt`; replay-store в HA | `auth/oidc/dpop/dpop.go:432-639`; `auth/oidc/middleware.go:75-99` |
| A12 | Password DoS/CPU | MaxPasswordBytes 128, границы argon2id/PBKDF2 при Verify | `auth/password/password.go:36,44-54,112-114,247-251` |
| A13 | Plaintext Redis | TLS-политика: loopback или явный `allow_insecure`, иначе ошибка старта | `auth/storeredis/transport.go:24-48`; `auth/auth.go:151-174` |
| A14 | Logout не виден другим репликам (HA) | общий Revoker обязателен при >1 инстанса | `auth/auth.go:461-467`; `auth/store.go:48-57` |
| A15 | Утечка токена в лог | Bearer-only, значение не логируется; ошибки без токена | `auth/middleware.go:177-206,426-432` |

## 2. Инварианты (обязаны быть true)

I-A1. Access-токен нельзя получить refresh-токеном и наоборот: claim `tok` ставится фреймворком,
копия Extra без `tok` — `auth/middleware.go:540-548`, проверки `:326-328` и `routes.go:278-280`.
I-A2. Cookie-аутентификация не работает, пока не включена: `cookie.enabled=false` → cookie не
выдаются и не читаются (`auth/auth.go:95-98`; `auth/middleware.go:154-156,208-231`).
I-A3. При `cookie.enabled=true` каждый state-changing запрос с cookie обязан иметь
`X-CSRF-Token` == cookie (при `csrf=true`) — `auth/middleware.go:370-392`.
I-A4. Валидность JWT = подпись + `iss` + `aud` + `exp` (+`nbf`); отсутствие любого обязательного
claim — ошибка (`auth/jwt/jwt.go:307-331`).
I-A5. Ротация refresh: старый refresh отзывается до выдачи новой пары; повторное использование
отклоняется (`auth/routes.go:214-218`).
I-A6. AbsoluteTTL отсчитывается от логина (`auth_time`/`Created`) и не продлевается ротацией
(`auth/middleware.go:340-362,568-578`).
I-A7. Если правила заданы, запрос без совпавшего правила → 403; `AnyRequest()` рекомендуется на
старте (иначе warn) — `auth/rules.go:29-35`; `auth/middleware.go:63-65,478-494`.
I-A8. Пути модулей (`AddPublicPath`) публичны только для явно зарегистрированных методов
(`auth/public.go:23-41`; `auth/oidc/routes.go:63-90`).
I-A9. OIDC resource server: `audience` обязателен при `resource_server=true` (по умолчанию true)
(`auth/oidc/oidc.go:39-42,154`).
I-A10. DPoP: `htu` строится только из `public_url` (не из Host/XFP), `public_url` обязателен при
`dpop=true` (`auth/oidc/middleware.go:129-143`; `auth/oidc/oidc.go:31-36,48-51`).
I-A11. Хэши паролей: только `password.Encoder`, сравнение constant-time, параметры из хэша
ограничены (`auth/password/password.go:36-54,98-128,230-262`).
I-A12. Серверные секреты и Redis: TLS обязателен вне loopback, если нет явного `allow_insecure`
(`auth/storeredis/transport.go:37-39`).

## 3. Secure defaults (`flecta.auth`)

| Поле | Default | Замечание |
|---|---|---|
| `mode` | `stateless` | `stateful` нужен для server-side logout и OIDC-сессий |
| `alg` | `HS256` | RS/ES — при внешних потребителях; HS-секрет ≥32 Б |
| `issuer` | `flecta` | **переопределить** на реальный issuer |
| `audience` | = issuer | для resource server лучше задать явно |
| `ttl` / `refresh_ttl` / `absolute_ttl` | 15m / 168h / 720h | абсолютный срок не продлевается |
| `header` | `Authorization` | принимается только `Bearer` |
| `csrf` | **false** | включить при `cookie.enabled=true` (иначе warn) |
| `cookie.enabled` | **false** | cookie-режим строго opt-in |
| `cookie.secure` / `http_only` | true / true | — |
| `cookie.same_site` / `path` / `domain` | lax / `/` / пусто | `none` требует Secure; Domain отключает `__Host-` |
| `cookie.name` / `refresh_name` / `csrf_name` | sid / sid_refresh / csrf_token | для `__Host-` — Secure+Path=/+без Domain |
| `store.type` | memory | Redis — `auth/storeredis` + `RegisterStore("redis")` |
| `store.redis.tls` | nil | вне loopback требуется TLS или `allow_insecure` |
| `password.encoder` / `cost` / `iterations` | bcrypt / 12 / 600000 | argon2id: memory 64 МиБ, time 3, threads 2 |
| `routes.*` | /auth/login, /auth/logout, /auth/refresh, /auth/me, /auth/csrf | вне `/auth` — переопределить |

`flecta.oidc`: `resource_server true`, `login false`, `introspection false`, `dpop false`,
`cookie_secure true`, `http_timeout 10s`, `frontchannel_logout true`, `backchannel_logout true`,
`access_token_types` — Bearer/at+jwt/access_token/access (fail-closed).
`flecta.apikey`: `header X-API-Key`, in-memory Store по умолчанию.

## 4. JWT и ключи (`auth/jwt/`)

- [ ] Алгоритмы — только из allowlist: HS256/384/512, RS256/384/512, ES256/384 (`jwt.go:31-40,151-199`).
  `none`/неизвестный alg → ошибка (`:279-300`).
- [ ] Alg confusion: ключ выбирается по `kid`, и подпись проверяется только ключом с тем же `alg`
  (`:270-299`); тест `TestAlgorithmConfusion`.
- [ ] `kid`: дубликаты kid в наборе — ошибка (`:135-140`); неизвестный kid в токене — ошибка
  (`:270-277`). Ротация: первый ключ подписывает, остальные проверяют (`:116-145`).
- [ ] HS-секрет ≥ 32 байт (`MinHMACSecretBytes`, `:42-45`): короткий ключ отклоняется конструктором.
- [ ] RS: PKCS#1 v1.5 (`:377-378,410-417`); ES: кривая соответствует алгоритму (`:177-195`).
- [ ] `Validate`: `iss` присутствует и совпадает (пустой ожидаемый issuer = «любой, но есть»),
  `aud` содержит ожидаемое, `exp` обязателен, `nbf` проверяется; leeway задаётся вызывающим
  (`:307-331`). В `auth` leeway = 0.
- [ ] `audience` в `auth` по умолчанию = issuer (`auth/middleware.go:85-89`) — задать реальную
  audience, если тем же ключом подписывает другой сервис.
- [ ] Свойства токенов приложения: `sub`, `roles`, `scopes`, `jti`, `iat`, `auth_time`;
  `jti` генерируется из 32 случайных байт (`auth/store.go:203-209`).
- [ ] `Signer` не логирует токены/ключи; PEM-материал читается из файла/строки (`auth/store.go:256-301`).

## 5. Сессии, refresh, logout, revoker

- [ ] `mode=stateful`: `Store.Get/Put/Delete`, session id — 32 случайных байта (`auth/store.go:18-37,202-209`).
- [ ] Refresh: stateful-сессия с флагом `Refresh` не принимается как access (`auth/middleware.go:304-316`);
  stateless — `tok=refresh` обязателен (`auth/routes.go:271-288`).
- [ ] Ротация: старый refresh отзывается до выдачи новой пары (`routes.go:214-218`); в stateful
  отзывается и старая access-сессия (`:221-223`).
- [ ] Reuse detection: stateless — jti старого refresh в denylist; stateful — сессия удалена.
- [ ] AbsoluteTTL: проверяется при каждом запросе и в refresh; просроченная stateful-сессия удаляется
  (`middleware.go:309-313`; `routes.go:263-266`).
- [ ] Logout: отзывает access, refresh-cookie и refresh из тела; stateful — `DeleteBySubject`
  (`routes.go:148-178`). Cookie чистятся только в cookie-режиме.
- [ ] HA: `WithRevoker(redis-like)` обязателен, иначе logout/ротация не видны другим репликам
  (`auth/auth.go:461-467`; `auth/store.go:48-57`). В репозитории Redis-Revoker нет — свой или БД.
- [ ] Кастомный `Store` должен реализовать `SubjectStore` для полного logout
  (`auth/store.go:106-111`; `routes.go:159-169`); иначе logout удалит только текущую сессию.
- [ ] Session fixation: при логине старые cookie-значения отзываются (`routes.go:122-124`;
  `middleware.go:612-632`; тест `TestLoginReplacesSessionCookie`).
- [ ] `storeredis`: subject-index (`DeleteBySubject`), TTL сессии, TLS-политика
  (`auth/storeredis/store.go:93-96,273`; `transport.go:24-48`).

## 6. Cookie и CSRF

- [ ] `cookie.enabled=true` только осознанно; для SPA/Bearer можно оставить false (`auth/auth.go:95-98`).
- [ ] `csrf=true` при cookie-сессии; без него — только warning (`middleware.go:69-71,111-115`) — это
  остаточный риск A-02.
- [ ] Double-submit: `X-CSRF-Token` (заголовок `auth.HeaderCSRF`) равен cookie `csrf_token`;
  сравнение constant-time (`middleware.go:383-391,752-757`).
- [ ] Проверка активна для POST/PUT/PATCH/DELETE, только при cookie-режиме, только если реально
  есть session/refresh cookie; при Bearer — пропускается (`middleware.go:370-382,742-749`).
- [ ] `/auth/csrf` выдаёт токен: `Cache-Control: no-store`, cookie `HttpOnly=false`, `SameSite=Lax`
  (`routes.go:291-313`; `middleware.go:667-686`).
- [ ] Нет собственных проверок `Origin`/`Referer` — если нужен второй слой (subdomain-атаки,
  `SameSite=None`), добавить в приложении/мидлвари (не отключая double-submit).
- [ ] Флаги: Secure/HttpOnly true; `same_site=none` без Secure — ошибка старта (`middleware.go:116-118`);
  `__Host-<name>` требует Secure + Path=/ + без Domain (`middleware.go:119-135`).
- [ ] Refresh-cookie всегда HttpOnly (`middleware.go:662-665`); access-cookie — по `cookie.http_only`.
- [ ] `Cookie.SessionCookie` не решает, ставить ли cookie — только форматирует (`auth/auth.go:373-419`).

## 7. Rules и гейты

- [ ] Правила `Match(...)`/`AnyRequest()` с `PermitAll`/`Authenticated`/`HasRole`/`HasScope`
  (`auth/rules.go:16-69`).
- [ ] Шаблон без wildcard = префикс: `Match("/admin")` покрывает `/admin/**` (`rules.go:71-93`).
- [ ] Первое совпавшее правило выигрывает (`middleware.go:481-487`) — порядок важен.
- [ ] Fail-closed: правила заданы, ни одно не совпало → 403 (`middleware.go:488-492`).
- [ ] `AnyRequest()` присутствует — иначе warn на старте и default-deny (`middleware.go:63-65`).
- [ ] `login` публичен всегда; `logout`/`refresh`/`csrf` не аутентифицируются сами, но правила к
  ним применяются — при default-deny их надо разрешить (`middleware.go:696-728`; тесты
  `TestRulesApplyToLogoutAndRefresh`, `TestRefreshPermittedByExplicitRule`).
- [ ] Public paths модулей (`OIDC login/callback/logout/front/back-channel`) — только нужные методы
  (`auth/oidc/routes.go:63-90`; `auth/oidc/logout.go:161-176`).
- [ ] Гейты `web.HasRole/HasScope` на роутах — второй слой (`web/gates.go:26-78`); authorities =
  `role:*`/`scope:*` (`auth/auth.go:210-223`).
- [ ] `matchPath` не знает про `..`/двойные слэши — правило `/**` защищает всё, точечные правила
  проверить на `//admin`, `/admin/../public` (path-параметры не нормализуются роутером).

## 8. OIDC (`auth/oidc/`)

- [ ] `resource_server=true` требует `audience` (`oidc.go:39-42`; `claims.go:74-91` — пустое
  ожидание не совпадает ни с чем). Тесты `TestAudienceRequired`, `TestBuildFailsWithoutAudience`.
- [ ] `issuer`/`iss` сверяются (`middleware.go:161-163`); `exp`/`nbf` проверяются (`claims.go:103-119`;
  вызов `middleware.go:171-173`). Внимание: `expiryFromClaims` проверяет `exp`, **только если он есть**;
  для resource server’ов без `exp` токен пройдёт — политика IdP должна гарантировать `exp`.
- [ ] `typ`/`token_use` fail-closed (по умолчанию Bearer/at+jwt/access_token/access), `azp` при
  наличии сверяется constant-time с `client_id` (`claims.go:138-183`).
- [ ] `client_id` задан при `login=true` (`oidc.go:294-306`); `redirect_url` — относительный путь или
  https (http только localhost) (`oidc.go:60-83`); `public_url` — origin без пути/query/userinfo
  (`oidc.go:85-105`).
- [ ] Login: серверный `StateStore` (cookie = id), PKCE S256, nonce, `Take` одноразовый, cookie
  гасится `defer` на всех путях (`routes.go:124-217`).
- [ ] Callback: `state` сверяется constant-time (`routes.go:174`), неизвестный/просроченный state → 400,
  `id_token` проверяется, nonce сверяется (`:209-215`).
- [ ] `code→token` exchange идёт клиентом с таймаутом (`oidc.go:262`; `routes.go:197-200`).
- [ ] Introspection: кэш TTL = min(exp, 30–60 c), negative-cache, ограничен размер (`middleware.go:191-245`;
  `cache.go`); `introspection` выключен по умолчанию.
- [ ] Logout: front/back-channel только POST; `events` содержит backchannel-logout; `iat` свежий,
  `jti` обязателен и ограничен по длине, `nonce` запрещён, `sub`/`sid` обязательны, replay-кэш
  (`logout.go:78-121`; `logout_replay.go`). `DeleteBySubject` требует `SubjectStore` (`store.go:106-111`).
- [ ] GitHub-адаптер: cookie живёт только один раз (нет серверного state-store — G-01 partial,
  `auth/oidc/github/github.go:281-310,335-337`); `api_base` только https (`:145-149`); logout только
  POST (`:186-192`); ошибки провайдера не отражаются (`:261-279`).

## 9. DPoP (`auth/oidc/dpop/`)

- [ ] Proof: JWT с `typ=dpop+jwt`, `alg=ES256`, `jwk` в заголовке — EC P-256, thumbprint стабилен
  (`dpop.go:432-500,641-735`).
- [ ] `htm` = метод запроса, `htu` = scheme://host/path без query/fragment (нормализация портов);
  `iat` в окне ±5m (`:500-531`); `jti` непустой и не повторяется (`:533-535,589-626`).
- [ ] `ath` = base64url(SHA-256(access token)) при `WithAccessToken`; серверный путь требует токен
  (`VerifyWithToken` → `ErrTokenRequired`, `:390-411`).
- [ ] Привязка к ключу: `cnf.jkt` из access-токена сверяется с thumbprint proof
  (`VerifyAccessTokenBinding`, `:559-588`; вызов `oidc/middleware.go:97-99`).
- [ ] Replay-store: по умолчанию in-memory на инстанс (`NewVerifier`, `:348-353`); в HA обязателен
  `UseReplayStore`/`WithReplayStore` (Redis: `auth/storeredis/replay.go`), иначе proof можно
  предъявить другой реплике. Ошибка replay-store → отказ (fail-closed, `:592-601`).
- [ ] `public_url` задан при `dpop=true` — иначе ошибка старта (`oidc.go:31-36,48-51`).
- [ ] `scheme=DPoP` в Authorization, иначе 401 (`oidc/middleware.go:75-86`).

## 10. Пароли (`auth/password/`)

- [ ] `MaxPasswordBytes = 128` для Encode **и** Verify во всех энкодерах (`password.go:36,84-86,99-101,
  145-147,159-161,218-220,231-233`); bcrypt дополнительно ≤72 Б (`:148-150,162-164`).
- [ ] PBKDF2: default 600 000 итераций, кламп при создании, Verify отклоняет >10M (`:70-81,112-114`);
  salt 16 Б; ключ 32 Б; constant-time compare (`:127`).
- [ ] bcrypt: cost 12 по умолчанию, кламп в [MinCost..MaxCost] (`:136-142`).
- [ ] argon2id: Memory ≤1 GiB, Time ≤10, Threads ≤8, KeyLen 16..128; параметры из хэша вне границ —
  `ErrMalformed`, не клампинг (`:42-54,194-215,243-251`); constant-time compare (`:261`).
- [ ] Хэш содержит параметры и соль; секреты не логируются; энкодер из конфига:
  `bcrypt|pbkdf2|argon2id` (`auth/store.go:303-325`).
- [ ] Политика сложности/blocklist паролей — на приложении (фреймворк не проверяет).

## 11. API-ключи (`auth/apikey/`, новое после аудита)

- [ ] Формат `flk_<hex-id>_<base64url-secret>`; в хранилище только `sha256(secret)` (`apikey.go:37-53,61-73`).
- [ ] Сравнение constant-time, причина отказа не раскрывается (`:190-204,10-13`).
- [ ] Заголовок настраивается и валидируется как HTTP-token; значение ограничено 512 Б (`:86-145`).
- [ ] Middleware вставляется до auth (приоритет 6), чтобы principal был доступен правилам
  (`apikey.go:14-18`; `auth/apikey/middleware.go`; тест `TestMiddlewareProviderInsertedBeforeAuth`).
- [ ] Ревокация/expiry проверяются в Store; in-memory Store — только для dev.

## 12. Как проверять (команды)

```powershell
# 1. Сборка/vet
go vet ./auth/...
go build ./auth/...

# 2. Все auth-тесты (обязаны быть зелёными; 36 тестов в auth/security_test.go)
go test -count=1 ./auth/... ./web/...
go test -count=1 -race ./auth/...        # при возможности; тяжёлый

# 3. Точечные security-наборы
go test -count=1 -run "Security|TokenUse|Refresh|AbsoluteTTL|CSRF|Cookie|Rules|Revoker|Signer" ./auth
go test -count=1 ./auth/jwt/... ./auth/password/... ./auth/oidc/... ./auth/oidc/dpop/... ./auth/storeredis/... ./auth/apikey/...

# 4. SAST/SCA
gosec -no-fail -fmt=text ./auth/...
govulncheck ./auth/... ./auth/oidc/...

# 5. Конфиг приложения — фактическая политика
Select-String -Path .\flecta.yaml -Pattern 'mode:|alg:|issuer:|audience:|csrf:|enabled:|cookie:|same_site|absolute_ttl|revoker|store:|tls:|allow_insecure|dpop|resource_server|password:'
```

Grep-проверки (PS 5.1):

```powershell
# cookie-режим и CSRF
Get-ChildItem .\auth -Recurse -Include *.go | Select-String -Pattern 'cookieMode\(|checkCSRF|HeaderCSRF|SameSite'
# правила/публичные пути (убедиться, что нет «дырявых» публичных путей)
Get-ChildItem .\auth -Recurse -Include *.go | Select-String -Pattern 'AddPublicPath|publicPath\(|anonymousPath'
# отключение проверок
Get-ChildItem .\auth -Recurse -Include *.go | Select-String -Pattern 'InsecureSkipVerify|AllowInsecure|csrfWarning|HTTPSkip'
# прямые сравнения токенов/секретов (должны быть constant-time)
Get-ChildItem .\auth -Recurse -Include *.go | Select-String -Pattern '!= token|== token|== want|bytes.Equal|subtle.ConstantTimeCompare'
```

Тесты, которые обязаны быть зелёными (регрессии auth-безопасности, `auth/security_test.go`):
`TestTokenUseClaims`, `TestTokenUseNotForgeable`, `TestRefreshRotation`, `TestExpiredRefreshRejected`,
`TestLogoutRevocation`, `TestLogoutRevokesCookiePair`, `TestCSRFProtection`, `TestCookiesDisabledByDefault`,
`TestCookieFlags`, `TestValidateRequiresIssuerExpiryAudience`, `TestTokensWithoutIssuerExpiryOrAudienceRejected`,
`TestAudienceDefaultsToIssuer`, `TestHMACSecretMinimum`, `TestSignerKeySetRotation`, `TestAuthSignerKeysConfig`,
`TestStatefulLogoutDeletesAllSubjectSessions`, `TestRulesDefaultDeny`, `TestRulesPrefixMatchesSubpaths`,
`TestRulesFirstMatchWins`, `TestStartupWarnings`, `TestLoginStaysPublicUnderRules`,
`TestRulesApplyToLogoutAndRefresh`, `TestRefreshPermittedByExplicitRule`, `TestRulesApplyToCSRF`,
`TestAuthorizationSchemeMustBeBearer`, `TestCookieConfigValidation`, `TestSessionCookieSameSiteNoneForcesSecure`,
`TestLoginReplacesSessionCookie`, `TestAbsoluteTTLStateful`, `TestAbsoluteTTLStateless`,
`TestRefreshKeepsSessionStart`.
JWT: `TestAlgorithmConfusion`, `TestBadSignature`, `TestExpired`, `TestIssuerMismatch`, `TestRS256RoundTrip`,
`TestES256RoundTrip`. Password: `TestMalformed`, `TestBcryptLengthLimit`, `TestArgon2RejectsOversizedParameters`,
`TestArgon2ParamsClamped`, `TestPBKDF2RejectsExcessiveIterations`, `TestPasswordLengthLimit`.
OIDC: `TestAudienceRequired`, `TestTokenTypeConfusionRejected`, `TestAZPMustMatchClientID`,
`TestCallbackStateIsOneTime`, `TestStateCookieCarriesOnlyID`, `TestBackChannelLogout`,
`TestLogoutTokenRequiresIAT`, `TestLogoutTokenRequiresJTI`, `TestLogoutTokenReplayRejected`,
`TestCodeExchangeUsesProviderHTTPClient`, `TestRedirectURLMustBeHTTPS`, `TestPublicURLRequiredForDPoP`.
DPoP: `TestVerifyHTMMismatch`, `TestVerifyHTUMismatch`, `TestVerifyIATWindow`, `TestVerifyReplay`,
`TestVerifyATH`, `TestVerifyWithTokenRequiresToken`, `TestVerifyAccessTokenBinding`, `TestVerifierReplayStore`.
Storeredis: `TestPutAddsSessionToSubjectIndex`, `TestDeleteBySubject*`, `TestReplay*`.

## 13. Порядок аудита auth (алгоритм агента)

1. Прочитать `auth/auth.go` + конфиг → собрать фактическую матрицу (§3): cookie/csrf/alg/ttl/audience/revoker/tls.
2. Пройти §4–§11 по файлам, каждому пункту — `implemented`/`opt-in`/`open`/`needs-verification` + file:line.
3. Проверить сквозные misuse-сценарии (`.research/flecta-websec-analysis.md` §4): cookie без CSRF,
   HA без Revoker/replay-store, rules без `AnyRequest`, OIDC без audience, `__Host-`, SameSite, Redis.
4. Запустить §12: `go vet` → пакетные тесты → `-race` (если время) → `gosec`/`govulncheck`.
5. Проверить кросс-модульную связку: `auth` + `web/gates` + `web/ratelimit(key_by=subject)` +
   `web/cors(allow_credentials)` + `web/server.go` порядок middleware.
6. Итог — находки с приоритетами P1/P2/P3 и доказательством тестом.

## 14. Правила fix-режима (auth)

1. Публичный API `Section`/`CookieSection`/`KeyConfig` — только с `default:`-тегом и безопасным
   нулевым значением; новые опции — opt-in. Breaking-изменения (например, `csrf` по умолчанию true)
   классифицировать и документировать.
2. Каждый фикс — регрессионный тест в `auth/security_test.go` (или профильном файле пакета:
   `jwt_test.go`, `password_test.go`, `oidc_test.go`, `dpop_test.go`), стиль — существующие helper'ы
   (`newStack`, `statelessCfg`, `authenticator` в `security_test.go`).
3. Тест обязан падать на старом коде; проверять оба режима (`stateless`/`stateful`) и оба типа cookie.
4. Обновить `SECURITY_AUDIT.md` (ID → статус → file:line + имя теста) и раздел «остаточные риски».
5. Не логировать токены/секреты/значения заголовков; ошибки наружу — фиксированный текст
   (`auth/middleware.go:791-798`).
6. Прогнать `go test -count=1 ./auth/...`, `go vet ./auth/...`; при изменениях JWT/OIDC/DPoP —
   соответствующие пакетные тесты; `gosec` — до/после.

## 15. Needs verification: фреймворк vs приложение

Фреймворк:
- `csrf` по умолчанию при `cookie.enabled` (warning vs ошибка старта) и проверка `Origin`/`Referer`;
- Redis-реализация `Revoker` (сейчас только интерфейс + memory; HA-logout закрывается приложением);
- серверный one-time state для GitHub-адаптера (G-01);
- лимит длины `jti`/`htu` в DPoP-кэше и bounded-memory под нагрузкой;
- `exp`-обязательность для introspection/JWT-пути OIDC (`expiryFromClaims` пропускает отсутствие exp);
- тесты TLS-политики `auth/storeredis` (нет `transport_test.go`);
- `auth/apikey` — покрытие revoke/expiry middleware и тест «не логируется»;
- `govulncheck`/`-race`/`gosec` прогоны.

Приложение:
- реальные `issuer`/`audience`, домены cookie, `__Host-`, SameSite;
- включены ли `csrf` и `cookie.enabled`; есть ли SPA-маршрут `/auth/csrf`;
- `WithRevoker`/`UseReplayStore` при >1 реплике; Redis TLS;
- OIDC: `audience`, `client_id`, `public_url`, `cookie_secure`, какие IdP-токены допускаются;
- правила (`AnyRequest`, разрешения для logout/refresh/csrf) и публичные пути;
- способ формирования хэшей паролей (импорт извне — клампы есть, политика импорта — на приложении);
- наличие второго слоя CSRF (Origin) за прокси/CDN.
