package qb

import (
	squirrel "github.com/Masterminds/squirrel"
)

// Predicate — условие WHERE.
//
// Интерфейс закрыт: единственный метод неэкспортируемый, поэтому условия
// создаются только функциями этого файла (Eq, In, And, Or, ...).
//
// Колонка предиката проверяется при создании: если она не является безопасным
// идентификатором, ошибка ErrInvalidIdentifier возвращается из Build запроса.
type Predicate interface {
	toSquirrel() squirrel.Sqlizer
	// validate возвращает ErrInvalidIdentifier, если колонка предиката
	// небезопасна (в том числе во вложенных And/Or/Not).
	validate() error
}

// predicate — базовая реализация Predicate поверх squirrel.Sqlizer.
type predicate struct {
	sqlizer squirrel.Sqlizer
	err     error
}

func (p predicate) toSquirrel() squirrel.Sqlizer { return p.sqlizer }

func (p predicate) validate() error { return p.err }

// newPredicate создаёт предикат с проверкой колонки.
func newPredicate(col string, s squirrel.Sqlizer) Predicate {
	return predicate{sqlizer: s, err: ValidateIdentifier(col)}
}

// validatePredicates возвращает первую ошибку среди предикатов.
func validatePredicates(preds []Predicate) error {
	for _, p := range preds {
		if p == nil {
			continue
		}
		if err := p.validate(); err != nil {
			return err
		}
	}
	return nil
}

// sqlizers превращает предикаты в squirrel.Sqlizer, пропуская nil.
func sqlizers(preds []Predicate) []squirrel.Sqlizer {
	out := make([]squirrel.Sqlizer, 0, len(preds))
	for _, p := range preds {
		if p != nil {
			out = append(out, p.toSquirrel())
		}
	}
	return out
}

// Eq — "col = v"; для nil-значения — "col IS NULL".
func Eq(col string, v any) Predicate {
	return newPredicate(col, squirrel.Eq{col: v})
}

// Ne — "col <> v"; для nil-значения — "col IS NOT NULL".
func Ne(col string, v any) Predicate {
	return newPredicate(col, squirrel.NotEq{col: v})
}

// Gt — "col > v".
func Gt(col string, v any) Predicate {
	return newPredicate(col, squirrel.Gt{col: v})
}

// Gte — "col >= v".
func Gte(col string, v any) Predicate {
	return newPredicate(col, squirrel.GtOrEq{col: v})
}

// Lt — "col < v".
func Lt(col string, v any) Predicate {
	return newPredicate(col, squirrel.Lt{col: v})
}

// Lte — "col <= v".
func Lte(col string, v any) Predicate {
	return newPredicate(col, squirrel.LtOrEq{col: v})
}

// Like — "col LIKE pattern".
func Like(col, pattern string) Predicate {
	return newPredicate(col, squirrel.Like{col: pattern})
}

// In — "col IN (v1, v2, ...)"; пустой список даёт заведомо ложное условие.
func In(col string, vals ...any) Predicate {
	return newPredicate(col, squirrel.Eq{col: vals})
}

// NotIn — "col NOT IN (v1, v2, ...)"; пустой список даёт заведомо верное условие.
func NotIn(col string, vals ...any) Predicate {
	return newPredicate(col, squirrel.NotEq{col: vals})
}

// IsNull — "col IS NULL".
func IsNull(col string) Predicate {
	return newPredicate(col, squirrel.Eq{col: nil})
}

// NotNull — "col IS NOT NULL".
func NotNull(col string) Predicate {
	return newPredicate(col, squirrel.NotEq{col: nil})
}

// And объединяет условия через AND: "(a AND b AND ...)".
// Пустой список даёт "(1=1)". Ошибка небезопасной колонки во вложенном
// предикате возвращается из Build.
func And(preds ...Predicate) Predicate {
	return predicate{sqlizer: squirrel.And(sqlizers(preds)), err: validatePredicates(preds)}
}

// Or объединяет условия через OR: "(a OR b OR ...)".
// Пустой список даёт "(1=0)".
func Or(preds ...Predicate) Predicate {
	return predicate{sqlizer: squirrel.Or(sqlizers(preds)), err: validatePredicates(preds)}
}

// Not отрицает условие: "NOT (pred)". nil-условие игнорируется и даёт "(1=1)".
func Not(p Predicate) Predicate {
	if p == nil {
		return predicate{sqlizer: squirrel.Expr("(1=1)")}
	}
	return predicate{sqlizer: negation{inner: p.toSquirrel()}, err: p.validate()}
}

// negation — NOT (expr).
type negation struct {
	inner squirrel.Sqlizer
}

func (n negation) ToSql() (string, []any, error) {
	sql, args, err := n.inner.ToSql()
	if err != nil {
		return "", nil, err
	}
	return "NOT (" + sql + ")", args, nil
}
