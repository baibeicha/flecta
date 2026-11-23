// Package openapi — минимальная генерация OpenAPI 3.1 из таблицы маршрутов.
package openapi

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	jsonv2 "encoding/json/v2"

	"github.com/baibeicha/flecta/web"
)

var (
	timeType     = reflect.TypeFor[time.Time]()
	durationType = reflect.TypeFor[time.Duration]()
	bodyType     = reflect.TypeFor[web.ResponseBody]()
)

const (
	schemaRefPrefix = "#/components/schemas/"
	maxSchemaDepth  = 4
)

// Info — метаданные спецификации.
type Info struct {
	Title       string
	Version     string
	Description string
}

// SecurityScheme — схема безопасности OpenAPI.
type SecurityScheme struct {
	Type         string
	Description  string
	Name         string
	In           string
	Scheme       string
	BearerFormat string
}

// Option настраивает генерацию (схемы безопасности, требования).
type Option func(*generator)

// WithBearerAuth добавляет схему bearerAuth и требование JWT для всех операций.
func WithBearerAuth(description string) Option {
	return func(g *generator) {
		g.schemes["bearerAuth"] = SecurityScheme{
			Type:         "http",
			Scheme:       "bearer",
			BearerFormat: "JWT",
			Description:  description,
		}
		g.security = append(g.security, map[string][]string{"bearerAuth": {}})
	}
}

// WithSecurityScheme добавляет произвольную схему безопасности.
func WithSecurityScheme(name string, scheme SecurityScheme) Option {
	return func(g *generator) { g.schemes[name] = scheme }
}

// WithSecurityRequirement добавляет глобальное требование безопасности.
func WithSecurityRequirement(name string, scopes ...string) Option {
	return func(g *generator) {
		g.security = append(g.security, map[string][]string{name: scopes})
	}
}

// generator собирает документ и найденные именованные схемы.
type generator struct {
	schemas  map[string]any
	schemes  map[string]SecurityScheme
	security []map[string][]string
}

// Generate строит документ OpenAPI по зарегистрированным маршрутам.
func Generate(routes []*web.Route, info Info, opts ...Option) map[string]any {
	g := &generator{
		schemas: make(map[string]any),
		schemes: make(map[string]SecurityScheme),
	}
	for _, o := range opts {
		o(g)
	}

	paths := make(map[string]any, len(routes))
	for _, rt := range routes {
		path := pathOf(rt.Pattern)
		item, ok := paths[path].(map[string]any)
		if !ok {
			item = map[string]any{}
			paths[path] = item
		}
		item[strings.ToLower(rt.Method)] = g.operation(rt)
	}

	doc := map[string]any{
		"openapi": "3.1.0",
		"info": map[string]any{
			"title":       strOr(info.Title, "flecta api"),
			"version":     strOr(info.Version, "0.0.0"),
			"description": info.Description,
		},
		"paths": paths,
	}

	if len(g.schemas) > 0 || len(g.schemes) > 0 {
		components := map[string]any{}
		if len(g.schemas) > 0 {
			components["schemas"] = g.schemas
		}
		if len(g.schemes) > 0 {
			schemes := make(map[string]any, len(g.schemes))
			for name, scheme := range g.schemes {
				schemes[name] = securitySchemeMap(scheme)
			}
			components["securitySchemes"] = schemes
		}
		doc["components"] = components
	}
	return doc
}

func securitySchemeMap(s SecurityScheme) map[string]any {
	m := map[string]any{"type": s.Type}
	if s.Description != "" {
		m["description"] = s.Description
	}
	if s.Name != "" {
		m["name"] = s.Name
	}
	if s.In != "" {
		m["in"] = s.In
	}
	if s.Scheme != "" {
		m["scheme"] = s.Scheme
	}
	if s.BearerFormat != "" {
		m["bearerFormat"] = s.BearerFormat
	}
	return m
}

// Handler отдаёт документ как JSON (совместим с web-хендлером).
func Handler(routes []*web.Route, info Info, opts ...Option) any {
	doc := Generate(routes, info, opts...)
	return func(context.Context) (any, error) { return doc, nil }
}

