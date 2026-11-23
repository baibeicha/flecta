package migrate

import "strings"

// splitStatements разбивает SQL-скрипт на statement'ы по ';' вне:
//
//   - строк '...' (с удвоением двух одинарных кавычек и экранированием \' и \\);
//   - quoted identifiers "..." и `...` (с удвоением кавычки);
//   - line-комментариев -- ... до конца строки;
//   - block-комментариев /* ... */ (с поддержкой вложенности, как в PostgreSQL);
//   - dollar-quoted блоков $$...$$ и $tag$...$tag$.
//
// Пустые фрагменты и фрагменты из одних комментариев отбрасываются.
// Регистр и пробелы внутри statement'ов сохраняются.
//
// Тела триггеров и хранимых процедур без dollar-quoting не разбираются:
// BEGIN ... END внутри такого тела тоже содержит ';'. Для PostgreSQL
// используйте dollar-quote, для SQLite — триггер отдельным statement'ом в
// конце файла.
func splitStatements(script string) []string {
	var (
		out     []string
		buf     strings.Builder
		hasCode bool
	)

	flush := func() {
		if hasCode {
			if stmt := strings.TrimSpace(buf.String()); stmt != "" {
				out = append(out, stmt)
			}
		}
		buf.Reset()
		hasCode = false
	}

	for i := 0; i < len(script); {
		c := script[i]
		switch {
		case c == '\'' || c == '"' || c == '`':
			hasCode = true
			end := scanQuoted(script, i, c)
			buf.WriteString(script[i:end])
			i = end

		case c == '-' && i+1 < len(script) && script[i+1] == '-':
			j := i + 2
			for j < len(script) && script[j] != '\n' {
				j++
			}
			buf.WriteString(script[i:j])
			i = j

		case c == '/' && i+1 < len(script) && script[i+1] == '*':
			j := skipBlockComment(script, i)
			buf.WriteString(script[i:j])
			i = j

		case c == '$':
			delim, ok := dollarDelimiter(script[i:])
			if !ok {
				buf.WriteByte(c)
				i++
				continue
			}
			hasCode = true
			stop := len(script)
			if end := strings.Index(script[i+len(delim):], delim); end >= 0 {
				stop = i + len(delim) + end + len(delim)
			}
			buf.WriteString(script[i:stop])
			i = stop

		case c == ';':
			flush()
			i++

		default:
			if !isSpace(c) {
				hasCode = true
			}
			buf.WriteByte(c)
			i++
		}
	}
	flush()
	return out
}

// scanQuoted возвращает индекс сразу после закрывающей кавычки quote.
// start указывает на открывающую кавычку. Удвоенная кавычка — литерал;
// для одиночных строк дополнительно поддерживается \' и \\.
func scanQuoted(s string, start int, quote byte) int {
	i := start + 1
	for i < len(s) {
		c := s[i]
		if quote == '\'' && c == '\\' && i+1 < len(s) && (s[i+1] == '\'' || s[i+1] == '\\') {
			i += 2
			continue
		}
		i++
		if c != quote {
			continue
		}
		if i < len(s) && s[i] == quote {
			i++
			continue
		}
		return i
	}
	return len(s)
}

// skipBlockComment возвращает индекс после закрывающего */ (или len(s),
// если комментарий не закрыт). Вложенные комментарии поддерживаются.
func skipBlockComment(s string, start int) int {
	depth := 1
	i := start + 2
	for i < len(s) && depth > 0 {
		switch {
		case s[i] == '/' && i+1 < len(s) && s[i+1] == '*':
			depth++
			i += 2
		case s[i] == '*' && i+1 < len(s) && s[i+1] == '/':
			depth--
			i += 2
		default:
			i++
		}
	}
	return i
}

// dollarDelimiter распознаёт открывающий доллар-тег: $$ или $tag$.
// Параметры вида $1 не считаются dollar-quoted.
func dollarDelimiter(s string) (string, bool) {
	if len(s) < 2 || s[0] != '$' {
		return "", false
	}
	if s[1] == '$' {
		return "$$", true
	}
	if !isTagStart(s[1]) {
		return "", false
	}
	i := 2
	for i < len(s) && isTagPart(s[i]) {
		i++
	}
	if i >= len(s) || s[i] != '$' {
		return "", false
	}
	return s[:i+1], true
}

func isTagStart(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isTagPart(c byte) bool {
	return isTagStart(c) || (c >= '0' && c <= '9')
}

func isSpace(c byte) bool {
	switch c {
	case ' ', '\t', '\n', '\r', '\v', '\f':
		return true
	default:
		return false
	}
}
