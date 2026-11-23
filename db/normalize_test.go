package db

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestNormalizeSQL(t *testing.T) {
	tests := []struct {
		name  string
		in    string
		want  string
		leaks []string
	}{
		{
			name: "string literal",
			in:   "SELECT * FROM users WHERE email = 'ann@example.com'",
			want: "SELECT * FROM users WHERE email = ?",
		},
		{
			name: "number literal",
			in:   "SELECT * FROM users WHERE id = 42 AND balance > 1000.50",
			want: "SELECT * FROM users WHERE id = ? AND balance > ?",
		},
		{
			name: "negative and exponent",
			in:   "SELECT -1, 1e10, 0x1F",
			want: "SELECT -?, ?, ?",
		},
		{
			name:  "doubled quote",
			in:    "SELECT 'it''s secret' FROM t",
			want:  "SELECT ? FROM t",
			leaks: []string{"it", "secret"},
		},
		{
			name:  "backslash escaped quote",
			in:    `SELECT 'a\';b' FROM t`,
			want:  "SELECT ? FROM t",
			leaks: []string{"a", "b"},
		},
		{
			name: "line comment preserved",
			in:   "SELECT id FROM t -- WHERE password = 'hunter2'\nWHERE id = :id",
			want: "SELECT id FROM t -- WHERE password = 'hunter2'\nWHERE id = :id",
			// Комментарии сохраняются: литералы в них не нормализуются.
		},
		{
			name: "block comment preserved",
			in:   "SELECT /* note = 'x' */ id FROM t WHERE id = 7",
			want: "SELECT /* note = 'x' */ id FROM t WHERE id = ?",
		},
		{
			name: "quoted identifier untouched",
			in:   `SELECT "col1", "a""b" FROM t WHERE id = 1`,
			want: `SELECT "col1", "a""b" FROM t WHERE id = ?`,
		},
		{
			name: "identifiers with digits untouched",
			in:   "SELECT col1, _c2, t3.x4 FROM t3 WHERE x = 5",
			want: "SELECT col1, _c2, t3.x4 FROM t3 WHERE x = ?",
		},
		{
			name: "positional placeholders untouched",
			in:   "SELECT * FROM t WHERE id = $1 AND name = $2",
			want: "SELECT * FROM t WHERE id = $1 AND name = $2",
		},
		{
			name:  "dollar quoted literal",
			in:    "SELECT $$ secret $$, $tag$secret$tag$ FROM t",
			want:  "SELECT ?, ? FROM t",
			leaks: []string{"secret"},
		},
		{
			name:  "mysql backslash escape",
			in:    `SELECT 'a\\b', id FROM t WHERE id = 1`,
			want:  "SELECT ?, id FROM t WHERE id = ?",
			leaks: []string{"a", "b"},
		},
		{
			name: "nil and empty",
			in:   "",
			want: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := normalizeSQL(tt.in)
			if got != tt.want {
				t.Fatalf("normalizeSQL(%q)\n got: %q\nwant: %q", tt.in, got, tt.want)
			}
			for _, leak := range tt.leaks {
				if strings.Contains(got, leak) {
					t.Fatalf("normalized SQL leaked %q: %q", leak, got)
				}
			}
		})
	}
}

func TestNormalizeSQLTruncates(t *testing.T) {
	long := "SELECT " + strings.Repeat("col, ", 200) + "1"
	got := normalizeSQL(long)
	if !utf8.ValidString(got) {
		t.Fatalf("normalized SQL is not valid UTF-8: %q", got)
	}
	if n := utf8.RuneCountInString(got); n != maxNormalizedSQLLen {
		t.Fatalf("length = %d, want %d", n, maxNormalizedSQLLen)
	}
	if !strings.HasSuffix(got, "...") {
		t.Fatalf("truncated SQL must end with ellipsis: %q", got)
	}

	// Ровно лимит — без обрезки.
	exact := strings.Repeat("a", maxNormalizedSQLLen)
	if got := normalizeSQL(exact); got != exact {
		t.Fatalf("SQL of exactly %d chars must not be truncated (got %d)", maxNormalizedSQLLen, len(got))
	}
}

func TestNormalizeSQLDropsSecrets(t *testing.T) {
	query := `INSERT INTO users (email, password, age) VALUES ('ann@example.com', 'hunter2', 30)`
	got := normalizeSQL(query)
	for _, secret := range []string{"ann@example.com", "hunter2", "30"} {
		if strings.Contains(got, secret) {
			t.Fatalf("normalized SQL contains %q: %q", secret, got)
		}
	}
	if strings.Count(got, "?") != 3 {
		t.Fatalf("want 3 placeholders, got %q", got)
	}
}
