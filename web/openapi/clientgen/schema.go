package clientgen

import (
	"fmt"
	"sort"
	"strings"
)

// typeOf превращает схему OpenAPI в Go-выражение типа. Nullable-схемы
// становятся указателями (кроме any, где nil уже допустим).
func (g *generator) typeOf(schema map[string]any, hint string) (string, error) {
	typ, nullable, err := g.baseType(schema, hint)
	if err != nil {
		return "", err
	}
	if nullable && typ != "any" && !strings.HasPrefix(typ, "*") {
		typ = "*" + typ
	}
	return typ, nil
}

// declareNamed создаёт объявление компонентной схемы с заранее
// зарезервированным именем name.
func (g *generator) declareNamed(name string, schema map[string]any) error {
	rawType, _, err := g.schemaTypeOf(schema)
	if err != nil {
		return err
	}
	props, hasProps, err := propertiesOf(schema)
	if err != nil {
		return err
	}
	if (rawType == "" || rawType == "object") && objectAsStruct(schema, props, hasProps) {
		return g.declareStruct(name, schema, props)
	}
	underlying, err := g.typeOf(schema, name)
	if err != nil {
		return err
	}
	if target, ok := g.refTarget(schema); ok && g.recursiveRefs[name][target] && !strings.HasPrefix(underlying, "*") {
		underlying = "*" + underlying
	}
	g.decls[name] = &typeDecl{underlying: underlying}
	return nil
}

// declareStruct заполняет объявление структуры. Поля обходятся в
// алфавитном порядке JSON-имён; required-поля не получают omitempty.
func (g *generator) declareStruct(name string, schema map[string]any, props map[string]any) error {
	required, err := requiredOf(schema)
	if err != nil {
		return err
	}

	used := make(map[string]bool, len(props))
	fields := make([]fieldDecl, 0, len(props))
	for _, prop := range sortedKeys(props) {
		propSchema, ok := props[prop].(map[string]any)
		if !ok {
			if props[prop] != nil {
				return fmt.Errorf("property %q must be a schema object", prop)
			}
			propSchema = map[string]any{}
		}
		fieldName := uniqueFieldName(used, exportName(prop))
		typ, err := g.propertyType(name, propSchema, name+fieldName)
		if err != nil {
			return fmt.Errorf("property %q: %w", prop, err)
		}
		fields = append(fields, fieldDecl{
			name: fieldName,
			typ:  typ,
			tag:  jsonTag(prop, !required[prop]),
		})
	}
	g.decls[name] = &typeDecl{fields: fields}
	return nil
}

// propertyType строит тип поля. Если поле замыкает цикл прямых $ref,
// оно становится указателем — иначе Go не смог бы вычислить размер типа.
func (g *generator) propertyType(parent string, schema map[string]any, hint string) (string, error) {
	typ, err := g.typeOf(schema, hint)
	if err != nil {
		return "", err
	}
	target, ok := g.refTarget(schema)
	if !ok {
		return typ, nil
	}
	if g.recursiveRefs[parent][target] && !strings.HasPrefix(typ, "*") {
		typ = "*" + typ
	}
	return typ, nil
}

// refTarget возвращает Go-имя цели прямого $ref.
func (g *generator) refTarget(schema map[string]any) (string, bool) {
	ref, ok := schema["$ref"].(string)
	if !ok {
		return "", false
	}
	target, err := g.resolveRef(ref)
	if err != nil {
		return "", false
	}
	return target, true
}

// propertiesOf читает properties, отличая отсутствие от неверного типа.
func propertiesOf(schema map[string]any) (map[string]any, bool, error) {
	v, ok := schema["properties"]
	if !ok || v == nil {
		return nil, false, nil
	}
	props, ok := v.(map[string]any)
	if !ok {
		return nil, false, fmt.Errorf("properties must be an object")
	}
	return props, true, nil
}

