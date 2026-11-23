// Package clientgen генерирует типизированный клиент поверх httpc
// из документа OpenAPI 3.1 (формат, который возвращает openapi.Generate).
//
// На вход подаётся разобранный документ: paths/operations, parameters,
// requestBody, responses и components.schemas. Из components.schemas
// строятся Go-типы, а для каждой операции — метод на *Client, вызывающий
// типизированные хелперы httpc.Get/Post/Put/Patch/Delete.
package clientgen

import (
	"fmt"
	"go/format"
	"go/token"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

const (
	defaultPackageName = "client"
	defaultClientType  = "Client"

	schemaRefPrefix = "#/components/schemas/"
	httpcImportPath = "github.com/baibeicha/flecta/httpc"
)

// Options — параметры генерации.
type Options struct {
	// Package — имя пакета. Пустое значение означает "client".
	Package string
	// ClientType — имя типа клиента. Пустое значение означает "Client".
	ClientType string
}

// Generate строит исходник Go-пакета с типизированным клиентом по документу
// OpenAPI. Результат отформатирован go/format.
//
// Генерация детерминирована: одинаковый документ и Options дают одинаковый
// результат. Неизвестный $ref, неподдерживаемая схема или некорректный
// документ возвращаются как ошибка.
func Generate(doc map[string]any, opts Options) ([]byte, error) {
	g, err := newGenerator(doc, opts)
	if err != nil {
		return nil, fmt.Errorf("clientgen: %w", err)
	}
	src, err := g.generate()
	if err != nil {
		return nil, fmt.Errorf("clientgen: %w", err)
	}
	formatted, err := format.Source(src)
	if err != nil {
		return nil, fmt.Errorf("clientgen: format generated code: %w", err)
	}
	return formatted, nil
}

// typeDecl — объявление именованного Go-типа. Для структур заполняются
// fields, иначе — underlying (string, []T, map[string]T, any, ...).
type typeDecl struct {
	underlying string
	fields     []fieldDecl
}

// fieldDecl — поле структуры.
type fieldDecl struct {
	name string
	typ  string
	tag  string
}

// importSet — какие стандартные пакеты нужны сгенерированному файлу.
type importSet struct {
	needFmt  bool
	needURL  bool
	needTime bool
}

// generator — состояние одной генерации.
type generator struct {
	doc    map[string]any
	pkg    string
	client string

	// schemaNames — исходное имя схемы в components.schemas → Go-имя.
	schemaNames map[string]string
	// typeNames — занятые имена типов → откуда взяты (для диагностики).
	typeNames map[string]string
	// decls — объявления типов по Go-имени.
	decls map[string]*typeDecl
	// methodNames — занятые имена методов → операция.
	methodNames map[string]string
	// recursiveRefs — пары "структура → $ref", которые замыкают цикл
	// value-ссылок; такие поля становятся указателями.
	recursiveRefs map[string]map[string]bool

	imports importSet
}

// newGenerator проверяет Options и регистрирует имена схем, после чего
// генерирует объявления компонентных типов. Операции обрабатываются позже,
// чтобы $ref на компоненты разрешались независимо от порядка объявлений.
func newGenerator(doc map[string]any, opts Options) (*generator, error) {
	if doc == nil {
		return nil, fmt.Errorf("nil document")
	}

	pkg := opts.Package
	if pkg == "" {
		pkg = defaultPackageName
	}
	if pkg == "_" || !token.IsIdentifier(pkg) {
		return nil, fmt.Errorf("package name %q is not a valid Go identifier", pkg)
	}

	client := opts.ClientType
	if client == "" {
		client = defaultClientType
	}
	if client == "_" || !token.IsIdentifier(client) || !startsWithUpper(client) {
		return nil, fmt.Errorf("client type %q is not an exported Go identifier", client)
	}

	g := &generator{
		doc:         doc,
		pkg:         pkg,
		client:      client,
		schemaNames: make(map[string]string),
		typeNames: map[string]string{
			client: "client type",
			"New":  "constructor",
		},
		decls:         make(map[string]*typeDecl),
		methodNames:   make(map[string]string),
		recursiveRefs: make(map[string]map[string]bool),
	}
	if err := g.registerSchemas(); err != nil {
		return nil, err
	}
	return g, nil
}

// registerSchemas резервирует Go-имена всех компонентных схем и генерирует
// их объявления в детерминированном (отсортированном) порядке.
func (g *generator) registerSchemas() error {
	components, err := optionalMap(g.doc, "components", "document")
	if err != nil {
		return err
	}
	if components == nil {
		return nil
	}
	schemas, err := optionalMap(components, "schemas", "components")
	if err != nil {
		return err
	}
	if schemas == nil {
		return nil
	}

	names := sortedKeys(schemas)
	for _, original := range names {
		if _, ok := schemas[original].(map[string]any); !ok {
			return fmt.Errorf("schema %q must be an object", original)
		}
		goName := exportName(original)
		if goName == "" {
			return fmt.Errorf("schema name %q cannot be converted to a Go identifier", original)
		}
		if prev, ok := g.typeNames[goName]; ok {
			return fmt.Errorf("schema %q maps to Go type %q, which is already used by %s", original, goName, prev)
		}
		g.typeNames[goName] = fmt.Sprintf("schema %q", original)
		g.schemaNames[original] = goName
	}

	g.markRecursiveRefs(schemas)

	for _, original := range names {
		schema := schemas[original].(map[string]any)
		name := g.schemaNames[original]
		if err := g.declareNamed(name, schema); err != nil {
			return fmt.Errorf("schema %q: %w", original, err)
		}
	}
	return nil
}

// markRecursiveRefs находит циклы прямых $ref между структурами. Такие
// ссылки нельзя печатать значением (Go запрещает рекурсивные структуры),
// поэтому поля-замыкатели цикла станут указателями.
func (g *generator) markRecursiveRefs(schemas map[string]any) {
	edges := make(map[string][]string, len(schemas))
	nodes := make(map[string]bool, len(schemas))

	for _, original := range sortedKeys(schemas) {
		schema := schemas[original].(map[string]any)
		source := g.schemaNames[original]
		nodes[source] = true

		// Компонент-алиас целиком ссылается на другой компонент.
		if ref, ok := schema["$ref"].(string); ok {
			if nullable, err := nullableFlag(schema); err == nil && !nullable {
				if target, err := g.resolveRef(ref); err == nil {
					nodes[target] = true
					edges[source] = []string{target}
				}
			}
			continue
		}

		props, hasProps, err := propertiesOf(schema)
		if err != nil || !hasProps {
			continue
		}
		rawType, _, err := rawTypeOf(schema)
		if err != nil || (rawType != "" && rawType != "object") {
			continue
		}

		targets := make(map[string]bool)
		for _, prop := range sortedKeys(props) {
			propSchema, ok := props[prop].(map[string]any)
			if !ok {
				continue
			}
			ref, ok := propSchema["$ref"].(string)
			if !ok {
				continue
			}
			// Nullable-ссылка и так станет указателем.
			if nullable, err := nullableFlag(propSchema); err != nil || nullable {
				continue
			}
			target, err := g.resolveRef(ref)
			if err != nil {
				continue
			}
			targets[target] = true
			nodes[target] = true
		}
		if len(targets) == 0 {
			continue
		}
		list := make([]string, 0, len(targets))
		for target := range targets {
			list = append(list, target)
		}
		sort.Strings(list)
		edges[source] = list
	}

	order := make([]string, 0, len(nodes))
	for node := range nodes {
		order = append(order, node)
	}
	sort.Strings(order)

	const (
		white = 0
		gray  = 1
		black = 2
	)
	color := make(map[string]int, len(nodes))
	var visit func(string)
	visit = func(node string) {
		color[node] = gray
		for _, next := range edges[node] {
			switch color[next] {
			case gray:
				if g.recursiveRefs[node] == nil {
					g.recursiveRefs[node] = make(map[string]bool)
				}
				g.recursiveRefs[node][next] = true
			case white:
				visit(next)
			}
		}
		color[node] = black
	}
	for _, node := range order {
		if color[node] == white {
			visit(node)
		}
	}
}

// generate собирает исходник: заголовок, импорты, клиент, типы и методы.
func (g *generator) generate() ([]byte, error) {
	methods, err := g.operations()
	if err != nil {
		return nil, err
	}

	var b strings.Builder
	b.WriteString("// Code generated by clientgen; DO NOT EDIT.\n\n")
	fmt.Fprintf(&b, "// Package %s — типизированный HTTP-клиент, сгенерированный из OpenAPI.\npackage %s\n\n", g.pkg, g.pkg)
	g.writeImports(&b, len(methods) > 0)
	g.writeClient(&b)
	g.writeTypes(&b)
	for _, m := range methods {
		b.WriteString(m.text)
	}
	return []byte(b.String()), nil
}

// writeImports печатает блок импортов. context нужен только если есть хотя
// бы один метод; httpc нужен всегда (поле клиента).
func (g *generator) writeImports(b *strings.Builder, withContext bool) {
	std := make([]string, 0, 4)
	if withContext {
		std = append(std, "context")
	}
	if g.imports.needFmt {
		std = append(std, "fmt")
	}
	if g.imports.needURL {
		std = append(std, "net/url")
	}
	if g.imports.needTime {
		std = append(std, "time")
	}

	b.WriteString("import (\n")
	for _, path := range std {
		fmt.Fprintf(b, "\t%q\n", path)
	}
	if len(std) > 0 {
		b.WriteString("\n")
	}
	fmt.Fprintf(b, "\t%q\n", httpcImportPath)
	b.WriteString(")\n\n")
}

// writeClient печатает тип клиента и конструктор.
func (g *generator) writeClient(b *strings.Builder) {
	fmt.Fprintf(b, "// %s — типизированный HTTP-клиент, сгенерированный из OpenAPI.\n", g.client)
	fmt.Fprintf(b, "type %s struct {\n\tc *httpc.Client\n}\n\n", g.client)
	fmt.Fprintf(b, "// New создаёт %s; запросы выполняются через c.\n", g.client)
	fmt.Fprintf(b, "func New(c *httpc.Client) *%s {\n\treturn &%s{c: c}\n}\n\n", g.client, g.client)
}

// writeTypes печатает объявления типов в алфавитном порядке.
func (g *generator) writeTypes(b *strings.Builder) {
	names := make([]string, 0, len(g.decls))
	for name := range g.decls {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		decl := g.decls[name]
		fmt.Fprintf(b, "// %s — сгенерированная модель.\n", name)
		if decl.underlying != "" {
			fmt.Fprintf(b, "type %s %s\n\n", name, decl.underlying)
			continue
		}
		if len(decl.fields) == 0 {
			fmt.Fprintf(b, "type %s struct{}\n\n", name)
			continue
		}
		fmt.Fprintf(b, "type %s struct {\n", name)
		for _, field := range decl.fields {
			fmt.Fprintf(b, "\t%s %s %s\n", field.name, field.typ, field.tag)
		}
		b.WriteString("}\n\n")
	}
}

// optionalMap читает необязательное поле-объект и отличает его отсутствие
// от значения неверного типа.
func optionalMap(m map[string]any, key, owner string) (map[string]any, error) {
	v, ok := m[key]
	if !ok || v == nil {
		return nil, nil
	}
	out, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s.%s must be an object", owner, key)
	}
	return out, nil
}

