package migrate

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

func TestMatchMigrationName(t *testing.T) {
	tests := []struct {
		name        string
		file        string
		wantVersion int64
		wantName    string
		wantOK      bool
		wantErr     bool
	}{
		{name: "plain", file: "0001_init.sql", wantVersion: 1, wantName: "init", wantOK: true},
		{name: "no padding", file: "7_add_users.sql", wantVersion: 7, wantName: "add_users", wantOK: true},
		{name: "leading zeros", file: "000007_x.sql", wantVersion: 7, wantName: "x", wantOK: true},
		{name: "spaces", file: "42_add posts.sql", wantVersion: 42, wantName: "add posts", wantOK: true},
		{name: "down file", file: "0001_init.down.sql", wantOK: false},
		{name: "down only suffix", file: "0001_.down.sql", wantOK: false},
		{name: "no version", file: "init.sql", wantOK: false},
		{name: "no name", file: "0001_.sql", wantOK: false},
		{name: "wrong ext", file: "0001_init.SQL", wantOK: false},
		{name: "not sql", file: "README.md", wantOK: false},
		{name: "non digit version", file: "v1_init.sql", wantOK: false},
		{name: "overflow", file: "99999999999999999999_x.sql", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			version, migName, ok, err := matchMigrationName(tt.file)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("matchMigrationName(%q): want error", tt.file)
				}
				return
			}
			if err != nil {
				t.Fatalf("matchMigrationName(%q): %v", tt.file, err)
			}
			if ok != tt.wantOK {
				t.Fatalf("matchMigrationName(%q): ok = %v, want %v", tt.file, ok, tt.wantOK)
			}
			if !ok {
				return
			}
			if version != tt.wantVersion || migName != tt.wantName {
				t.Fatalf("matchMigrationName(%q) = (%d, %q), want (%d, %q)",
					tt.file, version, migName, tt.wantVersion, tt.wantName)
			}
		})
	}
}

func TestLoadSortsAndFilters(t *testing.T) {
	fsys := fstest.MapFS{
		"migrations/0002_second.sql":           &fstest.MapFile{Data: []byte("SELECT 2;")},
		"migrations/0001_first.sql":            &fstest.MapFile{Data: []byte("SELECT 1;")},
		"migrations/0010_tenth.sql":            &fstest.MapFile{Data: []byte("SELECT 10;")},
		"migrations/0003_rolled_back.down.sql": &fstest.MapFile{Data: []byte("DROP TABLE x;")},
		"migrations/README.md":                 &fstest.MapFile{Data: []byte("docs")},
		"migrations/nested/0004_nested.sql":    &fstest.MapFile{Data: []byte("SELECT 4;")},
	}
	m := &Migrator{fsys: fsys, dir: "migrations"}

	files, err := m.load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if got := len(files); got != 3 {
		t.Fatalf("files = %d, want 3: %+v", got, files)
	}
	wantVersions := []int64{1, 2, 10}
	wantNames := []string{"first", "second", "tenth"}
	for i, file := range files {
		if file.version != wantVersions[i] || file.name != wantNames[i] {
			t.Fatalf("files[%d] = (%d, %q), want (%d, %q)",
				i, file.version, file.name, wantVersions[i], wantNames[i])
		}
		if file.path != "migrations/"+[]string{
			"0001_first.sql", "0002_second.sql", "0010_tenth.sql",
		}[i] {
			t.Fatalf("files[%d].path = %q", i, file.path)
		}
		if file.checksum != checksum([]byte(file.sql)) {
			t.Fatalf("files[%d].checksum does not match its body", i)
		}
	}
	if files[0].sql != "SELECT 1;" {
		t.Fatalf("files[0].sql = %q", files[0].sql)
	}
	if files[0].checksum == files[1].checksum {
		t.Fatal("different bodies must have different checksums")
	}
}

func TestLoadSortsNumerically(t *testing.T) {
	fsys := fstest.MapFS{
		"10_ten.sql":   &fstest.MapFile{Data: []byte("SELECT 10;")},
		"9_nine.sql":   &fstest.MapFile{Data: []byte("SELECT 9;")},
		"2_two.sql":    &fstest.MapFile{Data: []byte("SELECT 2;")},
		"0001_one.sql": &fstest.MapFile{Data: []byte("SELECT 1;")},
	}
	m := &Migrator{fsys: fsys, dir: "."}

	files, err := m.load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	want := []int64{1, 2, 9, 10}
	for i, file := range files {
		if file.version != want[i] {
			t.Fatalf("files[%d].version = %d, want %d (numeric order)", i, file.version, want[i])
		}
	}
}

