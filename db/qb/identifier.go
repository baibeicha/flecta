package qb

import (
	"errors"
	"fmt"
	"regexp"
)

// ErrInvalidIdentifier — идентификатор (колонка, таблица) не прошёл проверку.
//
// Имена колонок и таблиц попадают в SQL текстом (их нельзя передать
// плейсхолдером), поэтому значения из пользовательского ввода — например,
// ?sort= из HTTP-запроса — нельзя передавать в OrderBy, From, Set, Columns и
// предикаты WHERE без проверки. Build (а для предикатов — сборка запроса)
// возвращает эту ошибку, если идентификатор не соответствует безопасному
// шаблону.
var ErrInvalidIdentifier = errors.New("qb: invalid SQL identifier")

// identifierPattern — простой идентификатор с необязательным квалификатором
// таблицы: "id", "users.id", "public.users".
var identifierPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(\.[A-Za-z_][A-Za-z0-9_]*)?$`)

// tablePattern дополнительно допускает алиас таблицы, как он документирован в
// SelectBuilder.From: "users", "public.users u", "users AS u".
var tablePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(\.[A-Za-z_][A-Za-z0-9_]*)?(?:\s+(?i:AS)\s+[A-Za-z_][A-Za-z0-9_]*|\s+[A-Za-z_][A-Za-z0-9_]*)?$`)

// ValidIdentifier сообщает, является ли s безопасным SQL-идентификатором
// (имя колонки, таблицы или колонки с квалификатором таблицы).
func ValidIdentifier(s string) bool { return identifierPattern.MatchString(s) }

// ValidateIdentifier проверяет идентификатор и возвращает
// ErrInvalidIdentifier (errors.Is) для небезопасного значения.
func ValidateIdentifier(s string) error {
	if ValidIdentifier(s) {
		return nil
	}
	return fmt.Errorf("%w: %q", ErrInvalidIdentifier, s)
}

// validateTable проверяет имя таблицы в From: допускается необязательный
// алиас, но не произвольный SQL.
func validateTable(s string) error {
	if tablePattern.MatchString(s) {
		return nil
	}
	return fmt.Errorf("%w: table %q", ErrInvalidIdentifier, s)
}

// validateTableStrict проверяет имя таблицы без алиаса (INSERT/UPDATE/DELETE).
func validateTableStrict(s string) error {
	if ValidateIdentifier(s) == nil {
		return nil
	}
	return fmt.Errorf("%w: table %q", ErrInvalidIdentifier, s)
}

// validateColumns проверяет список колонок.
func validateColumns(cols []string) error {
	for _, col := range cols {
		if err := ValidateIdentifier(col); err != nil {
			return err
		}
	}
	return nil
}
