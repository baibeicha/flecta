package clientgen_test

import (
	"bytes"
	"context"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/baibeicha/flecta/web"
	"github.com/baibeicha/flecta/web/openapi"
	"github.com/baibeicha/flecta/web/openapi/clientgen"
)

// ref строит $ref на схему из components.schemas.
func ref(name string) map[string]any {
	return map[string]any{"$ref": "#/components/schemas/" + name}
}

// jsonResponse строит ответ с JSON-схемой.
func jsonResponse(schema map[string]any) map[string]any {
	return map[string]any{
		"description": "OK",
		"content": map[string]any{
			"application/json": map[string]any{"schema": schema},
		},
	}
}

// comprehensiveDoc — документ, покрывающий все поддерживаемые конструкции.
func comprehensiveDoc() map[string]any {
	return map[string]any{
		"openapi": "3.1.0",
		"components": map[string]any{"schemas": map[string]any{
			"Address": map[string]any{
				"type":     "object",
				"required": []any{"city"},
				"properties": map[string]any{
					"city": map[string]any{"type": "string"},
				},
			},
			"Tree": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"children": map[string]any{
						"type":  "array",
						"items": ref("Tree"),
					},
				},
			},
			"Node": map[string]any{
				"type":     "object",
				"required": []any{"value"},
				"properties": map[string]any{
					"value": map[string]any{"type": "string"},
					"next":  ref("Node"),
				},
			},
			"User": map[string]any{
				"type":     "object",
				"required": []any{"id", "created_at", "external_id"},
				"properties": map[string]any{
					"id":          map[string]any{"type": "string"},
					"name":        map[string]any{"type": "string"},
					"created_at":  map[string]any{"type": "string", "format": "date-time"},
					"external_id": map[string]any{"type": "string", "nullable": true},
					"nickname":    map[string]any{"type": []any{"string", "null"}},
					"address":     ref("Address"),
					"guardian":    map[string]any{"$ref": "#/components/schemas/Address", "nullable": true},
					"tags":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"meta":        map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}},
					"note":        map[string]any{"type": "string", "nullable": true},
					"scores":      map[string]any{"type": "array", "items": map[string]any{"type": "number"}},
					"active":      map[string]any{"type": "boolean"},
					"age":         map[string]any{"type": "integer", "format": "int64"},
					"preferences": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"theme": map[string]any{"type": "string"},
						},
					},
				},
			},
			"CreateUser": map[string]any{
				"type":     "object",
				"required": []any{"name"},
				"properties": map[string]any{
					"name":    map[string]any{"type": "string"},
					"address": ref("Address"),
				},
			},
			"Status": map[string]any{"type": "string"},
			"Labels": map[string]any{
				"type": "object",
				"additionalProperties": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"value": map[string]any{"type": "string"},
					},
				},
			},
		}},
		"paths": map[string]any{
			"/users": map[string]any{
				"get": map[string]any{
					"operationId": "list_users",
					"parameters": []any{
						map[string]any{"name": "filter", "in": "query", "schema": map[string]any{"type": "string"}},
						map[string]any{"name": "limit", "in": "query", "schema": map[string]any{"type": "integer"}},
						map[string]any{"name": "tags", "in": "query", "schema": map[string]any{
							"type":  "array",
							"items": map[string]any{"type": "string"},
						}},
						map[string]any{"name": "since", "in": "query", "schema": map[string]any{
							"type":   "string",
							"format": "date-time",
						}},
						map[string]any{"name": "X-Trace", "in": "header", "schema": map[string]any{"type": "string"}},
						map[string]any{"name": "session", "in": "cookie", "schema": map[string]any{"type": "string"}},
					},
					"responses": map[string]any{
						"200": jsonResponse(map[string]any{"type": "array", "items": ref("User")}),
					},
				},
				"post": map[string]any{
					"operationId": "create_user",
					"requestBody": map[string]any{
						"required": true,
						"content": map[string]any{
							"application/json": map[string]any{"schema": ref("CreateUser")},
						},
					},
					"responses": map[string]any{"201": jsonResponse(ref("User"))},
				},
			},
			"/users/{id}": map[string]any{
				"parameters": []any{
					map[string]any{"name": "id", "in": "path", "required": true, "schema": map[string]any{"type": "string"}},
				},
				"get": map[string]any{
					"operationId": "get_user",
					"responses":   map[string]any{"200": jsonResponse(ref("User"))},
				},
				"put": map[string]any{
					"operationId": "put_user",
					"requestBody": map[string]any{"required": true, "content": map[string]any{
						"application/json": map[string]any{"schema": ref("CreateUser")},
					}},
					"responses": map[string]any{"200": jsonResponse(ref("User"))},
				},
				"patch": map[string]any{
					"operationId": "patch_user",
					"requestBody": map[string]any{"required": true, "content": map[string]any{
						"application/json": map[string]any{"schema": ref("CreateUser")},
					}},
					"responses": map[string]any{"200": jsonResponse(ref("User"))},
				},
				"delete": map[string]any{
					"operationId": "delete_user",
					"responses":   map[string]any{"204": map[string]any{"description": "No Content"}},
				},
			},
			"/status": map[string]any{
				"get": map[string]any{
					"operationId": "get_status",
					"responses": map[string]any{"200": jsonResponse(map[string]any{
						"type":     "object",
						"required": []any{"ok"},
						"properties": map[string]any{
							"ok":      map[string]any{"type": "boolean"},
							"message": map[string]any{"type": "string"},
						},
					})},
				},
			},
		},
	}
}

