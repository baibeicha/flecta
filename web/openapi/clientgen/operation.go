package clientgen

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// methodDecl — готовый метод клиента.
type methodDecl struct {
	path   string
	method string
	name   string
	text   string
}

// rawParam — параметр операции до преобразования в Go-тип.
type rawParam struct {
	name     string
	in       string
	required bool
	schema   map[string]any
}

func (p rawParam) key() string { return p.in + "\x00" + p.name }

// pathArg — аргумент метода из path-параметра.
type pathArg struct {
	name string
	arg  string
	typ  string
}

// queryArg — аргумент метода из query-параметра.
type queryArg struct {
	name string
	arg  string
	typ  string
}

// operations обходит paths и поддерживаемые методы в детерминированном
// порядке (путь, затем HTTP-метод) и строит декларации методов.
func (g *generator) operations() ([]methodDecl, error) {
	paths, err := optionalMap(g.doc, "paths", "document")
	if err != nil {
		return nil, err
	}
	if paths == nil {
		return nil, nil
	}

	var methods []methodDecl
	for _, path := range sortedKeys(paths) {
		item, ok := paths[path].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("path %q must be an object", path)
		}
		for _, methodKey := range sortedKeys(item) {
			method := strings.ToLower(methodKey)
			if !supportedMethod(method) {
				continue
			}
			op, ok := item[methodKey].(map[string]any)
			if !ok {
				return nil, fmt.Errorf("%s %s must be an object", strings.ToUpper(method), path)
			}
			decl, err := g.buildMethod(path, method, op, item)
			if err != nil {
				return nil, fmt.Errorf("%s %s: %w", strings.ToUpper(method), path, err)
			}
			methods = append(methods, decl)
		}
	}
	sort.Slice(methods, func(i, j int) bool {
		if methods[i].path != methods[j].path {
			return methods[i].path < methods[j].path
		}
		if methods[i].method != methods[j].method {
			return methods[i].method < methods[j].method
		}
		return methods[i].name < methods[j].name
	})
	return methods, nil
}

// supportedMethod сообщает, что для метода есть типизированный хелпер httpc.
func supportedMethod(method string) bool {
	switch method {
	case "get", "post", "put", "patch", "delete":
		return true
	default:
		return false
	}
}

// buildMethod собирает сигнатуру и тело одного метода.
func (g *generator) buildMethod(path, httpMethod string, op, pathItem map[string]any) (methodDecl, error) {
	name := g.methodName(httpMethod, path, op)

	pathArgs, queryArgs, skipped, err := g.parameters(path, pathItem, op, name)
	if err != nil {
		return methodDecl{}, err
	}

	bodyType, hasBody, err := g.requestType(op, name)
	if err != nil {
		return methodDecl{}, err
	}
	if hasBody && (httpMethod == "get" || httpMethod == "delete") {
		return methodDecl{}, fmt.Errorf("request body is not supported for %s", strings.ToUpper(httpMethod))
	}

	responseType, hasResponse, err := g.responseType(op, name)
	if err != nil {
		return methodDecl{}, err
	}

	basePath, err := g.pathExpression(path, pathArgs)
	if err != nil {
		return methodDecl{}, err
	}

	var b strings.Builder
	fmt.Fprintf(&b, "// %s вызывает %s %s.\n", name, strings.ToUpper(httpMethod), path)
	if len(skipped) > 0 {
		b.WriteString("//\n")
		for _, note := range skipped {
			b.WriteString("// " + note + "\n")
		}
	}

	signature := make([]string, 0, len(pathArgs)+len(queryArgs)+2)
	signature = append(signature, "ctx context.Context")
	for _, arg := range pathArgs {
		signature = append(signature, arg.arg+" "+arg.typ)
	}
	for _, arg := range queryArgs {
		signature = append(signature, arg.arg+" "+arg.typ)
	}
	if hasBody {
		signature = append(signature, "in "+bodyType)
	}
	if hasResponse {
		fmt.Fprintf(&b, "func (c *%s) %s(%s) (%s, error) {\n", g.client, name, strings.Join(signature, ", "), responseType)
	} else {
		fmt.Fprintf(&b, "func (c *%s) %s(%s) error {\n", g.client, name, strings.Join(signature, ", "))
	}

	pathExpr := basePath
	if len(queryArgs) > 0 {
		g.imports.needURL = true
		b.WriteString("\tpath := " + basePath + "\n")
		b.WriteString("\tq := url.Values{}\n")
		for _, line := range g.queryLines(queryArgs) {
			b.WriteString("\t" + line + "\n")
		}
		separator := "?"
		if strings.Contains(path, "?") {
			separator = "&"
		}
		b.WriteString("\tpath += " + strconv.Quote(separator) + " + q.Encode()\n")
		pathExpr = "path"
	}

	b.WriteString(g.call(httpMethod, pathExpr, bodyType, hasBody, responseType, hasResponse))
	b.WriteString("}\n\n")

	return methodDecl{path: path, method: httpMethod, name: name, text: b.String()}, nil
}

