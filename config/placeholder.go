package config

import (
	"fmt"
	"os"
	"reflect"
	"strings"
)

// resolver раскрывает плейсхолдеры ${path:default} в строках дерева и тегах.
type resolver struct {
	tree   map[string]any
	getenv func(string) (string, bool)
}

func newResolver(tree map[string]any) *resolver {
	return &resolver{tree: tree, getenv: os.LookupEnv}
}

type segment struct {
	lit  string
	path string
	def  string
	expr bool
}

func parseTemplate(s string) ([]segment, error) {
	var (
		segs []segment
		lit  strings.Builder
	)
	flush := func() {
		if lit.Len() > 0 {
			segs = append(segs, segment{lit: lit.String()})
			lit.Reset()
		}
	}
	for i := 0; i < len(s); {
		if strings.HasPrefix(s[i:], "$${") {
			lit.WriteString("${")
			i += 3
			continue
		}
		if !strings.HasPrefix(s[i:], "${") {
			lit.WriteByte(s[i])
			i++
			continue
		}
		depth := 0
		j := i + 2
		for ; j < len(s); j++ {
			if strings.HasPrefix(s[j:], "${") {
				depth++
				j++
				continue
			}
			if s[j] == '}' {
				if depth == 0 {
					break
				}
				depth--
			}
		}
		if j >= len(s) {
			return nil, fmt.Errorf("unterminated placeholder in %q", s)
		}
		inner := s[i+2 : j]
		flush()
		path, def := inner, ""
		if k := strings.IndexByte(inner, ':'); k >= 0 {
			path, def = inner[:k], inner[k+1:]
		}
		segs = append(segs, segment{path: strings.TrimSpace(path), def: def, expr: true})
		i = j + 1
	}
	flush()
	return segs, nil
}

// resolveTree рекурсивно раскрывает плейсхолдеры в дереве.
func (r *resolver) resolveTree(v any) (any, error) {
	switch x := v.(type) {
	case string:
		if !strings.Contains(x, "${") {
			return x, nil
		}
		segs, err := parseTemplate(x)
		if err != nil {
			return nil, err
		}
		if len(segs) == 1 && segs[0].expr {
			if val, ok := r.lookup(segs[0].path); ok {
				return val, nil
			}
			if segs[0].def != "" {
				return r.expandString(segs[0].def, 0)
			}
			return nil, fmt.Errorf("unresolved placeholder ${%s}", segs[0].path)
		}
		return r.expandString(x, 0)

	case map[string]any:
		for k := range x {
			nv, err := r.resolveTree(x[k])
			if err != nil {
				return nil, fmt.Errorf("%s: %w", k, err)
			}
			x[k] = nv
		}
		return x, nil

	case []any:
		for i := range x {
			nv, err := r.resolveTree(x[i])
			if err != nil {
				return nil, fmt.Errorf("[%d]: %w", i, err)
			}
			x[i] = nv
		}
		return x, nil
	}
	return v, nil
}

// expandString раскрывает шаблон в строку.
func (r *resolver) expandString(s string, depth int) (string, error) {
	if depth > 16 {
		return "", fmt.Errorf("placeholder expansion too deep in %q", s)
	}
	segs, err := parseTemplate(s)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, seg := range segs {
		if !seg.expr {
			b.WriteString(seg.lit)
			continue
		}
		if val, ok := r.lookup(seg.path); ok {
			str := toStr(val)
			if strings.Contains(str, "${") {
				exp, err := r.expandString(str, depth+1)
				if err != nil {
					return "", err
				}
				str = exp
			}
			b.WriteString(str)
			continue
		}
		if seg.def != "" {
			exp, err := r.expandString(seg.def, depth+1)
			if err != nil {
				return "", err
			}
			b.WriteString(exp)
			continue
		}
		return "", fmt.Errorf("unresolved placeholder ${%s}", seg.path)
	}
	return b.String(), nil
}

// expandValue раскрывает шаблон в типизированное значение.
func (r *resolver) expandValue(s string, t reflect.Type) (reflect.Value, error) {
	segs, err := parseTemplate(s)
	if err != nil {
		return reflect.Value{}, err
	}
	if len(segs) == 1 && segs[0].expr {
		if val, ok := r.lookup(segs[0].path); ok {
			return convertAny(val, t)
		}
		if segs[0].def != "" {
			return r.expandValue(segs[0].def, t)
		}
		return reflect.Value{}, fmt.Errorf("unresolved placeholder ${%s}", segs[0].path)
	}
	str, err := r.expandString(s, 0)
	if err != nil {
		return reflect.Value{}, err
	}
	return convertString(str, t)
}

// lookup ищет путь в дереве, затем в окружении.
func (r *resolver) lookup(path string) (any, bool) {
	if v, ok := getPath(r.tree, path); ok {
		return v, true
	}
	names := []string{strings.ToUpper(strings.ReplaceAll(path, ".", "_"))}
	if rest, ok := strings.CutPrefix(path, "flecta."); ok {
		names = append([]string{strings.ToUpper(strings.ReplaceAll(rest, ".", "_"))}, names...)
	}
	for _, name := range names {
		if v, ok := r.getenv(name); ok {
			return v, true
		}
	}
	return nil, false
}

func toStr(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}
