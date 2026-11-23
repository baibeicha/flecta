package qb_test

import (
	"errors"
	"reflect"
	"testing"

	"github.com/baibeicha/flecta/db"
	"github.com/baibeicha/flecta/db/qb"
)

var (
	pgDialect     = db.DollarDialect("postgres")
	sqliteDialect = db.QuestionDialect("sqlite", true, true)
	mysqlDialect  = db.QuestionDialect("mysql", false, false)
)

type buildFunc func(db.Dialect) (string, []any, error)

// sqlCase — ожидаемый результат сборки запроса.
type sqlCase struct {
	name    string
	dialect db.Dialect
	build   buildFunc
	wantSQL string
	wantArg []any
}

// ─── SELECT ───────────────────────────────────────────────────────────────

func TestSelect(t *testing.T) {
	basic := func(d db.Dialect) (string, []any, error) {
		return qb.Select("id", "name").From("users").
			Where(qb.Eq("id", 1), qb.Gt("age", 18)).
			OrderBy("id", true).Limit(10).Offset(20).
			Build(d)
	}

	cases := []sqlCase{
		{
			name:    "postgres placeholders and clauses",
			dialect: pgDialect,
			build:   basic,
			wantSQL: "SELECT id, name FROM users WHERE id = $1 AND age > $2 ORDER BY id DESC LIMIT 10 OFFSET 20",
			wantArg: []any{1, 18},
		},
		{
			name:    "sqlite placeholders",
			dialect: sqliteDialect,
			build:   basic,
			wantSQL: "SELECT id, name FROM users WHERE id = ? AND age > ? ORDER BY id DESC LIMIT 10 OFFSET 20",
			wantArg: []any{1, 18},
		},
		{
			name:    "join and asc order",
			dialect: pgDialect,
			build: func(d db.Dialect) (string, []any, error) {
				return qb.Select("u.id", "o.total").From("users u").
					Join("JOIN orders o ON o.user_id = u.id").
					Where(qb.Eq("u.active", true)).
					OrderBy("u.id", false).
					Build(d)
			},
			wantSQL: "SELECT u.id, o.total FROM users u JOIN orders o ON o.user_id = u.id WHERE u.active = $1 ORDER BY u.id ASC",
			wantArg: []any{true},
		},
		{
			name:    "and/or grouping",
			dialect: sqliteDialect,
			build: func(d db.Dialect) (string, []any, error) {
				return qb.Select("id").From("t").
					Where(qb.And(qb.Eq("a", 1), qb.Or(qb.Eq("b", 2), qb.Eq("b", 3)))).
					Build(d)
			},
			wantSQL: "SELECT id FROM t WHERE (a = ? AND (b = ? OR b = ?))",
			wantArg: []any{1, 2, 3},
		},
		{
			name:    "not",
			dialect: sqliteDialect,
			build: func(d db.Dialect) (string, []any, error) {
				return qb.Select("id").From("t").Where(qb.Not(qb.Eq("a", 1))).Build(d)
			},
			wantSQL: "SELECT id FROM t WHERE NOT (a = ?)",
			wantArg: []any{1},
		},
		{
			name:    "in and not in",
			dialect: pgDialect,
			build: func(d db.Dialect) (string, []any, error) {
				return qb.Select("id").From("t").
					Where(qb.In("id", 1, 2, 3), qb.NotIn("state", "x", "y")).
					Build(d)
			},
			wantSQL: "SELECT id FROM t WHERE id IN ($1,$2,$3) AND state NOT IN ($4,$5)",
			wantArg: []any{1, 2, 3, "x", "y"},
		},
		{
			name:    "null checks",
			dialect: sqliteDialect,
			build: func(d db.Dialect) (string, []any, error) {
				return qb.Select("id").From("t").
					Where(qb.IsNull("email"), qb.NotNull("name")).
					Build(d)
			},
			wantSQL: "SELECT id FROM t WHERE email IS NULL AND name IS NOT NULL",
		},
		{
			name:    "like",
			dialect: sqliteDialect,
			build: func(d db.Dialect) (string, []any, error) {
				return qb.Select("id").From("t").Where(qb.Like("name", "an%")).Build(d)
			},
			wantSQL: "SELECT id FROM t WHERE name LIKE ?",
			wantArg: []any{"an%"},
		},
		{
			name:    "no where",
			dialect: pgDialect,
			build: func(d db.Dialect) (string, []any, error) {
				return qb.Select("id").From("t").Build(d)
			},
			wantSQL: "SELECT id FROM t",
		},
		{
			name:    "multiple order columns",
			dialect: sqliteDialect,
			build: func(d db.Dialect) (string, []any, error) {
				return qb.Select("id").From("t").OrderBy("a", false).OrderBy("b", true).Build(d)
			},
			wantSQL: "SELECT id FROM t ORDER BY a ASC, b DESC",
		},
	}

	runBuildCases(t, cases)
}