// generate запускает генератор и падает при ошибке.
func generate(t *testing.T, doc map[string]any, opts clientgen.Options) []byte {
	t.Helper()
	src, err := clientgen.Generate(doc, opts)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	return src
}

// parseGenerated разбирает сгенерированный код.
func parseGenerated(t *testing.T, src []byte) (*token.FileSet, *ast.File) {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "client.go", src, parser.ParseComments)
	if err != nil {
		t.Fatalf("go/parser: %v\n%s", err, src)
	}
	return fset, file
}

// findType ищет объявление типа по имени.
func findType(t *testing.T, file *ast.File, name string) *ast.TypeSpec {
	t.Helper()
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.TYPE {
			continue
		}
		for _, spec := range gen.Specs {
			typeSpec, ok := spec.(*ast.TypeSpec)
			if ok && typeSpec.Name.Name == name {
				return typeSpec
			}
		}
	}
	t.Fatalf("type %s not found", name)
	return nil
}

// findFunc ищет функцию или метод по имени.
func findFunc(t *testing.T, file *ast.File, name string) *ast.FuncDecl {
	t.Helper()
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if ok && fn.Name.Name == name {
			return fn
		}
	}
	t.Fatalf("func %s not found", name)
	return nil
}

// typeString печатает выражение типа.
func typeString(t *testing.T, fset *token.FileSet, expr ast.Expr) string {
	t.Helper()
	var buf bytes.Buffer
	if err := format.Node(&buf, fset, expr); err != nil {
		t.Fatalf("format type: %v", err)
	}
	return buf.String()
}

type fieldInfo struct {
	typ string
	tag string
}

// structFields возвращает поля структуры по имени.
func structFields(t *testing.T, fset *token.FileSet, file *ast.File, name string) map[string]fieldInfo {
	t.Helper()
	spec := findType(t, file, name)
	structType, ok := spec.Type.(*ast.StructType)
	if !ok {
		t.Fatalf("type %s is not a struct", name)
	}

	fields := make(map[string]fieldInfo, len(structType.Fields.List))
	for _, field := range structType.Fields.List {
		if len(field.Names) == 0 {
			t.Fatalf("type %s has an embedded field", name)
		}
		tag := ""
		if field.Tag != nil {
			unquoted, err := strconv.Unquote(field.Tag.Value)
			if err != nil {
				t.Fatalf("tag of %s: %v", name, err)
			}
			tag = unquoted
		}
		for _, ident := range field.Names {
			fields[ident.Name] = fieldInfo{typ: typeString(t, fset, field.Type), tag: tag}
		}
	}
	return fields
}

