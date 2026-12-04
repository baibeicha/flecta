# Package `config/yaml`

Import path: `github.com/baibeicha/flecta/config/yaml`

YAML decoder driver for `flecta/config`. Registers `.yaml` and `.yml` extensions on import via side-effect:

```go
import _ "github.com/baibeicha/flecta/config/yaml"
```

## Types

### `Decoder`

```go
type Decoder struct{}
```

Implements `config.Decoder`.

#### Methods

- `func (Decoder) Name() string` — returns `"yaml"`.
- `func (Decoder) Decode(data []byte) (any, error)` — unmarshals YAML bytes using `gopkg.in/yaml.v3` and normalizes all map keys to `string` (`map[any]any` is converted recursively to `map[string]any`).