// requiredOf собирает множество обязательных свойств.
func requiredOf(schema map[string]any) (map[string]bool, error) {
	v, ok := schema["required"]
	if !ok || v == nil {
		return nil, nil
	}

	var items []any
	switch list := v.(type) {
	case []any:
		items = list
	case []string:
		for _, name := range list {
			items = append(items, name)
		}
	default:
		return nil, fmt.Errorf("required must be an array of strings")
	}

	required := make(map[string]bool, len(items))
	for _, item := range items {
		name, ok := item.(string)
		if !ok {
			return nil, fmt.Errorf("required must contain only strings")
		}
		required[name] = true
	}
	return required, nil
}

// schemaTypeOf возвращает базовый type схемы и признак nullable
// (из type: [..., "null"] или nullable: true).
func (g *generator) schemaTypeOf(schema map[string]any) (string, bool, error) {
	typ, nullable, err := rawTypeOf(schema)
	if err != nil {
		return "", false, err
	}
	flag, err := nullableFlag(schema)
	if err != nil {
		return "", false, err
	}
	return typ, nullable || flag, nil
}

// rawTypeOf разбирает поле type, включая union-запись ["string", "null"].
func rawTypeOf(schema map[string]any) (string, bool, error) {
	v, ok := schema["type"]
	if !ok || v == nil {
		return "", false, nil
	}

	switch typ := v.(type) {
	case string:
		return typ, false, nil
	case []string:
		return unionType(typ)
	case []any:
		names := make([]string, 0, len(typ))
		for _, item := range typ {
			name, ok := item.(string)
			if !ok {
				return "", false, fmt.Errorf("type must be a string or an array of strings")
			}
			names = append(names, name)
		}
		return unionType(names)
	default:
		return "", false, fmt.Errorf("type must be a string or an array of strings")
	}
}

// unionType сводит type-массив к одному непустому типу плюс nullable.
func unionType(names []string) (string, bool, error) {
	var (
		found    string
		nullable bool
	)
	for _, name := range names {
		if name == "null" {
			nullable = true
			continue
		}
		if found != "" && found != name {
			return "", false, fmt.Errorf("union type is not supported")
		}
		found = name
	}
	return found, nullable, nil
}

// nullableFlag читает необязательный булев nullable.
func nullableFlag(schema map[string]any) (bool, error) {
	v, ok := schema["nullable"]
	if !ok || v == nil {
		return false, nil
	}
	flag, ok := v.(bool)
	if !ok {
		return false, fmt.Errorf("nullable must be a boolean")
	}
	return flag, nil
}

// checkCombinators отвергает составные схемы: клиент по ним не строится.
func checkCombinators(schema map[string]any) error {
	for _, key := range []string{"oneOf", "anyOf", "allOf"} {
		if _, ok := schema[key]; ok {
			return fmt.Errorf("%s is not supported", key)
		}
	}
	return nil
}