// clientMethods собирает методы клиента по имени.
func clientMethods(file *ast.File) map[string]*ast.FuncDecl {
	methods := make(map[string]*ast.FuncDecl)
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if ok && fn.Recv != nil {
			methods[fn.Name.Name] = fn
		}
	}
	return methods
}

// signature печатает сигнатуру метода без имени.
func signature(t *testing.T, fset *token.FileSet, fn *ast.FuncDecl) string {
	t.Helper()
	var buf bytes.Buffer
	if err := format.Node(&buf, fset, fn.Type); err != nil {
		t.Fatalf("format signature: %v", err)
	}
	return strings.TrimPrefix(buf.String(), "func")
}

func TestGenerateTypes(t *testing.T) {
	src := generate(t, comprehensiveDoc(), clientgen.Options{})
	fset, file := parseGenerated(t, src)

	if file.Name.Name != "client" {
		t.Fatalf("package = %q, want client", file.Name.Name)
	}
	if !strings.Contains(string(src), "// Code generated by clientgen; DO NOT EDIT.") {
		t.Fatal("generated marker is missing")
	}

	user := structFields(t, fset, file, "User")
	wantUser := map[string]fieldInfo{
		"ID":          {typ: "string", tag: `json:"id"`},
		"Name":        {typ: "string", tag: `json:"name,omitempty"`},
		"CreatedAt":   {typ: "time.Time", tag: `json:"created_at"`},
		"ExternalID":  {typ: "*string", tag: `json:"external_id"`},
		"Nickname":    {typ: "*string", tag: `json:"nickname,omitempty"`},
		"Address":     {typ: "Address", tag: `json:"address,omitempty"`},
		"Guardian":    {typ: "*Address", tag: `json:"guardian,omitempty"`},
		"Tags":        {typ: "[]string", tag: `json:"tags,omitempty"`},
		"Meta":        {typ: "map[string]string", tag: `json:"meta,omitempty"`},
		"Note":        {typ: "*string", tag: `json:"note,omitempty"`},
		"Scores":      {typ: "[]float64", tag: `json:"scores,omitempty"`},
		"Active":      {typ: "bool", tag: `json:"active,omitempty"`},
		"Age":         {typ: "int64", tag: `json:"age,omitempty"`},
		"Preferences": {typ: "UserPreferences", tag: `json:"preferences,omitempty"`},
	}
	if len(user) != len(wantUser) {
		t.Fatalf("User fields = %d, want %d: %v", len(user), len(wantUser), user)
	}
	for name, want := range wantUser {
		got, ok := user[name]
		if !ok {
			t.Errorf("User.%s is missing", name)
			continue
		}
		if got.typ != want.typ || got.tag != want.tag {
			t.Errorf("User.%s = %q %s, want %q %s", name, got.typ, got.tag, want.typ, want.tag)
		}
	}

	address := structFields(t, fset, file, "Address")
	if got := address["City"]; got.typ != "string" || got.tag != `json:"city"` {
		t.Fatalf("Address.City = %+v", got)
	}

	// Вложенный inline-объект получает собственное имя.
	preferences := structFields(t, fset, file, "UserPreferences")
	if got := preferences["Theme"]; got.typ != "string" || got.tag != `json:"theme,omitempty"` {
		t.Fatalf("UserPreferences.Theme = %+v", got)
	}

	// Рекурсивная схема разрешается в уже объявленный тип.
	tree := structFields(t, fset, file, "Tree")
	if got := tree["Children"]; got.typ != "[]Tree" || got.tag != `json:"children,omitempty"` {
		t.Fatalf("Tree.Children = %+v", got)
	}

	// Прямой цикл $ref ломается указателем, иначе структура была бы
	// рекурсивной по значению и не компилировалась.
	node := structFields(t, fset, file, "Node")
	if got := node["Value"]; got.typ != "string" || got.tag != `json:"value"` {
		t.Fatalf("Node.Value = %+v", got)
	}
	if got := node["Next"]; got.typ != "*Node" || got.tag != `json:"next,omitempty"` {
		t.Fatalf("Node.Next = %+v", got)
	}

	// Компонентная схема-примитив становится именованным типом.
	status := findType(t, file, "Status")
	if got := typeString(t, fset, status.Type); got != "string" {
		t.Fatalf("Status underlying = %q", got)
	}

	// additionalProperties с inline-объектом даёт map с именованным значением.
	labels := findType(t, file, "Labels")
	if got := typeString(t, fset, labels.Type); got != "map[string]LabelsValue" {
		t.Fatalf("Labels underlying = %q", got)
	}
	labelValue := structFields(t, fset, file, "LabelsValue")
	if got := labelValue["Value"]; got.typ != "string" || got.tag != `json:"value,omitempty"` {
		t.Fatalf("LabelsValue.Value = %+v", got)
	}

	// Клиент и конструктор.
	clientType := findType(t, file, "Client")
	if _, ok := clientType.Type.(*ast.StructType); !ok {
		t.Fatalf("Client is not a struct: %T", clientType.Type)
	}
	newFn := findFunc(t, file, "New")
	if newFn.Recv != nil {
		t.Fatal("New must be a function, not a method")
	}
	if got := typeString(t, fset, newFn.Type.Results.List[0].Type); got != "*Client" {
		t.Fatalf("New result = %q, want *Client", got)
	}
}

