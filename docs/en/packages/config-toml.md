# Package `config/toml`

Import path: `github.com/baibeicha/flecta/config/toml`

TOML decoder driver for `flecta/config`. Registers the `toml` format on import via side-effect:

```go
import _ "github.com/baibeicha/flecta/config/toml"
```

## Types

### `Decoder`

```go
type Decoder struct{}
```

Implements `config.Decoder`.

#### Methods

- `func (Decoder) Name() string` — returns `"toml"`.
- `func (Decoder) Decode(data []byte) (any, error)` — unmarshals TOML bytes into `map[string]any`. Dates and times are decoded as `time.Time` by `github.com/pelletier/go-toml/v2`.