// HandlerYAML отдаёт документ как YAML (web.Raw + Content-Type: application/yaml).
func HandlerYAML(routes []*web.Route, info Info, opts ...Option) any {
	doc := Generate(routes, info, opts...)
	return web.Raw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		body, err := MarshalYAML(doc)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/yaml")
		_, _ = w.Write(body)
	}))
}

func (g *generator) operation(rt *web.Route) map[string]any {
	op := map[string]any{
		"operationId": strings.ToLower(rt.Method) + strings.ReplaceAll(strings.Trim(rt.Pattern, "/"), "/", "_"),
		"responses":   map[string]any{},
	}

	var params []any
	in := rt.InType()
	if in != nil {
		in = in.Elem()
		for i := 0; i < in.NumField(); i++ {
			f := in.Field(i)
			if !f.IsExported() {
				continue
			}
			if _, ok := f.Tag.Lookup("body"); ok {
				continue
			}
			for _, loc := range []string{"path", "query", "header", "cookie"} {
				name := f.Tag.Get(loc)
				if name == "" {
					continue
				}
				param := map[string]any{
					"name":   name,
					"in":     loc,
					"schema": g.schemaOf(f.Type, 0),
				}
				if loc == "path" || hasRule(f.Tag.Get("validate"), "required") {
					param["required"] = true
				}
				params = append(params, param)
			}
		}
	}
	if len(params) > 0 {
		op["parameters"] = params
	}

	if body := bodyTypeOf(in); body != nil {
		op["requestBody"] = map[string]any{
			"required": true,
			"content": map[string]any{
				"application/json": map[string]any{"schema": g.schemaOf(body, 0)},
			},
		}
	}

	responses := op["responses"].(map[string]any)
	out := rt.OutType()
	if out != nil && out != bodyType {
		responses["200"] = map[string]any{
			"description": "OK",
			"content": map[string]any{
				"application/json": map[string]any{"schema": g.schemaOf(out, 0)},
			},
		}
	} else {
		responses["204"] = map[string]any{"description": "No Content"}
	}
	responses["400"] = errorResponse("validation failed")
	responses["401"] = errorResponse("unauthorized")
	responses["404"] = errorResponse("not found")
	responses["500"] = errorResponse("internal error")

	if len(g.security) > 0 {
		op["security"] = g.security
	}

	return op
}

func errorResponse(desc string) map[string]any {
	return map[string]any{
		"description": desc,
		"content": map[string]any{
			"application/json": map[string]any{
				"schema": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"error": map[string]any{"type": "string"},
						"fields": map[string]any{
							"type": "array",
							"items": map[string]any{
								"type": "object",
								"properties": map[string]any{
									"field": map[string]any{"type": "string"},
									"code":  map[string]any{"type": "string"},
								},
								"required": []string{"field", "code"},
							},
						},
					},
				},
			},
		},
	}
}

func bodyTypeOf(in reflect.Type) reflect.Type {
	if in == nil {
		return nil
	}
	for i := 0; i < in.NumField(); i++ {
		f := in.Field(i)
		if !f.IsExported() {
			continue
		}
		if _, ok := f.Tag.Lookup("body"); ok {
			t := f.Type
			for t.Kind() == reflect.Ptr {
				t = t.Elem()
			}
			return t
		}
	}
	return nil
}

func (g *generator) schemaOf(t reflect.Type, depth int) map[string]any {
	if t == nil || depth > maxSchemaDepth {
		return map[string]any{}
	}
	for t.Kind() == reflect.Ptr {
		t = t.Elem()
	}

	switch t {
	case timeType:
		return map[string]any{"type": "string", "format": "date-time"}
	case durationType:
		return map[string]any{"type": "string", "example": "5s"}
	}

	if t.Kind() == reflect.Struct {
		if t == bodyType {
			return map[string]any{"type": "object"}
		}
		// Именованные структуры живут в components.schemas, ссылки — $ref.
		if t.Name() != "" {
			return g.ref(t)
		}
	}

	switch t.Kind() {
	case reflect.String:
		if t.Name() == "Secret" {
			return map[string]any{"type": "string", "format": "password"}
		}
		return map[string]any{"type": "string"}

	case reflect.Bool:
		return map[string]any{"type": "boolean"}

	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return map[string]any{"type": "integer"}

	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return map[string]any{"type": "integer", "minimum": 0}

	case reflect.Float32, reflect.Float64:
		return map[string]any{"type": "number"}

	case reflect.Slice, reflect.Array:
		if t.Elem().Kind() == reflect.Uint8 {
			return map[string]any{"type": "string", "format": "byte"}
		}
		return map[string]any{"type": "array", "items": g.schemaOf(t.Elem(), depth+1)}

	case reflect.Map:
		return map[string]any{"type": "object", "additionalProperties": g.schemaOf(t.Elem(), depth+1)}

	case reflect.Interface:
		return map[string]any{}

	case reflect.Struct:
		return g.objectSchema(t, depth)
	}
	return map[string]any{}
}