// call печатает вызов типизированного хелпера httpc.
func (g *generator) call(httpMethod, pathExpr, bodyType string, hasBody bool, responseType string, hasResponse bool) string {
	response := responseType
	if !hasResponse {
		response = "struct{}"
	}
	args := []string{"ctx", "c.c", pathExpr}

	var helper string
	switch httpMethod {
	case "get":
		helper = "httpc.Get[" + response + "]"
	case "delete":
		helper = "httpc.Delete[" + response + "]"
	case "post", "put", "patch":
		inType := bodyType
		inArg := "in"
		if !hasBody {
			inType = "any"
			inArg = "nil"
		}
		helper = "httpc." + capitalizeWord(httpMethod) + "[" + inType + ", " + response + "]"
		args = append(args, inArg)
	}

	call := helper + "(" + strings.Join(args, ", ") + ")"
	if hasResponse {
		return "\treturn " + call + "\n"
	}
	return "\t_, err := " + call + "\n\treturn err\n"
}

// pathExpression строит выражение пути: строковый литерал или
// fmt.Sprintf с заменой {param} на %v.
func (g *generator) pathExpression(path string, args []pathArg) (string, error) {
	byName := make(map[string]string, len(args))
	for _, arg := range args {
		byName[arg.name] = arg.arg
	}

	var (
		format     strings.Builder
		printfArgs []string
	)
	for i := 0; i < len(path); {
		switch path[i] {
		case '%':
			if len(args) > 0 {
				format.WriteString("%%")
			} else {
				format.WriteByte('%')
			}
			i++
		case '{':
			j := strings.IndexByte(path[i+1:], '}')
			if j < 0 {
				format.WriteByte(path[i])
				i++
				continue
			}
			name := path[i+1 : i+1+j]
			if arg, ok := byName[name]; ok {
				format.WriteString("%v")
				printfArgs = append(printfArgs, arg)
				i += j + 2
				continue
			}
			format.WriteString(path[i : i+1+j+1])
			i += j + 2
		default:
			format.WriteByte(path[i])
			i++
		}
	}

	if len(printfArgs) == 0 {
		return strconv.Quote(path), nil
	}
	g.imports.needFmt = true
	return "fmt.Sprintf(" + strconv.Quote(format.String()) + ", " + strings.Join(printfArgs, ", ") + ")", nil
}