// sortedKeys возвращает ключи map в алфавитном порядке.
func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// initialisms — сокращения, которые в Go-именах пишутся заглавными целиком.
var initialisms = map[string]bool{
	"API": true, "ASCII": true, "CPU": true, "CSS": true, "DNS": true,
	"EOF": true, "GUID": true, "HTML": true, "HTTP": true, "HTTPS": true,
	"ID": true, "IP": true, "JSON": true, "JWT": true, "QPS": true,
	"RAM": true, "RPC": true, "SLA": true, "SMTP": true, "SQL": true,
	"SSH": true, "TCP": true, "TLS": true, "TTL": true, "UDP": true,
	"UI": true, "URI": true, "URL": true, "UTF8": true, "UUID": true,
	"XML": true, "XSRF": true, "XSS": true,
}

// exportName превращает произвольное имя (operationId, свойство, сегмент
// пути) в экспортируемый Go-идентификатор в CamelCase.
func exportName(s string) string {
	var b strings.Builder
	for _, word := range splitWords(s) {
		b.WriteString(capitalizeWord(word))
	}
	name := b.String()
	if name == "" {
		return ""
	}
	if unicode.IsDigit(firstRune(name)) {
		name = "N" + name
	}
	if name == "_" || token.IsKeyword(name) {
		return ""
	}
	return name
}

