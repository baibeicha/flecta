package nats

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
)

// Ошибки проверки имён stream и консьюмеров.
var (
	errEmptyName   = errors.New("empty name")
	errLongName    = errors.New("name is too long")
	errInvalidName = errors.New("name contains characters forbidden by NATS")
)

// validSubject сообщает, корректен ли NATS-subject. При wildcard=true
// разрешены маски: "*" — ровно один токен, ">" — один или несколько токенов
// (только последним). При wildcard=false subject должен быть литеральным —
// таким, каким его можно опубликовать.
func validSubject(subject string, wildcard bool) bool {
	if subject == "" || len(subject) > 1024 {
		return false
	}
	tokens := strings.Split(subject, ".")
	for i, token := range tokens {
		if token == "" {
			return false
		}
		switch token {
		case ">":
			if !wildcard || i != len(tokens)-1 {
				return false
			}
		case "*":
			if !wildcard {
				return false
			}
		default:
			if strings.ContainsAny(token, " \t\r\n*>") {
				return false
			}
			for _, r := range token {
				if r < 0x20 || r == 0x7f {
					return false
				}
			}
		}
	}
	return true
}

// hasWildcard сообщает, содержит ли subject маску.
func hasWildcard(subject string) bool {
	return strings.ContainsAny(subject, "*>")
}

// subjectMatches проверяет, покрывает ли pattern конкретный subject с учётом
// масок NATS.
func subjectMatches(pattern, subject string) bool {
	if pattern == subject {
		return true
	}
	pp := strings.Split(pattern, ".")
	sp := strings.Split(subject, ".")
	for i, token := range pp {
		if token == ">" {
			// ">" совпадает с одним или несколькими токенами.
			return len(sp) > i
		}
		if i >= len(sp) {
			return false
		}
		if token != "*" && token != sp[i] {
			return false
		}
	}
	return len(pp) == len(sp)
}

// coveredBy сообщает, покрыт ли subject одним из patterns.
func coveredBy(subject string, patterns []string) bool {
	for _, pattern := range patterns {
		if subjectMatches(pattern, subject) {
			return true
		}
	}
	return false
}

// expandSubjects добавляет к каждому subject его DLQ-двойник. Для масок,
// заканчивающихся на ">", двойник не нужен: такая маска уже покрывает
// <topic><suffix>. Для литералов и "*" суффикс дописывается как обычный токен.
func expandSubjects(subjects []string, suffix string) []string {
	out := make([]string, 0, len(subjects)*2)
	seen := make(map[string]struct{}, len(subjects)*2)
	add := func(subject string) {
		if subject == "" {
			return
		}
		if _, ok := seen[subject]; ok {
			return
		}
		seen[subject] = struct{}{}
		out = append(out, subject)
	}
	for _, subject := range subjects {
		add(subject)
		if !strings.HasSuffix(subject, ">") && !strings.HasSuffix(subject, suffix) {
			add(subject + suffix)
		}
	}
	return out
}

// mergeSubjects объединяет subjects stream с добавляемыми. Если добавляемый
// subject уже покрыт существующей маской, он пропускается; если добавляемая
// маска покрывает существующие литералы, литералы удаляются, чтобы subjects
// stream не пересекались.
func mergeSubjects(existing, adds []string) ([]string, bool) {
	out := make([]string, 0, len(existing)+len(adds))
	for _, subject := range existing {
		if subject != "" {
			out = append(out, subject)
		}
	}
	changed := false
	for _, add := range adds {
		if add == "" || coveredBy(add, out) {
			continue
		}
		if hasWildcard(add) {
			kept := out[:0]
			for _, subject := range out {
				if !hasWildcard(subject) && subjectMatches(add, subject) {
					changed = true
					continue
				}
				kept = append(kept, subject)
			}
			out = kept
		}
		out = append(out, add)
		changed = true
	}
	return out, changed
}

// validateName проверяет имя stream или консьюмера.
func validateName(name string) error {
	switch {
	case name == "":
		return errEmptyName
	case len(name) > maxNameLen:
		return errLongName
	}
	for _, r := range name {
		switch {
		case r <= 0x20, r == 0x7f, r == '.', r == '*', r == '>', r == '/', r == '\\':
			return errInvalidName
		}
	}
	return nil
}

func sanitizeName(name string) string {
	var b strings.Builder
	b.Grow(len(name))
	for _, r := range name {
		switch {
		case r <= 0x20, r == 0x7f, r == '.', r == '*', r == '>', r == '/', r == '\\':
			b.WriteByte('-')
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// consumerName строит durable-имя консьюмера. Для непустой группы это сама
// группа (если она допустима в NATS); иначе — детерминированно очищенное имя с
// коротким хешем от оригинала, чтобы разные группы не сливались в одну. Пустая
// группа даёт уникальное имя: каждая подписка получает все сообщения топика.
func consumerName(topic, group string) string {
	if group != "" {
		if validateName(group) == nil {
			return group
		}
		return composeName(sanitizeName(group), shortHash(group))
	}
	return composeName(sanitizeName(topic), randomID())
}

// composeName собирает <prefix><base>-<suffix>, укладываясь в maxNameLen:
// обрезается только base, поэтому суффикс (хеш/случайный id) сохраняется и
// имена остаются различимыми.
func composeName(base, suffix string) string {
	base = strings.Trim(base, "-")
	if base == "" {
		base = "topic"
	}
	limit := maxNameLen - len(anonymousPrefix) - len(suffix) - 1
	if limit < 1 {
		limit = 1
	}
	if len(base) > limit {
		base = base[:limit]
	}
	return anonymousPrefix + base + "-" + suffix
}

// shortHash возвращает короткий стабильный суффикс для имени.
func shortHash(s string) string {
	// FNV-1a вручную: не тянем hash/fnv ради четырёх байт, но и не
	// используем случайность — имя должно быть одинаковым между рестартами.
	const (
		offset = 2166136261
		prime  = 16777619
	)
	h := uint32(offset)
	for i := 0; i < len(s); i++ {
		h ^= uint32(s[i])
		h *= prime
	}
	var buf [4]byte
	buf[0] = byte(h >> 24)
	buf[1] = byte(h >> 16)
	buf[2] = byte(h >> 8)
	buf[3] = byte(h)
	return hex.EncodeToString(buf[:])
}

// randomID возвращает случайный суффикс для анонимного консьюмера.
func randomID() string {
	var buf [6]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return shortHash("flecta")
	}
	return hex.EncodeToString(buf[:])
}

// validHeaderName проверяет имя заголовка (HTTP-подобный token).
func validHeaderName(name string) bool {
	if name == "" {
		return false
	}
	for _, r := range name {
		if r <= 0x20 || r >= 0x7f || r == ':' {
			return false
		}
	}
	return true
}

// validHeaderValue проверяет значение заголовка: переводы строк сломали бы
// протокол NATS.
func validHeaderValue(value string) bool {
	return !strings.ContainsAny(value, "\r\n")
}
