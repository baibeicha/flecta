# Пакет `jwt`

Путь импорта: `github.com/flecta/flecta/auth/jwt`

Минимальная реализация JWT (HS256/384/512, RS256/384/512, ES256/384) на стандартной библиотеке Go. Поддерживает ротацию ключей через наборы ключей и выбор по заголовку `kid`.

## Типы

### `Algorithm`

```go
type Algorithm string
```

Идентификатор алгоритма подписи.

## Константы

Поддерживаемые алгоритмы:
- `HS256 Algorithm = "HS256"`
- `HS384 Algorithm = "HS384"`
- `HS512 Algorithm = "HS512"`
- `RS256 Algorithm = "RS256"`
- `RS384 Algorithm = "RS384"`
- `RS512 Algorithm = "RS512"`
- `ES256 Algorithm = "ES256"`
- `ES384 Algorithm = "ES384"`

Требование к длине секрета:
- `MinHMACSecretBytes = 32`: Минимальная длина секрета в байтах для `HS256`, `HS384` и `HS512`.

## Переменные

Ошибки проверки токена:
- `ErrMalformed`: Неверный формат или кодировка токена.
- `ErrAlgorithm`: Алгоритм токена не совпадает ни с одним подходящим ключом.
- `ErrBadSignature`: Проверка подписи не пройдена.
- `ErrExpired`: Срок действия токена (`exp`) истёк (с учётом leeway).
- `ErrNotYetValid`: Токен ещё не действителен (`nbf` в будущем с учётом leeway).
- `ErrIssuer`: Издатель (`iss`) не совпадает с ожидаемым.
- `ErrMissingIssuer`: Отсутствует обязательный claim `iss`.
- `ErrMissingExpiry`: Отсутствует обязательный claim `exp`.
- `ErrAudience`: Claim `aud` не содержит ни одного ожидаемого значения.
- `ErrUnknownKeyID`: Заголовок токена ссылается на неизвестный `kid`.

## Структуры

### `Claims`

Полезная нагрузка токена.

```go
type Claims struct {
    Subject   string
    Issuer    string
    Audience  []string
    ExpiresAt time.Time
    NotBefore time.Time
    IssuedAt  time.Time
    AuthTime  time.Time
    ID        string
    Roles     []string
    Scopes    []string
    Extra     map[string]any
}
```

- `Subject`: Claim `sub`.
- `Issuer`: Claim `iss`.
- `Audience`: Claim `aud`.
- `ExpiresAt`: Claim `exp` (Unix timestamp).
- `NotBefore`: Claim `nbf` (Unix timestamp).
- `IssuedAt`: Claim `iat` (Unix timestamp).
- `AuthTime`: Claim `auth_time` (Unix timestamp, время начала цепочки сессий OIDC).
- `ID`: Claim `jti`.
- `Roles`: Claim `roles`.
- `Scopes`: Claim `scopes`.
- `Extra`: Дополнительные пользовательские claims.

#### Методы `Claims`

- `Validate(now time.Time, issuer string, leeway time.Duration, audience ...string) error`: Проверяет обязательные claims (`iss` и `exp`) и временные ограничения (`exp`, `nbf`). Если `issuer` пуст, допускается любой непустой `iss`. Если список `audience` непуст, `Claims.Audience` должен содержать хотя бы одно из указанных значений.

### `Key`

Материал ключа для подписи и проверки.

```go
type Key struct {
    Algorithm  Algorithm
    Secret     []byte
    PrivatePEM []byte
    PublicPEM  []byte
    KeyID      string
}
```

- `Algorithm`: Алгоритм подписи (`HS*`, `RS*`, `ES*`).
- `Secret`: Секрет HMAC (не короче `MinHMACSecretBytes` байт для `HS*`).
- `PrivatePEM`: Приватный ключ RSA или ECDSA в формате PEM.
- `PublicPEM`: Необязательный публичный ключ в формате PEM (если не задан, извлекается из `PrivatePEM`).
- `KeyID`: Необязательный идентификатор `kid`; должен быть уникальным в пределах одного `Signer`.

### `Signer`

Подписывает и проверяет JWT. Поддерживает набор ключей для ротации: первый ключ используется для подписи новых токенов, все ключи — для проверки.

#### Функции

- `NewSigner(k Key) (*Signer, error)`: Создаёт `Signer` с одним ключом.
- `NewSignerKeys(keys ...Key) (*Signer, error)`: Создаёт `Signer` по набору ключей. Первый ключ становится основным для подписи; остальные используются только для проверки. Отклоняет пустые наборы, дублирующиеся `KeyID` и секреты HMAC короче `MinHMACSecretBytes`.

#### Методы `Signer`

- `Algorithm() Algorithm`: Возвращает алгоритм основного ключа подписи или `""`, если подписант равен `nil`.
- `Sign(c Claims) (string, error)`: Подписывает `c` основным ключом и добавляет `kid` в заголовок, если он задан.
- `Verify(token string) (*Claims, error)`: Проверяет подпись и разбирает `Claims`. Выбирает ключ по `kid` (возвращая `ErrUnknownKeyID`, если ключ не найден) или перебирает все ключи при отсутствии `kid`. Сроки действия (`exp`, `nbf`) не проверяются — используйте `Claims.Validate`.