// splitWords режет строку по любым символам, кроме букв и цифр.
func splitWords(s string) []string {
	var (
		words []string
		cur   []rune
	)
	flush := func() {
		if len(cur) == 0 {
			return
		}
		words = append(words, string(cur))
		cur = nil
	}
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			cur = append(cur, r)
			continue
		}
		flush()
	}
	flush()
	return words
}

// capitalizeWord капитализирует одно слово, сохраняя внутренний camelCase
// и распознавая общепринятые сокращения.
func capitalizeWord(word string) string {
	runes := []rune(word)
	if len(runes) == 0 {
		return ""
	}
	if upper := strings.ToUpper(word); initialisms[upper] {
		return upper
	}
	if unicode.IsDigit(runes[0]) {
		return word
	}
	if isAllUpper(word) {
		lower := []rune(strings.ToLower(word))
		lower[0] = unicode.ToUpper(lower[0])
		return string(lower)
	}
	runes[0] = unicode.ToUpper(runes[0])
	return string(runes)
}

// isAllUpper сообщает, что в слове нет строчных букв.
func isAllUpper(s string) bool {
	hasLetter := false
	for _, r := range s {
		if unicode.IsLower(r) {
			return false
		}
		if unicode.IsLetter(r) {
			hasLetter = true
		}
	}
	return hasLetter
}

