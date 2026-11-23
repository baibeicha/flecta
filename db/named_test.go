package db

import (
	"fmt"
	"strings"
	"testing"
)

type testDialect struct{}

func (testDialect) Name() string               { return "test" }
func (testDialect) Placeholder(n int) string   { return fmt.Sprintf("$%d", n) }
func (testDialect) SupportsSavepoints() bool   { return true }
func (testDialect) SupportsReturning() bool    { return false }
func (testDialect) SupportsLastInsertID() bool { return true }

// mysqlDialect — тот же диалект, но с MySQL-правилами разбора строк и
// комментариев.
type mysqlDialect struct{ testDialect }

func (mysqlDialect) Name() string { return "mysql" }

func TestRewriteNamed(t *testing.T) {
	tests := []struct {
		name    string
		dialect Dialect
		query   string
		named   Named
		wantSQL string
		want    []any
		wantErr string
	}{
		{
			name:    "simple",
			query:   "SELECT * FROM users WHERE id = :id AND name = :name",
			named:   Named{"id": 1, "name": "ann"},
			wantSQL: "SELECT * FROM users WHERE id = $1 AND name = $2",
			want:    []any{1, "ann"},
		},
		{
			name:    "repeated name",
			query:   "SELECT :x + :x",
			named:   Named{"x": 2},
			wantSQL: "SELECT $1 + $2",
			want:    []any{2, 2},
		},
		{
			name:    "literal untouched",
			query:   "SELECT ':id', id FROM t WHERE id = :id",
			named:   Named{"id": 5},
			wantSQL: "SELECT ':id', id FROM t WHERE id = $1",
			want:    []any{5},
		},
		{
			name:    "quoted identifier untouched",
			query:   `SELECT ":id" FROM t WHERE id = :id`,
			named:   Named{"id": 5},
			wantSQL: `SELECT ":id" FROM t WHERE id = $1`,
			want:    []any{5},
		},
		{
			name:    "postgres cast untouched",
			query:   "SELECT id::text FROM t WHERE id = :id",
			named:   Named{"id": 5},
			wantSQL: "SELECT id::text FROM t WHERE id = $1",
			want:    []any{5},
		},
		{
			name:    "line comment untouched",
			query:   "SELECT id FROM t -- :nope\nWHERE id = :id",
			named:   Named{"id": 5},
			wantSQL: "SELECT id FROM t -- :nope\nWHERE id = $1",
			want:    []any{5},
		},
		{
			name:    "block comment untouched",
			query:   "SELECT /* :nope */ id FROM t WHERE id = :id",
			named:   Named{"id": 5},
			wantSQL: "SELECT /* :nope */ id FROM t WHERE id = $1",
			want:    []any{5},
		},
		{
			name:    "dollar quoted untouched",
			query:   "SELECT $$:nope$$ WHERE id = :id",
			named:   Named{"id": 5},
			wantSQL: "SELECT $$:nope$$ WHERE id = $1",
			want:    []any{5},
		},
		{
			name:    "missing",
			query:   "SELECT :missing",
			named:   Named{"id": 1},
			wantErr: "is missing",
		},
		{
			name:    "unused",
			query:   "SELECT :id",
			named:   Named{"id": 1, "extra": 2},
			wantErr: "not used",
		},
		{
			name:    "mixed positional",
			query:   "SELECT :id, ?",
			named:   Named{"id": 1},
			wantErr: "mix",
		},

		// ─── MySQL-специфика (B-07) ──────────────────────────────────────
		{
			name:    "mysql doubled quote",
			dialect: mysqlDialect{},
			query:   "SELECT 'it''s :nope', id FROM t WHERE id = :id",
			named:   Named{"id": 5},
			wantSQL: "SELECT 'it''s :nope', id FROM t WHERE id = $1",
			want:    []any{5},
		},
		{
			name:    "mysql backslash escaped quote keeps string intact",
			dialect: mysqlDialect{},
			query:   `SELECT 'a\';:nope', id FROM t WHERE id = :id`,
			named:   Named{"id": 5},
			wantSQL: `SELECT 'a\';:nope', id FROM t WHERE id = $1`,
			want:    []any{5},
		},
		{
			name:    "mysql escaped backslash",
			dialect: mysqlDialect{},
			query:   `SELECT 'a\\', :id FROM t`,
			named:   Named{"id": 5},
			wantSQL: `SELECT 'a\\', $1 FROM t`,
			want:    []any{5},
		},
		{
			name:    "mysql double dash without space is not a comment",
			dialect: mysqlDialect{},
			query:   "SELECT 1--2, :id FROM t",
			named:   Named{"id": 5},
			wantSQL: "SELECT 1--2, $1 FROM t",
			want:    []any{5},
		},
		{
			name:    "mysql double dash with space is a comment",
			dialect: mysqlDialect{},
			query:   "SELECT 1 -- :nope\nFROM t WHERE id = :id",
			named:   Named{"id": 5},
			wantSQL: "SELECT 1 -- :nope\nFROM t WHERE id = $1",
			want:    []any{5},
		},
		{
			name:    "mysql double dash at end of line is a comment",
			dialect: mysqlDialect{},
			query:   "SELECT id FROM t WHERE id = :id -- :tail",
			named:   Named{"id": 5},
			wantSQL: "SELECT id FROM t WHERE id = $1 -- :tail",
			want:    []any{5},
		},
		{
			name:    "standard parser treats any double dash as a comment",
			dialect: testDialect{},
			query:   "SELECT 1--2, :id FROM t",
			named:   Named{"id": 5},
			wantErr: "not used",
		},
		{
			name:    "standard parser does not understand mysql backslash escape",
			dialect: testDialect{},
			query:   `SELECT 'a\';x', id FROM t WHERE id = :id`,
			named:   Named{"id": 5},
			wantErr: "not used",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := tt.dialect
			if d == nil {
				d = testDialect{}
			}
			sql, args, err := rewriteNamed(d, tt.query, tt.named)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("want error %q, got %v", tt.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if sql != tt.wantSQL {
				t.Fatalf("sql = %q, want %q", sql, tt.wantSQL)
			}
			if len(args) != len(tt.want) {
				t.Fatalf("args = %v, want %v", args, tt.want)
			}
			for i := range args {
				if fmt.Sprint(args[i]) != fmt.Sprint(tt.want[i]) {
					t.Fatalf("arg %d = %v, want %v", i, args[i], tt.want[i])
				}
			}
		})
	}
}

func TestHasPositional(t *testing.T) {
	tests := []struct {
		name    string
		dialect Dialect
		query   string
		want    bool
	}{
		{name: "literal", query: "SELECT '?'", want: false},
		{name: "plain", query: "SELECT * WHERE id = ?", want: true},
		{name: "cast", query: "SELECT id::text", want: false},
		{name: "dollar placeholder", query: "SELECT $1", want: true},
		{name: "dollar quote", query: "SELECT $$?$$", want: false},
		{name: "line comment standard", query: "SELECT 1--2 ?", want: false},
		{name: "line comment with space", query: "SELECT 1 -- ?\n", want: false},
		{name: "mysql double dash without space", dialect: mysqlDialect{}, query: "SELECT 1--2 ?", want: true},
		{name: "mysql double dash with space", dialect: mysqlDialect{}, query: "SELECT 1 -- ?", want: false},
		{name: "mysql escaped quote", dialect: mysqlDialect{}, query: `SELECT 'a\';?'`, want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := tt.dialect
			if d == nil {
				d = testDialect{}
			}
			if got := hasPositional(d, tt.query); got != tt.want {
				t.Fatalf("hasPositional(%q) = %v, want %v", tt.query, got, tt.want)
			}
		})
	}
}