func TestLoadEmptyDir(t *testing.T) {
	m := &Migrator{fsys: fstest.MapFS{}, dir: "."}
	files, err := m.load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(files) != 0 {
		t.Fatalf("files = %d, want 0", len(files))
	}
}

func TestLoadMissingDir(t *testing.T) {
	m := &Migrator{fsys: fstest.MapFS{}, dir: "absent"}
	if _, err := m.load(); err == nil {
		t.Fatal("want error for missing dir")
	}
}

func TestLoadDuplicateVersion(t *testing.T) {
	tests := []struct {
		name string
		fsys fstest.MapFS
	}{
		{
			name: "numeric duplicate",
			fsys: fstest.MapFS{
				"0001_a.sql": &fstest.MapFile{Data: []byte("SELECT 1;")},
				"1_b.sql":    &fstest.MapFile{Data: []byte("SELECT 2;")},
			},
		},
		{
			name: "three digit duplicate",
			fsys: fstest.MapFS{
				"0001_a.sql":  &fstest.MapFile{Data: []byte("SELECT 1;")},
				"00001_b.sql": &fstest.MapFile{Data: []byte("SELECT 2;")},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := &Migrator{fsys: tt.fsys, dir: "."}
			_, err := m.load()
			if !errors.Is(err, ErrDuplicateVersion) {
				t.Fatalf("load: want ErrDuplicateVersion, got %v", err)
			}
			if !strings.Contains(err.Error(), "version 1") {
				t.Fatalf("error must name the version: %v", err)
			}
		})
	}
}

func TestChecksum(t *testing.T) {
	tests := []struct {
		body string
		want string
	}{
		{body: "", want: "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"},
		{body: "hello", want: "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824"},
	}
	for _, tt := range tests {
		if got := checksum([]byte(tt.body)); got != tt.want {
			t.Fatalf("checksum(%q) = %s, want %s", tt.body, got, tt.want)
		}
	}

	a := checksum([]byte("SELECT 1;"))
	b := checksum([]byte("SELECT 1; "))
	if a == b {
		t.Fatal("checksum must depend on every byte")
	}
}

func TestSplitStatements(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want []string
	}{
		{
			name: "empty",
			in:   "",
			want: nil,
		},
		{
			name: "only separators and spaces",
			in:   " ; ;\n ; ",
			want: nil,
		},
		{
			name: "several statements",
			in:   "CREATE TABLE t (id INT);\nINSERT INTO t VALUES (1);\nSELECT * FROM t;",
			want: []string{
				"CREATE TABLE t (id INT)",
				"INSERT INTO t VALUES (1)",
				"SELECT * FROM t",
			},
		},
		{
			name: "no trailing semicolon",
			in:   "SELECT 1;\nSELECT 2",
			want: []string{"SELECT 1", "SELECT 2"},
		},
		{
			name: "semicolon inside string",
			in:   "INSERT INTO t VALUES ('a;b'); SELECT 1;",
			want: []string{"INSERT INTO t VALUES ('a;b')", "SELECT 1"},
		},
		{
			name: "doubled quote inside string",
			in:   "INSERT INTO t VALUES ('it''s; fine'); SELECT 1;",
			want: []string{"INSERT INTO t VALUES ('it''s; fine')", "SELECT 1"},
		},
		{
			name: "backslash escaped quote",
			in:   `INSERT INTO t VALUES ('a\';b'); SELECT 1;`,
			want: []string{`INSERT INTO t VALUES ('a\';b')`, "SELECT 1"},
		},
		{
			name: "unterminated string is one statement",
			in:   "SELECT 'abc;",
			want: []string{"SELECT 'abc;"},
		},
		{
			name: "quoted identifier",
			in:   `CREATE TABLE "a;b" (id INT); SELECT "x;y" FROM "a;b";`,
			want: []string{`CREATE TABLE "a;b" (id INT)`, `SELECT "x;y" FROM "a;b"`},
		},
		{
			name: "line comment",
			in:   "-- leading; comment\nSELECT 1; -- trailing; comment\n",
			want: []string{"-- leading; comment\nSELECT 1"},
		},
		{
			name: "block comment",
			in:   "/* c1; /* nested; */ c2; */ SELECT 1;",
			want: []string{"/* c1; /* nested; */ c2; */ SELECT 1"},
		},
		{
			name: "comment only",
			in:   "-- a;\n/* b; */\n",
			want: nil,
		},
		{
			name: "dollar quote",
			in:   "CREATE FUNCTION f() RETURNS void AS $$ BEGIN; PERFORM 1; END; $$ LANGUAGE plpgsql;\nSELECT 1;",
			want: []string{
				"CREATE FUNCTION f() RETURNS void AS $$ BEGIN; PERFORM 1; END; $$ LANGUAGE plpgsql",
				"SELECT 1",
			},
		},
		{
			name: "tagged dollar quote",
			in:   "DO $body$ BEGIN; END; $body$; SELECT 1",
			want: []string{"DO $body$ BEGIN; END; $body$", "SELECT 1"},
		},
		{
			name: "positional parameters are not dollar quotes",
			in:   "SELECT $1; SELECT $2;",
			want: []string{"SELECT $1", "SELECT $2"},
		},
		{
			name: "unterminated dollar quote",
			in:   "SELECT $$a;",
			want: []string{"SELECT $$a;"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := splitStatements(tt.in); !slices.Equal(got, tt.want) {
				t.Fatalf("splitStatements(%q)\n got: %#v\nwant: %#v", tt.in, got, tt.want)
			}
		})
	}
}