// unexportName понижает первую букву Go-имени, корректно обрабатывая
// сокращения: UserID → userID, URLPath → urlPath, ID → id.
func unexportName(s string) string {
	runes := []rune(s)
	if len(runes) == 0 {
		return ""
	}
	upper := 0
	for upper < len(runes) && unicode.IsUpper(runes[upper]) {
		upper++
	}
	switch {
	case upper == 0:
		return s
	case upper == len(runes):
		return strings.ToLower(s)
	case upper == 1:
		runes[0] = unicode.ToLower(runes[0])
		return string(runes)
	default:
		for i := 0; i < upper-1; i++ {
			runes[i] = unicode.ToLower(runes[i])
		}
		return string(runes)
	}
}

// localName строит имя аргумента/локальной переменной из имени параметра.
func localName(original string) string {
	name := unexportName(exportName(original))
	if name == "" || name == "_" {
		return "arg"
	}
	return name
}

// nameAllocator выдаёт уникальные имена локальных переменных.
type nameAllocator struct {
	used map[string]bool
}

func newNameAllocator(reserved ...string) *nameAllocator {
	a := &nameAllocator{used: make(map[string]bool, len(reserved))}
	for _, name := range reserved {
		a.used[name] = true
	}
	return a
}

func (a *nameAllocator) name(base string) string {
	if token.IsKeyword(base) {
		base += "Value"
	}
	if base == "" || base == "_" || !token.IsIdentifier(base) {
		base = "arg"
	}
	name := base
	for i := 2; a.used[name]; i++ {
		name = base + strconv.Itoa(i)
	}
	a.used[name] = true
	return name
}

// uniqueTypeName резервирует имя для внутридокументного (inline) типа.
func (g *generator) uniqueTypeName(base string) string {
	if base == "" {
		base = "Inline"
	}
	name := base
	for i := 2; g.typeNames[name] != ""; i++ {
		name = base + strconv.Itoa(i)
	}
	g.typeNames[name] = "generated type"
	return name
}

// uniqueFieldName выдаёт уникальное имя поля внутри структуры.
func uniqueFieldName(used map[string]bool, base string) string {
	if base == "" || base == "_" || !token.IsIdentifier(base) {
		base = "Field"
	}
	name := base
	for i := 2; used[name]; i++ {
		name = base + strconv.Itoa(i)
	}
	used[name] = true
	return name
}

// startsWithUpper сообщает, что имя начинается с заглавной буквы.
func startsWithUpper(s string) bool {
	return unicode.IsUpper(firstRune(s))
}

// firstRune возвращает первый символ строки.
func firstRune(s string) rune {
	for _, r := range s {
		return r
	}
	return 0
}

// jsonTag строит тег поля. Обязательные поля идут без omitempty,
// необязательные — с ним.
func jsonTag(name string, optional bool) string {
	tag := name
	if optional {
		tag += ",omitempty"
	}
	if strings.ContainsAny(tag, "`\n\r") {
		return strconv.Quote("json:" + strconv.Quote(tag))
	}
	return "`json:" + strconv.Quote(tag) + "`"
}
