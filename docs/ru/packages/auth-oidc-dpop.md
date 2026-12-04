# Пакет `dpop`

Путь импорта: `github.com/baibeicha/flecta/auth/oidc/dpop`

Реализация DPoP (Demonstrating Proof-of-Possession, RFC 9449): генерация доказательства владения ключом (proof) на клиенте и его проверка на ресурсном сервере с использованием ECDSA P-256 (`ES256`).

## Переменные

Ошибки разбора и проверки proof (обёрнуты через `%w`, проверяются через `errors.Is`):
- `ErrMalformed`: Proof не является корректным компактным JWT.
- `ErrAlgorithm`: Заголовок `alg` не равен `ES256`.
- `ErrProofType`: Заголовок `typ` не равен `dpop+jwt`.
- `ErrJWK`: Поле `jwk` отсутствует, повреждено, не P-256 или содержит приватные поля.
- `ErrSignature`: Неверная подпись ES256.
- `ErrMethod`: Claim `htm` не совпадает с HTTP-методом запроса.
- `ErrURL`: Claim `htu` не совпадает с нормализованным URL запроса (`scheme+host+path`).
- `ErrIssuedAt`: Claim `iat` отсутствует или выходит за допустимое окно `MaxAge`.
- `ErrJTI`: Claim `jti` отсутствует, пуст или длиннее 128 байт.
- `ErrReplay`: Proof с таким `jti` уже проверялся.
- `ErrAth`: Claim `ath` отсутствует или не совпадает с хэшем access token.
- `ErrTokenRequired`: Access token не передан в серверном пути (`VerifyWithToken` / `VerifyWithTokenContext`).
- `ErrTokenBinding`: Поле `cnf.jkt` в claims отсутствует или не совпадает с thumbprint ключа.

## Интерфейсы

### `ReplayStore`

Общий кэш использованных `jti` (например, Redis) для защиты от replay между инстансами.

```go
type ReplayStore interface {
    Seen(ctx context.Context, jti string, ttl time.Duration) (bool, error)
}
```

- `Seen(ctx context.Context, jti string, ttl time.Duration) (bool, error)`: Возвращает `true`, если `jti` уже встречался; иначе атомарно помечает его на `ttl` и возвращает `false`.

## Структуры

### `Key`

Неизменяемый, потокобезопасный клиентский ключ DPoP (ECDSA P-256, `ES256`).

#### Функции

- `GenerateKey() (*Key, error)`: Создаёт новый ключ P-256.
- `KeyFromPEM(pemBytes []byte) (*Key, error)`: Читает EC-ключ P-256 из PEM-блока PKCS#8 (`PRIVATE KEY`) или SEC 1 (`EC PRIVATE KEY`).

#### Методы `Key`

- `Thumbprint() string`: Возвращает RFC 7638 thumbprint открытого ключа (`base64url(SHA-256(canonical JWK))`) или `""` для `nil`.
- `Proof(ctx context.Context, method, rawURL, accessToken string) (string, error)`: Создаёт DPoP proof-JWT для `method` и `rawURL`. Если `accessToken` непуст, добавляет claim `ath = base64url(SHA-256(accessToken))`.

### `Verifier`

Проверяет DPoP proof и отслеживает `jti` для защиты от replay. Безопасен для конкурентного использования; нулевое значение пригодно к работе.

#### Функции

- `NewVerifier(opts ...VerifierOption) *Verifier`: Создаёт `Verifier` с окном `iat` в `5m`, системными часами и глобальным `ReplayStore` (если задан через `UseReplayStore`) или локальным in-memory кэшем.

#### Методы `Verifier`

- `Verify(method, rawURL, proof string) (string, error)`: Проверяет proof и возвращает RFC 7638 thumbprint ключа из `header.jwk`. Проверяет `ath`, только если задан `WithAccessToken`.
- `VerifyContext(ctx context.Context, method, rawURL, proof string) (string, error)`: Вариант `Verify` с контекстом.
- `VerifyWithToken(method, rawURL, proof, accessToken string) (string, error)`: Проверяет proof и требует совпадения `ath` с `accessToken`. Возвращает `ErrTokenRequired`, если `accessToken` пуст.
- `VerifyWithTokenContext(ctx context.Context, method, rawURL, proof, accessToken string) (string, error)`: Вариант `VerifyWithToken` с контекстом.
- `VerifyBinding(method, rawURL, proof string) (string, error)`: Проверяет proof без проверки `ath` (например, для запросов к token endpoint).
- `VerifyBindingContext(ctx context.Context, method, rawURL, proof string) (string, error)`: Вариант `VerifyBinding` с контекстом.
- `VerifyAccessTokenBinding(jkt string, claims map[string]any) error`: Проверяет, что `claims["cnf"]["jkt"]` равен `jkt` с помощью сравнения за константное время.

## Типы

### `VerifierOption`

```go
type VerifierOption func(*Verifier)
```

- `WithMaxAge(d time.Duration) VerifierOption`: Задаёт максимальное допустимое отклонение `iat` (по умолчанию `5m`).
- `WithClock(now func() time.Time) VerifierOption`: Подменяет источник текущего времени.
- `WithAccessToken(token string) VerifierOption`: Включает проверку `ath` для `token`.
- `WithReplayStore(rs ReplayStore) VerifierOption`: Задаёт пользовательский `ReplayStore`.

## Функции

- `UseReplayStore(rs ReplayStore)`: Задаёт `ReplayStore` по умолчанию для новых `Verifier`.
- `ReplayStoreConfigured() bool`: Сообщает, задан ли `ReplayStore` по умолчанию через `UseReplayStore`.
- `ThumbprintJWK(jwk map[string]any) (string, error)`: Вычисляет RFC 7638 thumbprint публичного JWK (`EC`, `RSA` или `oct`).
