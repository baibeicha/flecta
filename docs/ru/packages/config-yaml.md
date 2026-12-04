# Пакет `config/yaml`

Путь импорта: `github.com/baibeicha/flecta/config/yaml`

YAML-драйвер декодирования для `flecta/config`. Регистрирует расширения `.yaml` и `.yml` при импорте через side-effect:

```go
import _ "github.com/baibeicha/flecta/config/yaml"
```

## Типы

### `Decoder`

```go
type Decoder struct{}
```

Реализует `config.Decoder`.

#### Методы

- `func (Decoder) Name() string` — возвращает `"yaml"`.
- `func (Decoder) Decode(data []byte) (any, error)` — разбирает YAML-байты с помощью `gopkg.in/yaml.v3` и нормализует все ключи карт к `string` (`map[any]any` рекурсивно преобразуется в `map[string]any`).