// ─── INSERT ───────────────────────────────────────────────────────────────

func TestInsert(t *testing.T) {
	cases := []sqlCase{
		{
			name:    "postgres with returning",
			dialect: pgDialect,
			build: func(d db.Dialect) (string, []any, error) {
				return qb.Insert("users").Columns("id", "name").Values(1, "ann").Returning("id").Build(d)
			},
			wantSQL: "INSERT INTO users (id,name) VALUES ($1,$2) RETURNING id",
			wantArg: []any{1, "ann"},
		},
		{
			name:    "sqlite with returning",
			dialect: sqliteDialect,
			build: func(d db.Dialect) (string, []any, error) {
				return qb.Insert("users").Columns("id", "name").Values(1, "ann").Returning("id").Build(d)
			},
			wantSQL: "INSERT INTO users (id,name) VALUES (?,?) RETURNING id",
			wantArg: []any{1, "ann"},
		},
		{
			name:    "multiple rows",
			dialect: sqliteDialect,
			build: func(d db.Dialect) (string, []any, error) {
				return qb.Insert("t").Columns("a", "b").Values(1, 2).Values(3, 4).Build(d)
			},
			wantSQL: "INSERT INTO t (a,b) VALUES (?,?),(?,?)",
			wantArg: []any{1, 2, 3, 4},
		},
		{
			name:    "mysql without returning",
			dialect: mysqlDialect,
			build: func(d db.Dialect) (string, []any, error) {
				return qb.Insert("t").Columns("a").Values(1).Build(d)
			},
			wantSQL: "INSERT INTO t (a) VALUES (?)",
			wantArg: []any{1},
		},
	}

	runBuildCases(t, cases)
}

// ─── UPDATE ───────────────────────────────────────────────────────────────

func TestUpdate(t *testing.T) {
	cases := []sqlCase{
		{
			name:    "postgres",
			dialect: pgDialect,
			build: func(d db.Dialect) (string, []any, error) {
				return qb.Update("users").Set("name", "bob").Where(qb.Eq("id", 1)).Build(d)
			},
			wantSQL: "UPDATE users SET name = $1 WHERE id = $2",
			wantArg: []any{"bob", 1},
		},
		{
			name:    "sqlite multiple set",
			dialect: sqliteDialect,
			build: func(d db.Dialect) (string, []any, error) {
				return qb.Update("users").Set("name", "bob").Set("age", 30).
					Where(qb.Eq("id", 1)).Build(d)
			},
			wantSQL: "UPDATE users SET name = ?, age = ? WHERE id = ?",
			wantArg: []any{"bob", 30, 1},
		},
		{
			name:    "where group",
			dialect: sqliteDialect,
			build: func(d db.Dialect) (string, []any, error) {
				return qb.Update("t").Set("a", 1).
					Where(qb.Eq("b", 2), qb.Or(qb.Eq("c", 3), qb.IsNull("d"))).
					Build(d)
			},
			wantSQL: "UPDATE t SET a = ? WHERE b = ? AND (c = ? OR d IS NULL)",
			wantArg: []any{1, 2, 3},
		},
	}

	runBuildCases(t, cases)
}

// ─── DELETE ───────────────────────────────────────────────────────────────

func TestDelete(t *testing.T) {
	cases := []sqlCase{
		{
			name:    "postgres",
			dialect: pgDialect,
			build: func(d db.Dialect) (string, []any, error) {
				return qb.Delete("users").Where(qb.Eq("id", 1)).Build(d)
			},
			wantSQL: "DELETE FROM users WHERE id = $1",
			wantArg: []any{1},
		},
		{
			name:    "sqlite",
			dialect: sqliteDialect,
			build: func(d db.Dialect) (string, []any, error) {
				return qb.Delete("users").Where(qb.Eq("id", 1)).Build(d)
			},
			wantSQL: "DELETE FROM users WHERE id = ?",
			wantArg: []any{1},
		},
		{
			name:    "in list",
			dialect: sqliteDialect,
			build: func(d db.Dialect) (string, []any, error) {
				return qb.Delete("users").Where(qb.In("id", 1, 2)).Build(d)
			},
			wantSQL: "DELETE FROM users WHERE id IN (?,?)",
			wantArg: []any{1, 2},
		},
	}

	runBuildCases(t, cases)
}