func TestPendingMissingMigration(t *testing.T) {
	m := &Migrator{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	files := []migration{
		{version: 2, name: "two", checksum: "b"},
	}
	applied := map[int64]appliedRecord{
		1: {name: "one", checksum: "a"},
		2: {name: "two", checksum: "b"},
	}

	pending, err := m.pending(context.Background(), files, applied)
	if !errors.Is(err, ErrMissingMigration) {
		t.Fatalf("want ErrMissingMigration, got %v", err)
	}
	if pending != nil {
		t.Fatalf("pending must be nil on error: %+v", pending)
	}
	if !strings.Contains(err.Error(), "version 1") || !strings.Contains(err.Error(), "one") {
		t.Fatalf("error must name the missing version and migration: %v", err)
	}

	// С флагом отсутствие файла — только предупреждение.
	m.AllowMissingMigrations = true
	pending, err = m.pending(context.Background(), files, applied)
	if err != nil {
		t.Fatalf("AllowMissingMigrations must suppress the error: %v", err)
	}
	if len(pending) != 0 {
		t.Fatalf("pending = %+v, want none", pending)
	}
}

func TestPendingReportsMismatchAndMissing(t *testing.T) {
	m := &Migrator{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	files := []migration{
		{version: 1, name: "one", checksum: "changed"},
		{version: 3, name: "three", checksum: "c"},
	}
	applied := map[int64]appliedRecord{
		1: {name: "one", checksum: "original"},
		2: {name: "two", checksum: "b"},
	}

	_, err := m.pending(context.Background(), files, applied)
	if !errors.Is(err, ErrChecksumMismatch) || !errors.Is(err, ErrMissingMigration) {
		t.Fatalf("want both checksum mismatch and missing migration, got %v", err)
	}
}

func TestWithAllowMissingMigrations(t *testing.T) {
	m := &Migrator{}
	WithAllowMissingMigrations()(m)
	if !m.AllowMissingMigrations {
		t.Fatal("WithAllowMissingMigrations must set the flag")
	}
}

func TestBuildStatus(t *testing.T) {
	files := []migration{
		{version: 1, name: "first", checksum: "aaa"},
		{version: 2, name: "second", checksum: "bbb"},
		{version: 3, name: "third", checksum: "ccc"},
	}
	applied := map[int64]appliedRecord{
		1: {name: "first", checksum: "aaa"},
		2: {name: "second", checksum: "old"},
		4: {name: "gone", checksum: "ddd"},
	}

	got := buildStatus(files, applied)
	want := []Status{
		{Version: 1, Name: "first", Applied: true, Checksum: "aaa"},
		{Version: 2, Name: "second", Applied: true, Checksum: "bbb",
			AppliedChecksum: "old", ChecksumMismatch: true},
		{Version: 3, Name: "third", Checksum: "ccc"},
		{Version: 4, Name: "gone", Applied: true, Checksum: "ddd",
			AppliedChecksum: "ddd", Missing: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("buildStatus:\n got: %#v\nwant: %#v", got, want)
	}
}

func TestNilMigrator(t *testing.T) {
	var m *Migrator
	if err := m.Init(context.Background()); err == nil {
		t.Fatal("Init on nil Migrator must fail")
	}
	if _, err := m.Status(context.Background()); err == nil {
		t.Fatal("Status on nil Migrator must fail")
	}
}

func TestNewValidation(t *testing.T) {
	if _, err := New(nil, ".", nil, nil); err == nil {
		t.Fatal("New with nil fs.FS must fail")
	}
	if _, err := New(fstest.MapFS{}, ".", nil, nil); err == nil {
		t.Fatal("New with nil db must fail")
	}
}