// parameters преобразует параметры операции в аргументы метода. header- и
// cookie-параметры не поддерживаются и попадают в комментарий.
func (g *generator) parameters(path string, pathItem, op map[string]any, methodName string) ([]pathArg, []queryArg, []string, error) {
	pathLevel, err := parameterList(pathItem, "path")
	if err != nil {
		return nil, nil, nil, err
	}
	operationLevel, err := parameterList(op, "operation")
	if err != nil {
		return nil, nil, nil, err
	}
	params := mergeParams(pathLevel, operationLevel)

	declared := make(map[string]rawParam)
	for _, param := range params {
		if param.in == "path" {
			declared[param.name] = param
		}
	}

	names := newNameAllocator("ctx", "c", "in", "path", "q", "err", "url", "fmt", "time", "httpc", "v")

	pathArgs := make([]pathArg, 0)
	for _, placeholder := range pathPlaceholders(path) {
		param, ok := declared[placeholder]
		if !ok {
			param = rawParam{
				name:     placeholder,
				in:       "path",
				required: true,
				schema:   map[string]any{"type": "string"},
			}
		}
		typ, err := g.typeOf(param.schema, methodName+exportName(placeholder))
		if err != nil {
			return nil, nil, nil, fmt.Errorf("path parameter %q: %w", placeholder, err)
		}
		// Path-параметр всегда присутствует, поэтому nullable-указатель
		// здесь не нужен: %v должен печатать значение, а не адрес.
		typ = strings.TrimPrefix(typ, "*")
		pathArgs = append(pathArgs, pathArg{
			name: placeholder,
			arg:  names.name(localName(placeholder)),
			typ:  typ,
		})
	}

	queryArgs := make([]queryArg, 0)
	for _, param := range params {
		if param.in != "query" {
			continue
		}
		typ, err := g.typeOf(param.schema, methodName+exportName(param.name))
		if err != nil {
			return nil, nil, nil, fmt.Errorf("query parameter %q: %w", param.name, err)
		}
		if !param.required && typ != "any" && !strings.HasPrefix(typ, "*") {
			typ = "*" + typ
		}
		queryArgs = append(queryArgs, queryArg{
			name: param.name,
			arg:  names.name(localName(param.name)),
			typ:  typ,
		})
	}

	var skipped []string
	for _, param := range params {
		switch param.in {
		case "path", "query":
		case "header":
			skipped = append(skipped, fmt.Sprintf("Пропущен header-параметр %q.", param.name))
		case "cookie":
			skipped = append(skipped, fmt.Sprintf("Пропущен cookie-параметр %q.", param.name))
		default:
			skipped = append(skipped, fmt.Sprintf("Пропущен параметр %q: расположение %q не поддерживается.", param.name, param.in))
		}
	}
	return pathArgs, queryArgs, skipped, nil
}

// queryLines печатает наполнение url.Values. Необязательные параметры
// проверяются на nil, массивы добавляются повторяющимися ключами.
func (g *generator) queryLines(args []queryArg) []string {
	var lines []string
	for _, arg := range args {
		typ := arg.typ
		pointer := strings.HasPrefix(typ, "*")
		base := strings.TrimPrefix(typ, "*")
		array := strings.HasPrefix(base, "[]")
		elem := strings.TrimPrefix(base, "[]")
		key := strconv.Quote(arg.name)

		switch {
		case base == "any" && !array:
			lines = append(lines,
				"if "+arg.arg+" != nil {",
				"\tq.Set("+key+", "+g.queryValue(base, arg.arg)+")",
				"}")
		case pointer && array:
			lines = append(lines,
				"if "+arg.arg+" != nil {",
				"\tfor _, v := range *"+arg.arg+" {",
				"\t\tq.Add("+key+", "+g.queryValue(elem, "v")+")",
				"\t}",
				"}")
		case pointer:
			lines = append(lines,
				"if "+arg.arg+" != nil {",
				"\tq.Set("+key+", "+g.queryValue(base, "*"+arg.arg)+")",
				"}")
		case array:
			lines = append(lines,
				"for _, v := range "+arg.arg+" {",
				"\tq.Add("+key+", "+g.queryValue(elem, "v")+")",
				"}")
		default:
			lines = append(lines, "q.Set("+key+", "+g.queryValue(base, arg.arg)+")")
		}
	}
	return lines
}

// queryValue сериализует значение query-параметра: date-time в RFC 3339,
// остальные типы через fmt.Sprint.
func (g *generator) queryValue(typ, expr string) string {
	if typ == "time.Time" {
		g.imports.needTime = true
		if strings.HasPrefix(expr, "*") {
			expr = "(" + expr + ")"
		}
		return expr + ".Format(time.RFC3339)"
	}
	g.imports.needFmt = true
	return "fmt.Sprint(" + expr + ")"
}