// ref регистрирует именованный структурный тип в components.schemas и
// возвращает ссылку на него. Схема регистрируется ровно один раз.
func (g *generator) ref(t reflect.Type) map[string]any {
	name := t.Name()
	if _, ok := g.schemas[name]; !ok {
		// Заглушка разрывает рекурсию у самоссылающихся типов.
		g.schemas[name] = map[string]any{}
		g.schemas[name] = g.objectSchema(t, 0)
	}
	return map[string]any{"$ref": schemaRefPrefix + name}
}

func (g *generator) objectSchema(t reflect.Type, depth int) map[string]any {
	props := make(map[string]any, t.NumField())
	var required []any
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		name := jsonName(f)
		if name == "-" {
			continue
		}
		props[name] = g.schemaOf(f.Type, depth+1)
		if hasRule(f.Tag.Get("validate"), "required") {
			required = append(required, name)
		}
	}
	schema := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

func jsonName(f reflect.StructField) string {
	tag := f.Tag.Get("json")
	if tag == "" {
		return f.Name
	}
	name, _, _ := strings.Cut(tag, ",")
	if name == "" {
		return f.Name
	}
	return name
}

func hasRule(tag, rule string) bool {
	for _, part := range strings.Split(tag, ",") {
		if strings.TrimSpace(part) == rule {
			return true
		}
	}
	return false
}

func pathOf(pattern string) string {
	return strings.ReplaceAll(pattern, "{path...}", "{path}")
}