func TestGenerateOperations(t *testing.T) {
	src := generate(t, comprehensiveDoc(), clientgen.Options{})
	fset, file := parseGenerated(t, src)
	methods := clientMethods(file)

	want := map[string]string{
		"ListUsers":  "(ctx context.Context, filter *string, limit *int, tags *[]string, since *time.Time) ([]User, error)",
		"CreateUser": "(ctx context.Context, in CreateUser) (User, error)",
		"GetUser":    "(ctx context.Context, id string) (User, error)",
		"PutUser":    "(ctx context.Context, id string, in CreateUser) (User, error)",
		"PatchUser":  "(ctx context.Context, id string, in CreateUser) (User, error)",
		"DeleteUser": "(ctx context.Context, id string) error",
		"GetStatus":  "(ctx context.Context) (GetStatusResponse, error)",
	}
	if len(methods) != len(want) {
		t.Fatalf("methods = %d, want %d: %v", len(methods), len(want), methodNames(methods))
	}
	for name, wantSignature := range want {
		fn, ok := methods[name]
		if !ok {
			t.Errorf("method %s is missing", name)
			continue
		}
		if got := signature(t, fset, fn); got != wantSignature {
			t.Errorf("%s signature = %q, want %q", name, got, wantSignature)
		}
		receiver := typeString(t, fset, fn.Recv.List[0].Type)
		if receiver != "*Client" {
			t.Errorf("%s receiver = %q, want *Client", name, receiver)
		}
	}

	// header/cookie-параметры пропущены и отмечены комментарием.
	doc := ""
	if methods["ListUsers"].Doc != nil {
		doc = methods["ListUsers"].Doc.Text()
	}
	for _, note := range []string{`Пропущен header-параметр "X-Trace".`, `Пропущен cookie-параметр "session".`} {
		if !strings.Contains(doc, note) {
			t.Errorf("ListUsers doc does not contain %q:\n%s", note, doc)
		}
	}

	// Ответ без content (204) даёт метод только с error.
	deleteCall := ""
	if methods["DeleteUser"].Body != nil {
		var buf bytes.Buffer
		if err := format.Node(&buf, fset, methods["DeleteUser"].Body); err != nil {
			t.Fatal(err)
		}
		deleteCall = buf.String()
	}
	for _, fragment := range []string{"httpc.Delete[struct{}]", `fmt.Sprintf("/users/%v", id)`} {
		if !strings.Contains(deleteCall, fragment) {
			t.Errorf("DeleteUser body lacks %q:\n%s", fragment, deleteCall)
		}
	}

	// Inline-объект ответа объявлен именованным типом.
	response := structFields(t, fset, file, "GetStatusResponse")
	if got := response["Ok"]; got.typ != "bool" || got.tag != `json:"ok"` {
		t.Fatalf("GetStatusResponse.Ok = %+v", got)
	}
	if got := response["Message"]; got.typ != "string" || got.tag != `json:"message,omitempty"` {
		t.Fatalf("GetStatusResponse.Message = %+v", got)
	}

	text := string(src)
	for _, fragment := range []string{
		"if filter != nil {",
		`q.Set("filter", fmt.Sprint(*filter))`,
		`q.Add("tags", fmt.Sprint(v))`,
		`q.Set("since", (*since).Format(time.RFC3339))`,
		`path += "?" + q.Encode()`,
		`httpc.Get[[]User](ctx, c.c, path)`,
	} {
		if !strings.Contains(text, fragment) {
			t.Errorf("generated source lacks %q", fragment)
		}
	}
}