// ─── ошибки ───────────────────────────────────────────────────────────────

func TestBuildErrors(t *testing.T) {
	cases := []struct {
		name    string
		dialect db.Dialect
		build   buildFunc
		want    error // nil — любая ошибка
	}{
		{
			name:    "nil dialect",
			dialect: nil,
			build: func(d db.Dialect) (string, []any, error) {
				return qb.Select("id").From("t").Build(d)
			},
			want: qb.ErrNilDialect,
		},
		{
			name:    "select without columns",
			dialect: pgDialect,
			build: func(d db.Dialect) (string, []any, error) {
				return qb.Select().From("t").Build(d)
			},
		},
		{
			name:    "select without table",
			dialect: pgDialect,
			build: func(d db.Dialect) (string, []any, error) {
				return qb.Select("id").Build(d)
			},
		},
		{
			name:    "negative limit",
			dialect: pgDialect,
			build: func(d db.Dialect) (string, []any, error) {
				return qb.Select("id").From("t").Limit(-1).Build(d)
			},
		},
		{
			name:    "insert without values",
			dialect: pgDialect,
			build: func(d db.Dialect) (string, []any, error) {
				return qb.Insert("t").Columns("a").Build(d)
			},
		},
		{
			name:    "returning unsupported",
			dialect: mysqlDialect,
			build: func(d db.Dialect) (string, []any, error) {
				return qb.Insert("t").Columns("a").Values(1).Returning("id").Build(d)
			},
			want: qb.ErrReturningUnsupported,
		},
		{
			name:    "update without where",
			dialect: pgDialect,
			build: func(d db.Dialect) (string, []any, error) {
				return qb.Update("t").Set("a", 1).Build(d)
			},
			want: qb.ErrEmptyWhere,
		},
		{
			name:    "update without set",
			dialect: pgDialect,
			build: func(d db.Dialect) (string, []any, error) {
				return qb.Update("t").Where(qb.Eq("id", 1)).Build(d)
			},
		},
		{
			name:    "delete without where",
			dialect: sqliteDialect,
			build: func(d db.Dialect) (string, []any, error) {
				return qb.Delete("t").Build(d)
			},
			want: qb.ErrEmptyWhere,
		},
		{
			name:    "delete nil dialect",
			dialect: nil,
			build: func(d db.Dialect) (string, []any, error) {
				return qb.Delete("t").Where(qb.Eq("id", 1)).Build(d)
			},
			want: qb.ErrNilDialect,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := tc.build(tc.dialect)
			if err == nil {
				t.Fatalf("expected error")
			}
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("want %v, got %v", tc.want, err)
			}
		})
	}
}

// ─── проверка идентификаторов ─────────────────────────────────────────────

