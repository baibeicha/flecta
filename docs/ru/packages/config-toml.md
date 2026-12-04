# Пакет `config/toml`

Путь импорта: `github.com/baibeicha/flecta/config/toml`

TOML-драйвер декодирования для `flecta/config`. Регистрирует формат `toml` при импорте через side-effect:

```go
import _ "github.com/baibeicha/flecta/config/toml"
```

## Типы

### `Decoder`

```go
type Decoder struct{}
```

Реализует `config.Decoder`.

#### Методы

- `func (Decoder) Name() string` — возвращает `"toml"`.
- `func (Decoder) Decode(data []byte) (any, error)` — разбирает TOML-байты в `map[string]any`. Даты и время декодируются как `time.Time` библиотекой `github.com/pelletier/go-toml/v2`.
