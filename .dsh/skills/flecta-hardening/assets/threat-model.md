# Flecta — модель угроз фреймворка (шаблон)

Фреймворк — не приложение: его угроза в том, что **потребитель включает небезопасный дефолт или не знает о footgun**. Модель угроз строится на двух уровнях: (1) что может сделать атакующий с типовым приложением на flecta; (2) что может сделать потребитель (или его конфиг), чтобы ослабить защиту.

## 1. Активы

- Учётные данные и сессии (JWT access/refresh, sid, cookies, CSRF-токены, OIDC state/verifier, DPoP proofs).
- Секреты конфигурации (HMAC-ключи, TLS-ключи, DSN, пароли Redis/брокеров, OAuth client secrets).
- Пользовательские данные (PII, брони/записи, файлы загрузок).
- Доступность сервисов (HTTP-сервер, БД/Redis/брокеры, IdP).
- Целостность публичного API и совместимость (breaking-change → инциденты у потребителей).
- Целостность артефактов (зависимости, генератор проектов).

## 2. Границы доверия

```text
Интернет/браузер  ──HTTP──▶  flecta web (router → middleware → gates → handler)
    │                              │
    │ cookie/CSRF/JWT              ├──▶ db/qb ──▶ PostgreSQL/MySQL/SQLite/Mongo
    │ OIDC redirect/state          ├──▶ cache/redis ──▶ Redis
    │ Telegram/webhook (consumer)  ├──▶ broker/* ──▶ Kafka/NATS/RabbitMQ
    ▼                              ├──▶ httpc ──▶ внешние API (IdP, PSP)
Потребитель фреймворка            └──▶ grpc / otel / outbox / inbox
(конфиг, код, генератор)
```

Доверенные: код потребителя, конфиг (но проверяй на fail-closed), сервисы в приватной сети.
Недоверенные: клиентский ввод (headers/query/body/cookies/files), ответы внешних API, ответы IdP, сообщения брокеров, конфиг из внешних источников (vault/consul).

## 3. STRIDE по модулям

| Модуль | S (spoofing) | T (tampering) | R (repudiation) | I (info disclosure) | D (DoS) | E (elevation) |
|---|---|---|---|---|---|---|
| web/router/server | Host poisoning, request-id spoofing | path traversal/static | access-log усечён? | error/readyz disclosure | header/body/upload flood, slowloris | middleware order, public paths |
| auth (JWT/session) | alg confusion, kid, token_use | refresh rotation, denylist | audit login/logout | token/cookie leak | unlimited JWT verify cost | gates/rules fail-open |
| auth/oidc/github | state/PKCE/nonce, audience, typ/azp | code replay, logout replay | logout logs | token in logs | token exchange timeout | scope/claims confusion |
| auth/dpop | proof replay | htu/ath mismatch | — | — | unbounded jti map | proof without binding |
| web/cors | origin trust | — | — | cross-origin data | — | credentials+wildcard |
| web/ratelimit | IP/subject spoof | — | — | — | bypass via HA/order | — |
| web/metrics/pprof | — | — | — | route/goroutine dump | cardinality/memory | pprof exposure |
| web/upload/static | filename spoof | path traversal, symlink | — | — | size/count | — |
| db/qb | — | SQLi via identifiers | — | SQL/DSN in logs | query timeout | dynamic SQL |
| httpc | token leak to foreign host | redirect/downgrade | — | URL secrets in logs | retry storms | SSRF |
| brokers/outbox/inbox | SASL | DLQ tampering | attempt header | credentials in errors | retry storms | plaintext |
| grpc | missing auth | reflection in prod | — | — | — | insecure default |
| config/log/cli | secrets in env | file perms | — | redaction | huge log | insecure template |

## 4. Ключевые misuse-сценарии (framework-specific)

1. Приложение включает `cookie.enabled=true`, но забывает `csrf=true` → CSRF на state-changing endpoint (фреймворк должен fail-closed на старте).
2. `allowed_origins: ["*"]` + credentials → доверие произвольному origin (сейчас запрещено; следить за регрессией).
3. `metrics.enabled=true` и публичный `/metrics` → утечка маршрутов/нагрузки + кардинальность.
4. `pprof=true` без CIDR/авторизации → профили/стек/командная строка.
5. `trusted_hosts` пуст → host-header poisoning в абсолютных URL/DPoP `htu`/письмах.
6. OIDC без `audience` или без `typ` → token confusion (сейчас обязательны; следить за регрессией).
7. DPoP без общего ReplayStore в HA → replay между репликами.
8. `httpc` с абсолютным URL от пользовательского ввода → SSRF/утечка (allow_absolute_urls сейчас выключен).
9. `qb`/`repo.OrderBy` с пользовательским `?sort=` → инъекция по идентификатору.
10. `max_header_bytes`/`max_body_bytes`/upload-лимиты не настроены под среду → DoS.
11. Генератор проектов создаёт небезопасный шаблон (http, пустой CORS, cookie без CSRF, публичные metrics) → тиражирование.
12. Потребитель ослабляет TLS (`sslmode=disable`, `tls=false`) ради dev и уносит в prod → plaintext.

## 5. Ответственность: фреймворк vs приложение

| Контроль | Фреймворк | Приложение |
|---|---|---|
| Secure defaults (cookie/CSRF, headers, metrics/pprof) | **обязан** fail-closed | может явно включить осознанно |
| Проверка конфига (TLS, origins, audience, secrets) | **обязан** валидировать/падать | задать корректные значения |
| Authz-политика | даёт гейты/правила | определяет роли/маршруты |
| Rate limit | даёт механизм/порядок | выбирает лимиты/ключи |
| Секреты | redaction в логах, Secret-типы | хранение/ротация |
| DAST/пентест приложения | — | staging + мониторинг |

## 6. Выход модели

- Список активов/границ → таблица STRIDE → misuse-сценарии → проверки в `02`/`03` → тесты/сканеры → отчёт (ID/severity/status).
- Для каждого сценария: есть ли компенсирующий контроль, где он в коде (`file:line`), какой тест его защищает.