func methodNames(methods map[string]*ast.FuncDecl) []string {
	names := make([]string, 0, len(methods))
	for name := range methods {
		names = append(names, name)
	}
	return names
}

func TestGenerateStable(t *testing.T) {
	doc := comprehensiveDoc()
	first := generate(t, doc, clientgen.Options{})
	second := generate(t, doc, clientgen.Options{})
	if !bytes.Equal(first, second) {
		t.Fatal("generation is not stable: two runs differ")
	}
}

func TestGenerateCustomOptions(t *testing.T) {
	src := generate(t, comprehensiveDoc(), clientgen.Options{Package: "api", ClientType: "APIClient"})
	fset, file := parseGenerated(t, src)

	if file.Name.Name != "api" {
		t.Fatalf("package = %q, want api", file.Name.Name)
	}
	clientType := findType(t, file, "APIClient")
	if _, ok := clientType.Type.(*ast.StructType); !ok {
		t.Fatalf("APIClient is not a struct: %T", clientType.Type)
	}
	newFn := findFunc(t, file, "New")
	if got := typeString(t, fset, newFn.Type.Results.List[0].Type); got != "*APIClient" {
		t.Fatalf("New result = %q, want *APIClient", got)
	}
	getUser := clientMethods(file)["GetUser"]
	if getUser == nil {
		t.Fatal("GetUser is missing")
	}
	if got := typeString(t, fset, getUser.Recv.List[0].Type); got != "*APIClient" {
		t.Fatalf("GetUser receiver = %q, want *APIClient", got)
	}
}

func TestGenerateUnknownRef(t *testing.T) {
	doc := map[string]any{
		"components": map[string]any{"schemas": map[string]any{
			"Broken": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"missing": ref("Missing"),
				},
			},
		}},
	}
	_, err := clientgen.Generate(doc, clientgen.Options{})
	if err == nil {
		t.Fatal("Generate succeeded on unknown $ref")
	}
	if !strings.Contains(err.Error(), "unknown $ref") {
		t.Fatalf("error = %v, want unknown $ref", err)
	}
}

func TestGenerateUnsupportedSchema(t *testing.T) {
	cases := map[string]map[string]any{
		"oneOf": {
			"components": map[string]any{"schemas": map[string]any{
				"Broken": map[string]any{
					"oneOf": []any{
						map[string]any{"type": "string"},
						map[string]any{"type": "integer"},
					},
				},
			}},
		},
		"unknown type": {
			"components": map[string]any{"schemas": map[string]any{
				"Broken": map[string]any{"type": "mystery"},
			}},
		},
	}
	for name, doc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := clientgen.Generate(doc, clientgen.Options{})
			if err == nil {
				t.Fatal("Generate succeeded on unsupported schema")
			}
		})
	}
}

