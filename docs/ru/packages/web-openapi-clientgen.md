# Пакет `web/openapi/clientgen`

Путь импорта: `github.com/baibeicha/flecta/web/openapi/clientgen`

Детерминированный генератор типизированного Go HTTP-клиента из документа OpenAPI (на базе `github.com/baibeicha/flecta/httpc`).

## Типы и функции

### `Options`

```go
type Options struct {
    Package    string
    ClientType string
}
```

- `Package`: Имя целевого Go-пакета (по умолчанию `"client"`).
- `ClientType`: Имя генерируемой структуры клиента (по умолчанию `"Client"`).

### `Generate(doc map[string]any, opts Options) ([]byte, error)`

Генерирует отформатированный (`go/format`) исходный код Go-пакета с типизированным HTTP-клиентом по документу OpenAPI `doc`. Возвращает ошибку при неизвестном `$ref`, неподдерживаемой схеме или некорректном документе.
