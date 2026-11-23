package openapi_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/baibeicha/flecta/web"
	"github.com/baibeicha/flecta/web/openapi"
)

type Address struct {
	City string `json:"city"`
	Zip  string `json:"zip,omitempty"`
}

type User struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Age     int      `json:"age,omitempty"`
	Address *Address `json:"address,omitempty"`
}

type GetUserIn struct {
	ID      string `path:"id"`
	Filter  string `query:"filter" validate:"required"`
	Verbose bool   `query:"verbose"`
}

type CreateUser struct {
	Name    string   `json:"name" validate:"required"`
	Age     int      `json:"age"`
	Address *Address `json:"address,omitempty"`
}

type CreateIn struct {
	Body CreateUser `body:""`
}

// Deep — вложенные анонимные структуры для проверки ограничения глубины.
type Deep struct {
	L1 struct {
		L2 struct {
			L3 struct {
				L4 struct {
					L5 struct {
						Value string `json:"value"`
					} `json:"l5"`
				} `json:"l4"`
			} `json:"l3"`
		} `json:"l2"`
	} `json:"l1"`
}

func buildRouter(t *testing.T) *web.Router {
	t.Helper()
	r := web.NewRouter()
	r.GET("/users/{id}", func(context.Context, *GetUserIn) (*User, error) { return &User{}, nil })
	r.POST("/users", func(context.Context, *CreateIn) (*User, error) { return &User{}, nil })
	r.GET("/health", func(context.Context) error { return nil })
	if err := r.FreezeDefault(); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestGenerate(t *testing.T) {
	r := buildRouter(t)
	doc := openapi.Generate(r.Routes(), openapi.Info{Title: "test", Version: "1.0"})

	if doc["openapi"] != "3.1.0" {
		t.Fatalf("openapi: %v", doc["openapi"])
	}
	info := mustMap(t, doc["info"], "info")
	if info["title"] != "test" || info["version"] != "1.0" {
		t.Fatalf("info: %v", info)
	}

	paths := mustMap(t, doc["paths"], "paths")
	users := mustMap(t, paths["/users/{id}"], "path /users/{id}")
	get := mustMap(t, users["get"], "get /users/{id}")

	params := paramsByName(t, get)
	id := params["id"]
	if id == nil || id["in"] != "path" || id["required"] != true {
		t.Fatalf("path param: %v", id)
	}
	if schema := mustMap(t, id["schema"], "id schema"); schema["type"] != "string" {
		t.Fatalf("id schema: %v", schema)
	}
	filter := params["filter"]
	if filter == nil || filter["in"] != "query" || filter["required"] != true {
		t.Fatalf("required query param: %v", filter)
	}
	verbose := params["verbose"]
	if verbose == nil || verbose["in"] != "query" {
		t.Fatalf("query param: %v", verbose)
	}
	if _, required := verbose["required"]; required {
		t.Fatalf("verbose must be optional: %v", verbose)
	}

	// Ответ — $ref на схему User в components.
	responseSchema := responseSchema(t, get, "200")
	if ref := responseSchema["$ref"]; ref != "#/components/schemas/User" {
		t.Fatalf("response schema: %v", responseSchema)
	}
	userSchema := resolveSchema(t, doc, responseSchema)
	userProps := objectProps(t, userSchema)
	for _, name := range []string{"id", "name", "age", "address"} {
		if _, ok := userProps[name]; !ok {
			t.Fatalf("User.%s missing: %v", name, userProps)
		}
	}

	// Вложенная именованная структура тоже попадает в components.
	addressSchema := mustMap(t, userProps["address"], "User.address")
	if ref := addressSchema["$ref"]; ref != "#/components/schemas/Address" {
		t.Fatalf("address schema: %v", addressSchema)
	}
	addressProps := objectProps(t, resolveSchema(t, doc, addressSchema))
	if _, ok := addressProps["city"]; !ok {
		t.Fatalf("Address.city missing: %v", addressProps)
	}

	// Тело запроса — $ref на CreateUser, required-поле живёт в компоненте.
	post := mustMap(t, mustMap(t, paths["/users"], "path /users")["post"], "post /users")
	bodySchema := requestSchema(t, post)
	if ref := bodySchema["$ref"]; ref != "#/components/schemas/CreateUser" {
		t.Fatalf("body schema: %v", bodySchema)
	}
	createSchema := resolveSchema(t, doc, bodySchema)
	createProps := objectProps(t, createSchema)
	if _, ok := createProps["name"]; !ok {
		t.Fatalf("CreateUser.name missing: %v", createProps)
	}
	req, ok := createSchema["required"].([]any)
	if !ok || len(req) != 1 || req[0] != "name" {
		t.Fatalf("required: %v", createSchema["required"])
	}

	// Все именованные схемы зарегистрированы по одному разу.
	schemas := componentSchemas(t, doc)
	if len(schemas) != 3 {
		t.Fatalf("components: %v", schemas)
	}
	for _, name := range []string{"User", "Address", "CreateUser"} {
		if _, ok := schemas[name]; !ok {
			t.Fatalf("component %q missing: %v", name, schemas)
		}
	}

	health := mustMap(t, mustMap(t, paths["/health"], "path /health")["get"], "get /health")
	responses := mustMap(t, health["responses"], "health responses")
	if _, ok := responses["204"]; !ok {
		t.Fatalf("health responses: %v", responses)
	}
}

func TestNoDuplicateComponents(t *testing.T) {
	r := buildRouter(t)
	doc := openapi.Generate(r.Routes(), openapi.Info{Title: "dedupe"})

	schemas := componentSchemas(t, doc)
	if len(schemas) != 3 {
		t.Fatalf("components: %v", schemas)
	}

	yamlBytes, err := openapi.MarshalYAML(doc)
	if err != nil {
		t.Fatal(err)
	}
	yamlText := string(yamlBytes)
	for _, name := range []string{"User", "Address", "CreateUser"} {
		// Ключи components.schemas лежат на четвёртом уровне отступа.
		if got := strings.Count(yamlText, "\n    "+name+":"); got != 1 {
			t.Fatalf("component %s occurs %d times in YAML:\n%s", name, got, yamlText)
		}
	}
}

func TestSchemaDepthLimit(t *testing.T) {
	r := web.NewRouter()
	r.GET("/deep", func(context.Context) (*Deep, error) { return &Deep{}, nil })
	if err := r.FreezeDefault(); err != nil {
		t.Fatal(err)
	}
	doc := openapi.Generate(r.Routes(), openapi.Info{Title: "deep"})

	deep := mustMap(t, componentSchemas(t, doc)["Deep"], "Deep")
	l1 := mustMap(t, objectProps(t, deep)["l1"], "Deep.l1")
	l2 := mustMap(t, objectProps(t, l1)["l2"], "Deep.l1.l2")
	l3 := mustMap(t, objectProps(t, l2)["l3"], "Deep.l1.l2.l3")
	l4 := mustMap(t, objectProps(t, l3)["l4"], "Deep.l1.l2.l3.l4")
	l5 := mustMap(t, objectProps(t, l4)["l5"], "Deep.l1.l2.l3.l4.l5")
	if len(l5) != 0 {
		t.Fatalf("depth limit exceeded, l5 schema: %v", l5)
	}
}

func TestMarshalYAML(t *testing.T) {
	r := buildRouter(t)
	doc := openapi.Generate(r.Routes(), openapi.Info{Title: "test", Version: "1.0"})

	first, err := openapi.MarshalYAML(doc)
	if err != nil {
		t.Fatal(err)
	}
	text := string(first)
	for _, want := range []string{"openapi: 3.1.0", "paths:", "$ref:", "components:", "schemas:"} {
		if !strings.Contains(text, want) {
			t.Fatalf("yaml missing %q:\n%s", want, text)
		}
	}
	second, err := openapi.MarshalYAML(doc)
	if err != nil {
		t.Fatal(err)
	}
	if string(second) != text {
		t.Fatalf("yaml is not deterministic:\n%s\n---\n%s", text, second)
	}
}

func TestMarshalYAMLQuoting(t *testing.T) {
	doc := map[string]any{
		"openapi": "3.1.0",
		"empty":   "",
		"code":    "200",
		"version": "1.0",
		"colon":   "a: b",
		"dash":    "-x",
		"bool":    true,
		"int":     42,
		"float":   1.5,
		"none":    nil,
		"nested": map[string]any{
			"list": []any{"plain", "1.0"},
		},
	}
	got, err := openapi.MarshalYAML(doc)
	if err != nil {
		t.Fatal(err)
	}
	want := `bool: true
code: "200"
colon: "a: b"
dash: "-x"
empty: ""
float: 1.5
int: 42
nested:
  list:
    - plain
    - "1.0"
none: null
openapi: 3.1.0
version: "1.0"
`
	if string(got) != want {
		t.Fatalf("yaml:\n%s\nwant:\n%s", got, want)
	}
}

func TestHandler(t *testing.T) {
	r := buildRouter(t)
	h := openapi.Handler(r.Routes(), openapi.Info{Title: "h"})
	fn, ok := h.(func(context.Context) (any, error))
	if !ok {
		t.Fatalf("handler type: %T", h)
	}
	doc, err := fn(context.Background())
	if err != nil || doc == nil {
		t.Fatalf("handler: %v %v", doc, err)
	}
	body, err := openapi.Marshal(mustMap(t, doc, "doc"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "#/components/schemas/User") {
		t.Fatalf("json missing component ref: %s", body)
	}
}

func TestHandlerYAML(t *testing.T) {
	r := buildRouter(t)
	h := openapi.HandlerYAML(r.Routes(), openapi.Info{Title: "yaml"})
	fn, ok := h.(func(context.Context) error)
	if !ok {
		t.Fatalf("handler type: %T", h)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/openapi.yaml", nil)
	ctx := web.WithResponse(context.Background(), rec)
	ctx = web.WithRequest(ctx, req)
	if err := fn(ctx); err != nil {
		t.Fatal(err)
	}

	if ct := rec.Header().Get("Content-Type"); ct != "application/yaml" {
		t.Fatalf("content type: %q", ct)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status: %d", rec.Code)
	}
	text := rec.Body.String()
	for _, want := range []string{"openapi: 3.1.0", "paths:", "$ref:", "User:"} {
		if !strings.Contains(text, want) {
			t.Fatalf("handler body missing %q:\n%s", want, text)
		}
	}
}

func mustMap(t *testing.T, value any, what string) map[string]any {
	t.Helper()
	m, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("%s: expected map[string]any, got %T (%v)", what, value, value)
	}
	return m
}

func mustSlice(t *testing.T, value any, what string) []any {
	t.Helper()
	s, ok := value.([]any)
	if !ok {
		t.Fatalf("%s: expected []any, got %T (%v)", what, value, value)
	}
	return s
}

func componentSchemas(t *testing.T, doc map[string]any) map[string]any {
	t.Helper()
	components := mustMap(t, doc["components"], "components")
	return mustMap(t, components["schemas"], "components.schemas")
}

func resolveSchema(t *testing.T, doc map[string]any, schema map[string]any) map[string]any {
	t.Helper()
	ref, ok := schema["$ref"].(string)
	if !ok {
		t.Fatalf("expected $ref, got %v", schema)
	}
	name, ok := strings.CutPrefix(ref, "#/components/schemas/")
	if !ok || name == "" {
		t.Fatalf("bad ref: %q", ref)
	}
	return mustMap(t, componentSchemas(t, doc)[name], "component "+name)
}

func objectProps(t *testing.T, schema map[string]any) map[string]any {
	t.Helper()
	if schema["type"] != "object" {
		t.Fatalf("expected object schema, got %v", schema)
	}
	return mustMap(t, schema["properties"], "properties")
}

func paramsByName(t *testing.T, op map[string]any) map[string]map[string]any {
	t.Helper()
	out := make(map[string]map[string]any)
	for _, raw := range mustSlice(t, op["parameters"], "parameters") {
		param := mustMap(t, raw, "parameter")
		name, _ := param["name"].(string)
		out[name] = param
	}
	return out
}

func responseSchema(t *testing.T, op map[string]any, status string) map[string]any {
	t.Helper()
	responses := mustMap(t, op["responses"], "responses")
	response := mustMap(t, responses[status], "response "+status)
	content := mustMap(t, response["content"], "response content")
	return mustMap(t, mustMap(t, content["application/json"], "application/json")["schema"], "response schema")
}

func requestSchema(t *testing.T, op map[string]any) map[string]any {
	t.Helper()
	body := mustMap(t, op["requestBody"], "requestBody")
	content := mustMap(t, body["content"], "requestBody content")
	return mustMap(t, mustMap(t, content["application/json"], "application/json")["schema"], "request schema")
}
func TestSecuritySchemes(t *testing.T) {
	r := buildRouter(t)
	doc := openapi.Generate(r.Routes(), openapi.Info{Title: "t"}, openapi.WithBearerAuth("JWT access token"))

	components := doc["components"].(map[string]any)
	schemes := components["securitySchemes"].(map[string]any)
	bearer := schemes["bearerAuth"].(map[string]any)
	if bearer["type"] != "http" || bearer["scheme"] != "bearer" || bearer["bearerFormat"] != "JWT" {
		t.Fatalf("scheme: %v", bearer)
	}

	op := doc["paths"].(map[string]any)["/users/{id}"].(map[string]any)["get"].(map[string]any)
	security, ok := op["security"].([]map[string][]string)
	if !ok || len(security) != 1 {
		t.Fatalf("security: %v", op["security"])
	}
	if _, ok := security[0]["bearerAuth"]; !ok {
		t.Fatalf("bearerAuth missing: %v", security)
	}
}