func strOr(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// Marshal возвращает документ в виде JSON.
func Marshal(doc map[string]any) ([]byte, error) {
	return jsonv2.Marshal(doc)
}

// MarshalYAML возвращает документ в виде YAML.
//
// Поддерживаются map[string]any, []any (а также []string), string, bool,
// целые и дробные числа и nil. Ключи сортируются, отступ — 2 пробела,
// строки квотируются только когда без кавычек YAML истолкует их иначе.
func MarshalYAML(doc map[string]any) ([]byte, error) {
	if doc == nil {
		return []byte("null\n"), nil
	}
	var b strings.Builder
	if len(doc) == 0 {
		b.WriteString("{}\n")
		return []byte(b.String()), nil
	}
	if err := writeYAMLMap(&b, doc, 0); err != nil {
		return nil, err
	}
	return []byte(b.String()), nil
}

func writeYAMLMap(b *strings.Builder, m map[string]any, indent int) error {
	for _, key := range sortedKeys(m) {
		writeYAMLIndent(b, indent)
		if err := writeYAMLMapEntry(b, key, m[key], indent); err != nil {
			return err
		}
	}
	return nil
}

func writeYAMLMapEntry(b *strings.Builder, key string, value any, indent int) error {
	b.WriteString(yamlString(key))
	b.WriteByte(':')
	return writeYAMLValue(b, value, indent)
}

func writeYAMLValue(b *strings.Builder, value any, indent int) error {
	switch v := value.(type) {
	case map[string]any:
		if len(v) == 0 {
			b.WriteString(" {}\n")
			return nil
		}
		b.WriteByte('\n')
		return writeYAMLMap(b, v, indent+1)
	}

	if list, ok := yamlList(value); ok {
		if len(list) == 0 {
			b.WriteString(" []\n")
			return nil
		}
		b.WriteByte('\n')
		for _, item := range list {
			if err := writeYAMLListItem(b, item, indent+1); err != nil {
				return err
			}
		}
		return nil
	}

	scalar, err := yamlScalar(value)
	if err != nil {
		return err
	}
	b.WriteByte(' ')
	b.WriteString(scalar)
	b.WriteByte('\n')
	return nil
}

func writeYAMLListItem(b *strings.Builder, item any, indent int) error {
	writeYAMLIndent(b, indent)
	b.WriteByte('-')
	switch v := item.(type) {
	case map[string]any:
		if len(v) == 0 {
			b.WriteString(" {}\n")
			return nil
		}
		keys := sortedKeys(v)
		b.WriteByte(' ')
		if err := writeYAMLMapEntry(b, keys[0], v[keys[0]], indent+1); err != nil {
			return err
		}
		for _, key := range keys[1:] {
			writeYAMLIndent(b, indent+1)
			if err := writeYAMLMapEntry(b, key, v[key], indent+1); err != nil {
				return err
			}
		}
		return nil
	}

	if list, ok := yamlList(item); ok {
		if len(list) == 0 {
			b.WriteString(" []\n")
			return nil
		}
		b.WriteByte('\n')
		for _, sub := range list {
			if err := writeYAMLListItem(b, sub, indent+1); err != nil {
				return err
			}
		}
		return nil
	}

	scalar, err := yamlScalar(item)
	if err != nil {
		return err
	}
	b.WriteByte(' ')
	b.WriteString(scalar)
	b.WriteByte('\n')
	return nil
}

func writeYAMLIndent(b *strings.Builder, indent int) {
	for i := 0; i < indent; i++ {
		b.WriteString("  ")
	}
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func yamlList(value any) ([]any, bool) {
	switch v := value.(type) {
	case []any:
		return v, true
	case []string:
		list := make([]any, len(v))
		for i, s := range v {
			list[i] = s
		}
		return list, true
	}
	return nil, false
}

func yamlScalar(value any) (string, error) {
	switch v := value.(type) {
	case nil:
		return "null", nil
	case string:
		return yamlString(v), nil
	case bool:
		if v {
			return "true", nil
		}
		return "false", nil
	}

	rv := reflect.ValueOf(value)
	switch rv.Kind() {
	case reflect.String:
		return yamlString(rv.String()), nil
	case reflect.Bool:
		if rv.Bool() {
			return "true", nil
		}
		return "false", nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return strconv.FormatInt(rv.Int(), 10), nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return strconv.FormatUint(rv.Uint(), 10), nil
	case reflect.Float32:
		return formatYAMLFloat(rv.Float(), 32), nil
	case reflect.Float64:
		return formatYAMLFloat(rv.Float(), 64), nil
	}
	return "", fmt.Errorf("openapi: yaml: unsupported type %T", value)
}

func formatYAMLFloat(f float64, bits int) string {
	switch {
	case math.IsNaN(f):
		return ".nan"
	case math.IsInf(f, 1):
		return ".inf"
	case math.IsInf(f, -1):
		return "-.inf"
	}
	s := strconv.FormatFloat(f, 'g', -1, bits)
	if !strings.ContainsAny(s, ".eE") {
		s += ".0"
	}
	return s
}

func yamlString(s string) string {
	if yamlPlainString(s) {
		return s
	}
	return strconv.Quote(s)
}

// yamlPlainString сообщает, можно ли вывести строку без кавычек.
// Числоподобные строки и строки, начинающиеся с индикатора YAML, квотируются.
func yamlPlainString(s string) bool {
	if s == "" || strings.TrimSpace(s) != s {
		return false
	}
	switch s[0] {
	case '-', '?', ':', ',', '[', ']', '{', '}', '#', '&', '*', '!', '|', '>', '\'', '"', '%', '@', '`':
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 || c == 0x7f {
			return false
		}
		switch c {
		case ':', '#', '[', ']', '{', '}', ',', '&', '*', '!', '|', '>', '\'', '"', '%', '@', '`', '\\':
			return false
		}
	}
	switch strings.ToLower(s) {
	case "null", "~", "true", "false", "yes", "no", "on", "off", "y", "n", ".inf", "-.inf", ".nan":
		return false
	}
	return !yamlNumberLike(s)
}

func yamlNumberLike(s string) bool {
	if _, err := strconv.ParseInt(s, 0, 64); err == nil {
		return true
	}
	if _, err := strconv.ParseUint(s, 0, 64); err == nil {
		return true
	}
	if _, err := strconv.ParseFloat(s, 64); err == nil {
		return true
	}
	return false
}