func TestGenerateInvalidOptions(t *testing.T) {
	doc := map[string]any{"paths": map[string]any{}}
	if _, err := clientgen.Generate(nil, clientgen.Options{}); err == nil {
		t.Fatal("Generate(nil) succeeded")
	}
	if _, err := clientgen.Generate(doc, clientgen.Options{Package: "bad-name"}); err == nil {
		t.Fatal("Generate with invalid package succeeded")
	}
	if _, err := clientgen.Generate(doc, clientgen.Options{ClientType: "apiClient"}); err == nil {
		t.Fatal("Generate with unexported client type succeeded")
	}
}

func TestGenerateWithoutOperations(t *testing.T) {
	src := generate(t, map[string]any{}, clientgen.Options{})
	_, file := parseGenerated(t, src)

	if got := len(clientMethods(file)); got != 0 {
		t.Fatalf("methods = %d, want 0", got)
	}
	if strings.Contains(string(src), `"context"`) {
		t.Fatal("context import must be omitted when there are no methods")
	}
	findType(t, file, "Client")
}

func TestGenerateFallbackMethodName(t *testing.T) {
	doc := map[string]any{
		"paths": map[string]any{
			"/things/{id}": map[string]any{
				"get": map[string]any{
					"responses": map[string]any{
						"204": map[string]any{"description": "No Content"},
					},
				},
			},
		},
	}
	src := generate(t, doc, clientgen.Options{})
	fset, file := parseGenerated(t, src)
	methods := clientMethods(file)
	if _, ok := methods["GetThingsByID"]; !ok {
		t.Fatalf("fallback method is missing: %v", methodNames(methods))
	}
	if got := signature(t, fset, methods["GetThingsByID"]); got != "(ctx context.Context, id string) error" {
		t.Fatalf("signature = %q", got)
	}
	if !strings.Contains(string(src), `fmt.Sprintf("/things/%v", id)`) {
		t.Fatal("path parameter is not formatted")
	}
}

// --- интеграция с openapi.Generate ---

type APIAddress struct {
	City string `json:"city"`
}

type APIUser struct {
	ID        string      `json:"id" validate:"required"`
	Name      string      `json:"name,omitempty"`
	Age       int         `json:"age,omitempty"`
	Address   *APIAddress `json:"address,omitempty"`
	CreatedAt time.Time   `json:"created_at" validate:"required"`
}

type APIGetUserIn struct {
	ID      string `path:"id"`
	Filter  string `query:"filter" validate:"required"`
	Verbose bool   `query:"verbose"`
	Trace   string `header:"X-Trace"`
	Session string `cookie:"sid"`
}

type APICreateUser struct {
	Name string `json:"name" validate:"required"`
}

type APICreateIn struct {
	Body APICreateUser `body:""`
}