// baseType возвращает Go-тип схемы без обёртки nullable-указателем.
func (g *generator) baseType(schema map[string]any, hint string) (string, bool, error) {
	if ref, ok := schema["$ref"]; ok {
		refText, ok := ref.(string)
		if !ok {
			return "", false, fmt.Errorf("$ref must be a string")
		}
		name, err := g.resolveRef(refText)
		if err != nil {
			return "", false, err
		}
		nullable, err := nullableFlag(schema)
		if err != nil {
			return "", false, err
		}
		return name, nullable, nil
	}

	if err := checkCombinators(schema); err != nil {
		return "", false, err
	}

	typ, nullable, err := g.schemaTypeOf(schema)
	if err != nil {
		return "", false, err
	}
	if typ == "" {
		switch {
		case hasKey(schema, "properties"), hasKey(schema, "additionalProperties"):
			typ = "object"
		case hasKey(schema, "items"), hasKey(schema, "prefixItems"):
			typ = "array"
		}
	}

	switch typ {
	case "string":
		if format, _ := schema["format"].(string); format == "date-time" {
			g.imports.needTime = true
			return "time.Time", nullable, nil
		}
		return "string", nullable, nil

	case "integer":
		switch format, _ := schema["format"].(string); format {
		case "int32":
			return "int32", nullable, nil
		case "int64":
			return "int64", nullable, nil
		default:
			return "int", nullable, nil
		}

	case "number":
		if format, _ := schema["format"].(string); format == "float" {
			return "float32", nullable, nil
		}
		return "float64", nullable, nil

	case "boolean":
		return "bool", nullable, nil

	case "array":
		typ, err := g.arrayType(schema, hint)
		if err != nil {
			return "", false, err
		}
		return typ, nullable, nil

	case "object":
		props, hasProps, err := propertiesOf(schema)
		if err != nil {
			return "", false, err
		}
		if objectAsStruct(schema, props, hasProps) {
			name := g.uniqueTypeName(hint)
			if err := g.declareStruct(name, schema, props); err != nil {
				return "", false, err
			}
			return name, nullable, nil
		}
		typ, err := g.mapType(schema, hint)
		if err != nil {
			return "", false, err
		}
		return typ, nullable, nil

	case "", "null":
		return "any", nullable || typ == "null", nil

	default:
		return "", false, fmt.Errorf("unsupported schema type %q", typ)
	}
}

// objectAsStruct сообщает, что объект описывается структурой, а не map.
// Пустой properties с additionalProperties — это словарь, а не пустая
// структура.
func objectAsStruct(schema map[string]any, props map[string]any, hasProps bool) bool {
	if !hasProps {
		return false
	}
	if len(props) > 0 {
		return true
	}
	return !hasKey(schema, "additionalProperties")
}

// arrayType строит []T по items.
func (g *generator) arrayType(schema map[string]any, hint string) (string, error) {
	if _, ok := schema["prefixItems"]; ok {
		return "", fmt.Errorf("prefixItems is not supported")
	}
	items, ok := schema["items"]
	if !ok || items == nil {
		return "[]any", nil
	}
	itemSchema, ok := items.(map[string]any)
	if !ok {
		return "", fmt.Errorf("items must be a schema object")
	}
	elem, err := g.typeOf(itemSchema, hint+"Item")
	if err != nil {
		return "", fmt.Errorf("items: %w", err)
	}
	return "[]" + elem, nil
}

// mapType строит map[string]T по additionalProperties либо свободный
// map[string]any, если ограничений нет.
func (g *generator) mapType(schema map[string]any, hint string) (string, error) {
	v, ok := schema["additionalProperties"]
	if !ok || v == nil {
		return "map[string]any", nil
	}
	switch additional := v.(type) {
	case bool:
		if additional {
			return "map[string]any", nil
		}
		return "struct{}", nil
	case map[string]any:
		elem, err := g.typeOf(additional, hint+"Value")
		if err != nil {
			return "", fmt.Errorf("additionalProperties: %w", err)
		}
		return "map[string]" + elem, nil
	default:
		return "", fmt.Errorf("additionalProperties must be a boolean or a schema object")
	}
}

// resolveRef переводит $ref в имя уже зарегистрированного Go-типа.
func (g *generator) resolveRef(ref string) (string, error) {
	if !strings.HasPrefix(ref, schemaRefPrefix) {
		return "", fmt.Errorf("unsupported $ref %q", ref)
	}
	original := strings.TrimPrefix(ref, schemaRefPrefix)
	name, ok := g.schemaNames[original]
	if !ok {
		known := make([]string, 0, len(g.schemaNames))
		for key := range g.schemaNames {
			known = append(known, key)
		}
		sort.Strings(known)
		if len(known) == 0 {
			return "", fmt.Errorf("unknown $ref %q (components.schemas is empty)", ref)
		}
		return "", fmt.Errorf("unknown $ref %q (known schemas: %s)", ref, strings.Join(known, ", "))
	}
	return name, nil
}

// hasKey сообщает, присутствует ли ключ в схеме.
func hasKey(schema map[string]any, key string) bool {
	_, ok := schema[key]
	return ok
}
