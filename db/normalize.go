package db

import (
	"strings"
	"unicode/utf8"
)

// maxNormalizedSQLLen — максимальная длина нормализованного SQL в символах.
// Ограничение держит объём логов и трейсов предсказуемым: один запрос не
// может раздуть запись на мегабайты.
const maxNormalizedSQLLen = 256

// normalizeSQL возвращает SQL, пригодный для логов и db.Event: строковые и
// числовые литералы заменяются на `?`, комментарии сохраняются. Исполняемый
// запрос не изменяется — функция применяется только к его копии для
// наблюдаемости.
//
// Разбор устойчив к тем же конструкциям, что и rewriteNamed: строкам с
// удвоенной кавычкой ('it”s'), экранированию обратной косой (MySQL),
// комментариям `--`/`/* */`, quoted-идентификаторам, PostgreSQL
// dollar-quoting и плейсхолдерам `$1`. Значения в литералах и числах в лог не
// попадают.
func normalizeSQL(query string) string {
	if query == "" {
		return ""
	}

	var b strings.Builder
	b.Grow(min(len(query), maxNormalizedSQLLen))

	i := 0
	for i < len(query) {
		ch := query[i]
		switch {
		case ch == '\'':
			i = skipSQLString(query, i)
			b.WriteByte('?')
		case ch == '"':
			i = copySQLQuoted(&b, query, i)
		case ch == '-' && i+1 < len(query) && query[i+1] == '-':
			if j := strings.IndexByte(query[i:], '\n'); j >= 0 {
				b.WriteString(query[i : i+j])
				i += j
			} else {
				b.WriteString(query[i:])
				i = len(query)
			}
		case ch == '/' && i+1 < len(query) && query[i+1] == '*':
			if j := strings.Index(query[i+2:], "*/"); j >= 0 {
				end := i + 2 + j + 2
				b.WriteString(query[i:end])
				i = end
			} else {
				b.WriteString(query[i:])
				i = len(query)
			}
		case ch == '$':
			if end, ok := skipDollar(query, i); ok {
				b.WriteByte('?')
				i = end
			} else {
				b.WriteByte(ch)
				i++
			}
		case ch >= '0' && ch <= '9':
			if numberStartsAt(query, i) {
				b.WriteByte('?')
				i = skipNumber(query, i)
			} else {
				b.WriteByte(ch)
				i++
			}
		default:
			b.WriteByte(ch)
			i++
		}
	}
	return truncateSQL(b.String())
}

// skipSQLString возвращает индекс за закрывающей кавычкой строкового
// литерала. Поддерживаются удвоение кавычки (”), экранирование обратной
// косой (\'), комментарии внутри строки не распознаются.
func skipSQLString(s string, start int) int {
	i := start + 1
	for i < len(s) {
		switch s[i] {
		case '\\':
			if i+1 < len(s) {
				i += 2
			} else {
				i++
			}
		case '\'':
			if i+1 < len(s) && s[i+1] == '\'' {
				i += 2
				continue
			}
			return i + 1
		default:
			i++
		}
	}
	return i
}

// copySQLQuoted копирует quoted-идентификатор ("col") без изменений.
func copySQLQuoted(b *strings.Builder, s string, start int) int {
	b.WriteByte(s[start])
	i := start + 1
	for i < len(s) {
		b.WriteByte(s[i])
		if s[i] != '"' {
			i++
			continue
		}
		if i+1 < len(s) && s[i+1] == '"' {
			b.WriteByte(s[i+1])
			i += 2
			continue
		}
		return i + 1
	}
	return i
}

// numberStartsAt сообщает, с какого индекса начинается числовой литерал, а не
// цифра внутри идентификатора ($1, col2, :p3).
func numberStartsAt(s string, i int) bool {
	if i == 0 {
		return true
	}
	prev := s[i-1]
	return !isIdentPart(prev) && prev != '$' && prev != ':' && prev != '.'
}

// skipNumber возвращает индекс за числовым литералом (десятичным, дробным,
// экспоненциальным или hex).
func skipNumber(s string, i int) int {
	if i+1 < len(s) && s[i] == '0' && (s[i+1] == 'x' || s[i+1] == 'X') {
		j := i + 2
		for j < len(s) && isHexDigit(s[j]) {
			j++
		}
		return j
	}

	j := i
	for j < len(s) && isDigit(s[j]) {
		j++
	}
	if j < len(s) && s[j] == '.' {
		k := j + 1
		for k < len(s) && isDigit(s[k]) {
			k++
		}
		j = k
	}
	if j < len(s) && (s[j] == 'e' || s[j] == 'E') {
		k := j + 1
		if k < len(s) && (s[k] == '+' || s[k] == '-') {
			k++
		}
		if k < len(s) && isDigit(s[k]) {
			j = k
			for j < len(s) && isDigit(s[j]) {
				j++
			}
		}
	}
	return j
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func isHexDigit(c byte) bool {
	return isDigit(c) || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

// truncateSQL обрезает строку до maxNormalizedSQLLen символов (не байт),
// сохраняя валидный UTF-8, и помечает обрезку многоточием.
func truncateSQL(s string) string {
	if utf8.RuneCountInString(s) <= maxNormalizedSQLLen {
		return s
	}
	const suffix = "..."
	runes := []rune(s)
	return string(runes[:maxNormalizedSQLLen-len(suffix)]) + suffix
}