func TestGenerateFromOpenAPI(t *testing.T) {
	router := web.NewRouter()
	router.GET("/users/{id}", func(context.Context, *APIGetUserIn) (*APIUser, error) {
		return &APIUser{}, nil
	})
	router.POST("/users", func(context.Context, *APICreateIn) (*APIUser, error) {
		return &APIUser{}, nil
	})
	router.GET("/health", func(context.Context) error { return nil })
	if err := router.FreezeDefault(); err != nil {
		t.Fatalf("FreezeDefault: %v", err)
	}

	doc := openapi.Generate(router.Routes(), openapi.Info{Title: "test", Version: "1.0"})
	src := generate(t, doc, clientgen.Options{})
	fset, file := parseGenerated(t, src)
	methods := clientMethods(file)

	want := map[string]string{
		"GetHealth":  "(ctx context.Context) error",
		"GetUsersID": "(ctx context.Context, id string, filter string, verbose *bool) (APIUser, error)",
		"PostUsers":  "(ctx context.Context, in APICreateUser) (APIUser, error)",
	}
	for name, wantSignature := range want {
		fn, ok := methods[name]
		if !ok {
			t.Errorf("method %s is missing: %v", name, methodNames(methods))
			continue
		}
		if got := signature(t, fset, fn); got != wantSignature {
			t.Errorf("%s signature = %q, want %q", name, got, wantSignature)
		}
	}

	user := structFields(t, fset, file, "APIUser")
	checks := map[string]fieldInfo{
		"ID":        {typ: "string", tag: `json:"id"`},
		"Name":      {typ: "string", tag: `json:"name,omitempty"`},
		"Age":       {typ: "int", tag: `json:"age,omitempty"`},
		"Address":   {typ: "APIAddress", tag: `json:"address,omitempty"`},
		"CreatedAt": {typ: "time.Time", tag: `json:"created_at"`},
	}
	for name, wantField := range checks {
		got, ok := user[name]
		if !ok {
			t.Errorf("APIUser.%s is missing", name)
			continue
		}
		if got != wantField {
			t.Errorf("APIUser.%s = %+v, want %+v", name, got, wantField)
		}
	}

	docText := ""
	if getUsers, ok := methods["GetUsersID"]; ok && getUsers.Doc != nil {
		docText = getUsers.Doc.Text()
	}
	for _, note := range []string{`Пропущен header-параметр "X-Trace".`, `Пропущен cookie-параметр "sid".`} {
		if !strings.Contains(docText, note) {
			t.Errorf("GetUsersID doc lacks %q:\n%s", note, docText)
		}
	}
}

// TestGeneratedCodeBuilds пишет сгенерированный пакет во временный модуль с
// replace на корень репозитория и собирает его настоящим go build.
func TestGeneratedCodeBuilds(t *testing.T) {
	if testing.Short() {
		t.Skip("go build is skipped in -short mode")
	}
	goTool, err := exec.LookPath("go")
	if err != nil {
		t.Skipf("go toolchain is not available: %v", err)
	}

	root := moduleRoot(t)
	src := generate(t, comprehensiveDoc(), clientgen.Options{})

	dir := t.TempDir()
	clientDir := filepath.Join(dir, "client")
	if err := os.MkdirAll(clientDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(clientDir, "client.go"), src, 0o644); err != nil {
		t.Fatalf("write client.go: %v", err)
	}

	// Пакет без операций тоже должен компилироваться (импорт context не нужен).
	emptyDir := filepath.Join(dir, "emptyclient")
	if err := os.MkdirAll(emptyDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	empty := generate(t, map[string]any{}, clientgen.Options{Package: "emptyclient"})
	if err := os.WriteFile(filepath.Join(emptyDir, "client.go"), empty, 0o644); err != nil {
		t.Fatalf("write empty client.go: %v", err)
	}

	replacePath := filepath.ToSlash(root)
	if strings.ContainsAny(replacePath, " \t") {
		replacePath = strconv.Quote(replacePath)
	}
	goMod := fmt.Sprintf("module clientgenbuild\n\ngo 1.27.5\n\nrequire github.com/baibeicha/flecta v0.0.0\n\nreplace github.com/baibeicha/flecta => %s\n", replacePath)
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(goMod), 0o644); err != nil {
		t.Fatalf("write go.mod: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, goTool, "build", "./...")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off", "GO111MODULE=on", "GOFLAGS=")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build generated client: %v\n%s", err, out)
	}
}

// moduleRoot поднимается от каталога теста к корню модуля.
func moduleRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Skip("runtime.Caller is unavailable")
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..", ".."))
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Skipf("module root not found at %s: %v", root, err)
	}
	return root
}
