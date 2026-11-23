package db

import (
	"errors"
	"fmt"
	"strings"
)

// Named — именованные параметры: Query("... WHERE id = :id", db.Named{"id": 1}).
type Named map[string]any

// rewriteNamed заменяет :name на плейсхолдеры диалекта в порядке появления.
func rewriteNamed(d Dialect, query string, named Named) (string, []any, error) {
	if d == nil {
		return "", nil, errors.New("db: nil dialect")
	}

	var (
		b    strings.Builder
		args = make([]any, 0, len(named))
		seen = make(map[string]bool, len(named))
	)
	b.Grow(len(query) + 8)

	n := 0
	i := 0
	mysql := isMySQLDialect(d)
	for i < len(query) {
		ch := query[i]
		switch {
		case ch == '\'':
			i = copyQuoted(&b, query, i, '\'', mysql)
		case ch == '"':
			i = copyQuoted(&b, query, i, '"', mysql)
		case ch == '-' && i+1 < len(query) && query[i+1] == '-' && lineCommentStart(mysql, query, i+2):
			if j := strings.IndexByte(query[i:], '\n'); j >= 0 {
				b.WriteString(query[i : i+j])
				i += j
			} else {
				b.WriteString(query[i:])
				i = len(query)
			}
		case ch == '/' && i+1 < len(query) && query[i+1] == '*':
			j := strings.Index(query[i+2:], "*/")
			if j < 0 {
				return "", nil, errors.New("db: unterminated block comment")
			}
			end := i + 2 + j + 2
			b.WriteString(query[i:end])
			i = end
		case ch == '$':
			if end, ok := copyDollar(&b, query, i); ok {
				i = end
			} else {
				b.WriteByte(ch)
				i++
			}
		case ch == ':' && i+1 < len(query) && isIdentStart(query[i+1]):
			if i > 0 && query[i-1] == ':' { // PostgreSQL ::cast
				b.WriteByte(ch)
				i++
				continue
			}
			j := i + 1
			for j < len(query) && isIdentPart(query[j]) {
				j++
			}
			name := query[i+1 : j]
			val, ok := named[name]
			if !ok {
				return "", nil, fmt.Errorf("db: named argument %q is missing", name)
			}
			seen[name] = true
			n++
			b.WriteString(d.Placeholder(n))
			args = append(args, val)
			i = j
		default:
			b.WriteByte(ch)
			i++
		}
	}

	for name := range named {
		if !seen[name] {
			return "", nil, fmt.Errorf("db: named argument %q is not used in query", name)
		}
	}
	if hasPositional(d, query) {
		return "", nil, errors.New("db: cannot mix :name and positional placeholders")
	}
	return b.String(), args, nil
}

func isIdentStart(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isIdentPart(c byte) bool {
	return isIdentStart(c) || (c >= '0' && c <= '9')
}

// isMySQLDialect сообщает, что диалект использует MySQL-экранирование
// (обратная косая в строках) и правило `--`-комментария с пробелом.
func isMySQLDialect(d Dialect) bool {
	return d != nil && strings.EqualFold(d.Name(), "mysql")
}

// lineCommentStart сообщает, начинается ли в позиции next line-комментарий.
// В MySQL `--` — комментарий только если за ним пробельный символ или конец
// строки; в остальных диалектах — всегда.
func lineCommentStart(mysql bool, s string, next int) bool {
	if !mysql || next >= len(s) {
		return true
	}
	switch s[next] {
	case ' ', '\t', '\n', '\r', '\f', '\v':
		return true
	default:
		return false
	}
}

// copyQuoted копирует строковый литерал/идентификатор с экранированием
// удвоенной кавычкой. Для MySQL дополнительно учитывается экранирование
// обратной косой (`\'`, `\\`): иначе `'a\';b'` был бы разобран как два
// литерала.
func copyQuoted(b *strings.Builder, s string, start int, quote byte, backslash bool) int {
	b.WriteByte(s[start])
	i := start + 1
	for i < len(s) {
		b.WriteByte(s[i])
		if backslash && s[i] == '\\' && i+1 < len(s) {
			b.WriteByte(s[i+1])
			i += 2
			continue
		}
		if s[i] == quote {
			if i+1 < len(s) && s[i+1] == quote {
				b.WriteByte(s[i+1])
				i += 2
				continue
			}
			return i + 1
		}
		i++
	}
	return i
}

// copyDollar копирует PostgreSQL dollar-quoted строку ($$...$$ или $tag$...$tag$).
func copyDollar(b *strings.Builder, s string, start int) (int, bool) {
	end := start + 1
	for end < len(s) && isIdentPart(s[end]) {
		end++
	}
	if end >= len(s) || s[end] != '$' {
		return start, false
	}
	tag := s[start : end+1] // $tag$ или $$
	closing := strings.Index(s[end+1:], tag)
	if closing < 0 {
		return start, false
	}
	finish := end + 1 + closing + len(tag)
	b.WriteString(s[start:finish])
	return finish, true
}

// hasPositional сообщает, есть ли в запросе `?` или `$1` вне литералов.
func hasPositional(d Dialect, s string) bool {
	mysql := isMySQLDialect(d)
	i := 0
	for i < len(s) {
		switch {
		case s[i] == '\'':
			i = skipQuoted(s, i, '\'', mysql)
		case s[i] == '"':
			i = skipQuoted(s, i, '"', mysql)
		case s[i] == '-' && i+1 < len(s) && s[i+1] == '-' && lineCommentStart(mysql, s, i+2):
			if j := strings.IndexByte(s[i:], '\n'); j >= 0 {
				i += j
			} else {
				return false
			}
		case s[i] == '/' && i+1 < len(s) && s[i+1] == '*':
			j := strings.Index(s[i+2:], "*/")
			if j < 0 {
				return false
			}
			i += 2 + j + 2
		case s[i] == '$':
			if j, ok := skipDollar(s, i); ok {
				i = j
			} else if i+1 < len(s) && s[i+1] >= '0' && s[i+1] <= '9' {
				return true
			} else {
				i++
			}
		case s[i] == '?':
			return true
		default:
			i++
		}
	}
	return false
}

func skipQuoted(s string, start int, quote byte, backslash bool) int {
	i := start + 1
	for i < len(s) {
		if backslash && s[i] == '\\' && i+1 < len(s) {
			i += 2
			continue
		}
		if s[i] == quote {
			if i+1 < len(s) && s[i+1] == quote {
				i += 2
				continue
			}
			return i + 1
		}
		i++
	}
	return i
}

func skipDollar(s string, start int) (int, bool) {
	end := start + 1
	for end < len(s) && isIdentPart(s[end]) {
		end++
	}
	if end >= len(s) || s[end] != '$' {
		return 0, false
	}
	tag := s[start : end+1]
	closing := strings.Index(s[end+1:], tag)
	if closing < 0 {
		return 0, false
	}
	return end + 1 + closing + len(tag), true
}
