# Пакет `web/openapi`

Путь импорта: `github.com/baibeicha/flecta/web/openapi`

Генератор спецификации OpenAPI 3.x из метаданных `web.Route` с сериализацией в JSON и YAML.

## Типы и функции

### `Info`

```go
type Info struct {
    Title       string
    Version     string
    Description string
}
```

Метаданные спецификации OpenAPI.

### `SecurityScheme`

```go
type SecurityScheme struct {
    Type         string
    Description  string
    Name         string
    In           string
    Scheme       string
    BearerFormat string
}
```

Определение схемы безопасности OpenAPI.

### `Option`

```go
type Option func(*generator)
```

- `WithBearerAuth(description string) Option`: Добавляет схему `bearerAuth` (HTTP bearer JWT) и глобальное требование безопасности.
- `WithSecurityScheme(name string, scheme SecurityScheme) Option`: Регистрирует произвольную схему безопасности под именем `name`.
- `WithSecurityRequirement(name string, scopes ...string) Option`: Добавляет глобальное требование безопасности.

### `Generate(routes []*web.Route, info Info, opts ...Option) map[string]any`

Строит документ OpenAPI по списку `*web.Route`, `Info` и опциям.

### `Handler(routes []*web.Route, info Info, opts ...Option) any`

Возвращает `web`-совместимый обработчик, отдающий сгенерированный документ OpenAPI в формате JSON.

### `HandlerYAML(routes []*web.Route, info Info, opts ...Option) any`

Возвращает `web.Raw`-обработчик, отдающий сгенерированный документ OpenAPI с `Content-Type: application/yaml`.

### `Marshal(doc map[string]any) ([]byte, error)`

Сериализует документ OpenAPI в JSON.

### `MarshalYAML(doc map[string]any) ([]byte, error)`

Сериализует документ OpenAPI в YAML (ключи отсортированы, отступ 2 пробела).