// TestInvalidIdentifiers проверяет, что SQL не собирается из небезопасных
// имён колонок и таблиц: пользовательский ввод вроде ?sort= не должен
// превращаться в SQL.
func TestInvalidIdentifiers(t *testing.T) {
	injection := "id; DROP TABLE users"

	cases := []struct {
		name  string
		build buildFunc
	}{
		{
			name: "select column",
			build: func(d db.Dialect) (string, []any, error) {
				return qb.Select(injection).From("users").Build(d)
			},
		},
		{
			name: "select table",
			build: func(d db.Dialect) (string, []any, error) {
				return qb.Select("id").From("users; DROP TABLE users").Build(d)
			},
		},
		{
			name: "from alias",
			build: func(d db.Dialect) (string, []any, error) {
				return qb.Select("id").From("users u; DROP TABLE users").Build(d)
			},
		},
		{
			name: "order by",
			build: func(d db.Dialect) (string, []any, error) {
				return qb.Select("id").From("users").OrderBy(injection, false).Build(d)
			},
		},
		{
			name: "where column",
			build: func(d db.Dialect) (string, []any, error) {
				return qb.Select("id").From("users").Where(qb.Eq(injection, 1)).Build(d)
			},
		},
		{
			name: "where nested column",
			build: func(d db.Dialect) (string, []any, error) {
				return qb.Select("id").From("users").
					Where(qb.And(qb.Eq("id", 1), qb.Or(qb.Eq("name", "x"), qb.Gt(injection, 1)))).
					Build(d)
			},
		},
		{
			name: "where not column",
			build: func(d db.Dialect) (string, []any, error) {
				return qb.Select("id").From("users").Where(qb.Not(qb.Eq(injection, 1))).Build(d)
			},
		},
		{
			name: "insert table",
			build: func(d db.Dialect) (string, []any, error) {
				return qb.Insert("users; DROP TABLE users").Columns("id").Values(1).Build(d)
			},
		},
		{
			name: "insert column",
			build: func(d db.Dialect) (string, []any, error) {
				return qb.Insert("users").Columns(injection).Values(1).Build(d)
			},
		},
		{
			name: "insert returning",
			build: func(d db.Dialect) (string, []any, error) {
				return qb.Insert("users").Columns("id").Values(1).Returning(injection).Build(d)
			},
		},
		{
			name: "update table",
			build: func(d db.Dialect) (string, []any, error) {
				return qb.Update("users; DROP TABLE users").Set("name", "x").Where(qb.Eq("id", 1)).Build(d)
			},
		},
		{
			name: "update set",
			build: func(d db.Dialect) (string, []any, error) {
				return qb.Update("users").Set(injection, "x").Where(qb.Eq("id", 1)).Build(d)
			},
		},
		{
			name: "update where",
			build: func(d db.Dialect) (string, []any, error) {
				return qb.Update("users").Set("name", "x").Where(qb.Eq(injection, 1)).Build(d)
			},
		},
		{
			name: "delete table",
			build: func(d db.Dialect) (string, []any, error) {
				return qb.Delete("users; DROP TABLE users").Where(qb.Eq("id", 1)).Build(d)
			},
		},
		{
			name: "delete where",
			build: func(d db.Dialect) (string, []any, error) {
				return qb.Delete("users").Where(qb.Eq(injection, 1)).Build(d)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := tc.build(pgDialect)
			if !errors.Is(err, qb.ErrInvalidIdentifier) {
				t.Fatalf("want ErrInvalidIdentifier, got %v", err)
			}
		})
	}
}

// TestValidIdentifiers проверяет легитимные имена: простые, с квалификатором
// таблицы и с алиасом в From.
func TestValidIdentifiers(t *testing.T) {
	sql, args, err := qb.Select("u.id").
		From("public.users AS u").
		Where(qb.Eq("u.id", 1), qb.In("u.state", "a", "b")).
		OrderBy("u.id", false).
		Build(pgDialect)
	if err != nil {
		t.Fatalf("qualified identifiers: %v", err)
	}
	wantSQL := "SELECT u.id FROM public.users AS u WHERE u.id = $1 AND u.state IN ($2,$3) ORDER BY u.id ASC"
	if sql != wantSQL {
		t.Fatalf("sql:\n got: %s\nwant: %s", sql, wantSQL)
	}
	if !reflect.DeepEqual(args, []any{1, "a", "b"}) {
		t.Fatalf("args: %#v", args)
	}

	if _, _, err := qb.Update("public.users").Set("name", "bob").
		Where(qb.Eq("id", 1)).Build(pgDialect); err != nil {
		t.Fatalf("update qualified table: %v", err)
	}
	if _, _, err := qb.Delete("public.users").Where(qb.Eq("id", 1)).Build(pgDialect); err != nil {
		t.Fatalf("delete qualified table: %v", err)
	}
	if _, _, err := qb.Insert("users").Columns("id", "name").
		Values(1, "ann").Returning("id").Build(pgDialect); err != nil {
		t.Fatalf("insert: %v", err)
	}
}

// ─── helper ───────────────────────────────────────────────────────────────

func runBuildCases(t *testing.T, cases []sqlCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sql, args, err := tc.build(tc.dialect)
			if err != nil {
				t.Fatalf("build: %v", err)
			}
			if sql != tc.wantSQL {
				t.Fatalf("sql:\n got: %s\nwant: %s", sql, tc.wantSQL)
			}
			if !reflect.DeepEqual(args, tc.wantArg) {
				t.Fatalf("args: got %#v, want %#v", args, tc.wantArg)
			}
		})
	}
}