// requestType достаёт схему requestBody и превращает её в Go-тип.
func (g *generator) requestType(op map[string]any, methodName string) (string, bool, error) {
	raw, ok := op["requestBody"]
	if !ok || raw == nil {
		return "", false, nil
	}
	body, ok := raw.(map[string]any)
	if !ok {
		return "", false, fmt.Errorf("requestBody must be an object")
	}
	if _, ok := body["$ref"]; ok {
		return "", false, fmt.Errorf("requestBody $ref is not supported")
	}
	content, err := optionalMap(body, "content", "requestBody")
	if err != nil {
		return "", false, err
	}
	if content == nil {
		return "", false, nil
	}
	schema, ok, err := jsonSchema(content)
	if err != nil {
		return "", false, fmt.Errorf("requestBody: %w", err)
	}
	if !ok {
		return "", false, nil
	}
	typ, err := g.typeOf(schema, methodName+"Request")
	if err != nil {
		return "", false, fmt.Errorf("request body schema: %w", err)
	}
	return typ, true, nil
}

// responseType выбирает схему ответа 200 или 201 и превращает её в Go-тип.
// Ответ без content (например, 204) даёт метод без результата.
func (g *generator) responseType(op map[string]any, methodName string) (string, bool, error) {
	responses, ok := op["responses"].(map[string]any)
	if !ok || responses == nil {
		return "", false, nil
	}
	for _, code := range []string{"200", "201"} {
		raw, ok := responses[code]
		if !ok || raw == nil {
			continue
		}
		response, ok := raw.(map[string]any)
		if !ok {
			return "", false, fmt.Errorf("response %s must be an object", code)
		}
		if _, ok := response["$ref"]; ok {
			return "", false, fmt.Errorf("response %s $ref is not supported", code)
		}
		content, err := optionalMap(response, "content", "response "+code)
		if err != nil {
			return "", false, err
		}
		if content == nil {
			continue
		}
		schema, ok, err := jsonSchema(content)
		if err != nil {
			return "", false, fmt.Errorf("response %s: %w", code, err)
		}
		if !ok {
			continue
		}
		typ, err := g.typeOf(schema, methodName+"Response")
		if err != nil {
			return "", false, fmt.Errorf("response %s schema: %w", code, err)
		}
		return typ, true, nil
	}
	return "", false, nil
}

// jsonSchema выбирает схему из content, предпочитая application/json.
func jsonSchema(content map[string]any) (map[string]any, bool, error) {
	keys := make([]string, 0, len(content))
	if _, ok := content["application/json"]; ok {
		keys = append(keys, "application/json")
	}
	for _, key := range sortedKeys(content) {
		if key != "application/json" {
			keys = append(keys, key)
		}
	}

	for _, key := range keys {
		media, ok := content[key].(map[string]any)
		if !ok {
			return nil, false, fmt.Errorf("content %q must be an object", key)
		}
		schema, ok := media["schema"]
		if !ok || schema == nil {
			continue
		}
		schemaMap, ok := schema.(map[string]any)
		if !ok {
			return nil, false, fmt.Errorf("schema of content %q must be an object", key)
		}
		return schemaMap, true, nil
	}
	return nil, false, nil
}

// methodName строит уникальное имя метода по operationId либо по
// HTTP-методу и шаблону пути.
func (g *generator) methodName(httpMethod, path string, op map[string]any) string {
	base := ""
	if id, ok := op["operationId"].(string); ok && id != "" {
		base = operationName(httpMethod, id)
	}
	if base == "" {
		base = fallbackMethodName(httpMethod, path)
	}
	if base == "" {
		base = "Operation"
	}

	name := base
	for i := 2; ; i++ {
		if _, used := g.methodNames[name]; !used {
			break
		}
		name = base + strconv.Itoa(i)
	}
	g.methodNames[name] = strings.ToUpper(httpMethod) + " " + path
	return name
}

