# Пакет `password`

Путь импорта: `github.com/flecta/flecta/auth/password`

Кодирование и проверка паролей с использованием PBKDF2-SHA256, bcrypt и argon2id. Все реализации используют общий интерфейс `Encoder`, а формат хэша содержит все параметры, что позволяет менять их без миграции старых записей.

## Константы

- `MaxPasswordBytes = 128`: Предельная длина пароля (в байтах) для всех энкодеров. Более длинный вход отклоняется до хэширования с ошибкой `ErrPasswordTooLong`.

## Переменные

- `ErrMismatch`: Пароль не подошёл (`errors.New("password: mismatch")`).
- `ErrMalformed`: Хэш имеет неверный формат или недопустимые параметры.
- `ErrTooLong`: Пароль длиннее 72 байт (ограничение bcrypt).
- `ErrPasswordTooLong`: Пароль длиннее `MaxPasswordBytes`.

## Интерфейсы

### `Encoder`

```go
type Encoder interface {
    Encode(password string) (string, error)
    Verify(password, encoded string) (bool, error)
}
```

- `Encode(password string) (string, error)`: Хэширует `password` и возвращает закодированную строку.
- `Verify(password, encoded string) (bool, error)`: Проверяет `password` по хэшу `encoded` с использованием сравнения за константное время.

## Структуры

### `Argon2Params`

Параметры для энкодера argon2id.

```go
type Argon2Params struct {
    Memory  uint32 // KiB
    Time    uint32 // итерации
    Threads uint8
    KeyLen  uint32
    SaltLen uint32
}
```

- `Memory`: Объём памяти в KiB (максимум 1 GiB / `1 << 20` KiB).
- `Time`: Количество итераций (максимум 10).
- `Threads`: Степень параллелизма (максимум 8).
- `KeyLen`: Длина производного ключа в байтах (16..128).
- `SaltLen`: Длина соли в байтах.

## Функции

### `PBKDF2`

```go
func PBKDF2(iterations int) Encoder
```

Возвращает `Encoder` для PBKDF2-HMAC-SHA256 (длина ключа 32 байта, соли 16 байт). По умолчанию используется `600_000` итераций, если `iterations <= 0`. Значения больше `10_000_000` ограничиваются до `10_000_000`.

### `Bcrypt`

```go
func Bcrypt(cost int) Encoder
```

Возвращает `Encoder` для bcrypt. По умолчанию используется cost `12`, если `cost` выходит за пределы `[bcrypt.MinCost, bcrypt.MaxCost]`.

### `DefaultArgon2`

```go
func DefaultArgon2() Argon2Params
```

Возвращает рекомендованные параметры argon2id: `Memory: 64 * 1024`, `Time: 3`, `Threads: 2`, `KeyLen: 32`, `SaltLen: 16`.

### `Argon2ID`

```go
func Argon2ID(p Argon2Params) Encoder
```

Возвращает `Encoder` для argon2id. Параметры вне допустимых границ (`Memory == 0 || Memory > 1<<20`, `Time == 0 || Time > 10`, `Threads == 0 || Threads > 8`, `KeyLen < 16 || KeyLen > 128`, `SaltLen == 0`) заменяются значениями из `DefaultArgon2()`.