// operationName превращает operationId в имя метода. openapi.Generate
// склеивает HTTP-метод с путём без разделителя ("getusers_id"), поэтому
// префикс метода отделяется и капитализируется отдельно: GetUsersID.
func operationName(httpMethod, operationID string) string {
	name := exportName(operationID)
	if name == "" {
		return ""
	}
	lower := strings.ToLower(operationID)
	prefix := strings.ToLower(httpMethod)
	if !strings.HasPrefix(lower, prefix) || len(operationID) == len(prefix) {
		return name
	}
	rest := exportName(operationID[len(prefix):])
	if rest == "" {
		return name
	}
	return exportName(httpMethod) + rest
}

// fallbackMethodName строит имя из метода и пути: GET /users/{id} →
// GetUsersByID.
func fallbackMethodName(httpMethod, path string) string {
	var b strings.Builder
	b.WriteString(exportName(httpMethod))

	segments := strings.Split(strings.Trim(path, "/"), "/")
	if len(segments) == 1 && segments[0] == "" {
		b.WriteString("Root")
		return b.String()
	}
	for _, segment := range segments {
		if segment == "" {
			continue
		}
		appendPathSegment(&b, segment)
	}
	return b.String()
}

// appendPathSegment добавляет сегмент пути, заменяя {param} на ByParam.
func appendPathSegment(b *strings.Builder, segment string) {
	for len(segment) > 0 {
		open := strings.IndexByte(segment, '{')
		if open < 0 {
			b.WriteString(exportName(segment))
			return
		}
		close := strings.IndexByte(segment[open+1:], '}')
		if close < 0 {
			b.WriteString(exportName(segment))
			return
		}
		b.WriteString(exportName(segment[:open]))
		b.WriteString("By")
		b.WriteString(exportName(segment[open+1 : open+1+close]))
		segment = segment[open+1+close+1:]
	}
}

// pathPlaceholders возвращает уникальные имена {param} в порядке появления.
func pathPlaceholders(path string) []string {
	var placeholders []string
	seen := make(map[string]bool)
	for i := 0; i < len(path); {
		if path[i] != '{' {
			i++
			continue
		}
		close := strings.IndexByte(path[i+1:], '}')
		if close < 0 {
			i++
			continue
		}
		name := path[i+1 : i+1+close]
		if name != "" && !seen[name] {
			seen[name] = true
			placeholders = append(placeholders, name)
		}
		i += close + 2
	}
	return placeholders
}

// parameterList читает parameters из path item или операции.
func parameterList(m map[string]any, owner string) ([]rawParam, error) {
	v, ok := m["parameters"]
	if !ok || v == nil {
		return nil, nil
	}
	list, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("%s parameters must be an array", owner)
	}

	params := make([]rawParam, 0, len(list))
	for i, item := range list {
		param, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s parameters[%d] must be an object", owner, i)
		}
		if _, ok := param["$ref"]; ok {
			return nil, fmt.Errorf("%s parameters[%d]: parameter $ref is not supported", owner, i)
		}
		name, _ := param["name"].(string)
		if name == "" {
			return nil, fmt.Errorf("%s parameters[%d] has no name", owner, i)
		}
		in, _ := param["in"].(string)
		if in == "" {
			return nil, fmt.Errorf("parameter %q has no location", name)
		}
		required, _ := param["required"].(bool)
		schema, ok := param["schema"].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("parameter %q has no schema object", name)
		}
		params = append(params, rawParam{name: name, in: in, required: required, schema: schema})
	}
	return params, nil
}

// mergeParams объединяет параметры path item и операции: параметр операции
// с тем же name+in заменяет path-level и сохраняет его позицию.
func mergeParams(base, override []rawParam) []rawParam {
	out := append([]rawParam(nil), base...)
	index := make(map[string]int, len(out))
	for i, param := range out {
		index[param.key()] = i
	}
	for _, param := range override {
		if i, ok := index[param.key()]; ok {
			out[i] = param
			continue
		}
		index[param.key()] = len(out)
		out = append(out, param)
	}
	return out
}
