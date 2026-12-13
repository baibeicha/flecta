package inbox

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/baibeicha/flecta/config"
	"github.com/baibeicha/flecta/db"
)

type fakeDialect struct{}

func (fakeDialect) Name() string               { return "sqlite" }
func (fakeDialect) Placeholder(int) string     { return "?" }
func (fakeDialect) SupportsSavepoints() bool   { return false }
func (fakeDialect) SupportsReturning() bool    { return false }
func (fakeDialect) SupportsLastInsertID() bool { return true }

func init() {
	sql.Register("inboxtest_shared", &sharedFakeDriver{})
	db.Register("inboxtest_shared", func(_ context.Context, cfg *db.Connection) (*sql.DB, db.Dialect, error) {
		sqlDB, err := sql.Open("inboxtest_shared", cfg.DSN.Reveal())
		if err != nil {
			return nil, nil, err
		}
		return sqlDB, fakeDialect{}, nil
	})
}

type fakeState struct {
	mu      sync.Mutex
	execs   []string
	handled map[string]bool
}

type sharedFakeDriver struct{}

func (d *sharedFakeDriver) Open(dsn string) (driver.Conn, error) {
	return &fakeConn{state: getState(dsn)}, nil
}

var (
	statesMu sync.Mutex
	states   = map[string]*fakeState{}
)

func getState(name string) *fakeState {
	statesMu.Lock()
	defer statesMu.Unlock()
	s, ok := states[name]
	if !ok {
		s = &fakeState{handled: make(map[string]bool)}
		states[name] = s
	}
	return s
}

type fakeConn struct {
	state *fakeState
}

func (c *fakeConn) Prepare(query string) (driver.Stmt, error) {
	return &fakeStmt{state: c.state, query: query}, nil
}
func (c *fakeConn) Close() error              { return nil }
func (c *fakeConn) Begin() (driver.Tx, error) { return &fakeTx{}, nil }

func (c *fakeConn) ExecContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	c.state.mu.Lock()
	c.state.execs = append(c.state.execs, query)
	c.state.mu.Unlock()
	return driver.RowsAffected(1), nil
}

func (c *fakeConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	var key string
	if len(args) > 0 {
		if s, ok := args[0].Value.(string); ok {
			key = s
		}
	}
	c.state.mu.Lock()
	exists := c.state.handled[key]
	c.state.mu.Unlock()
	var n int64
	if exists {
		n = 1
	}
	return &fakeRows{val: n}, nil
}

type fakeTx struct{}

func (t *fakeTx) Commit() error   { return nil }
func (t *fakeTx) Rollback() error { return nil }

type fakeStmt struct {
	state *fakeState
	query string
}

func (s *fakeStmt) Close() error  { return nil }
func (s *fakeStmt) NumInput() int { return -1 }
func (s *fakeStmt) Exec(args []driver.Value) (driver.Result, error) {
	return driver.RowsAffected(1), nil
}
func (s *fakeStmt) Query(args []driver.Value) (driver.Rows, error) {
	return &fakeRows{}, nil
}

type fakeRows struct {
	val  int64
	done bool
}

func (r *fakeRows) Columns() []string { return []string{"count"} }
func (r *fakeRows) Close() error      { return nil }
func (r *fakeRows) Next(dest []driver.Value) error {
	if r.done {
		return io.EOF
	}
	r.done = true
	dest[0] = r.val
	return nil
}

func TestCreateTableSQL(t *testing.T) {
	sqlDefault := CreateTableSQL("")
	if !strings.Contains(sqlDefault, "CREATE TABLE IF NOT EXISTS "+DefaultTable) {
		t.Fatalf("default SQL = %q", sqlDefault)
	}
	if !strings.Contains(sqlDefault, "key TEXT PRIMARY KEY") {
		t.Fatalf("missing primary key in %q", sqlDefault)
	}
	if !strings.Contains(sqlDefault, "created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP") {
		t.Fatalf("missing created_at in %q", sqlDefault)
	}

	sqlCustom := CreateTableSQL("custom_inbox")
	if !strings.Contains(sqlCustom, "CREATE TABLE IF NOT EXISTS custom_inbox") {
		t.Fatalf("custom SQL = %q", sqlCustom)
	}

	// Invalid table name falls back to DefaultTable.
	sqlInvalid := CreateTableSQL("bad-table; DROP TABLE x")
	if !strings.Contains(sqlInvalid, "CREATE TABLE IF NOT EXISTS "+DefaultTable) {
		t.Fatalf("invalid table fallback SQL = %q", sqlInvalid)
	}
}

func TestEnsureTableAndHandled(t *testing.T) {
	ctx := context.Background()
	d, err := db.Open(ctx, &db.Section{
		Driver: "inboxtest_shared",
		DSN:    config.Secret(t.Name()),
	}, nil)
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer func() { _ = d.Close() }()

	in, err := New(d, "", nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if err := in.EnsureTable(ctx); err != nil {
		t.Fatalf("EnsureTable: %v", err)
	}

	st := getState(t.Name())
	st.mu.Lock()
	execCount := len(st.execs)
	var lastExec string
	if execCount > 0 {
		lastExec = st.execs[execCount-1]
	}
	st.mu.Unlock()
	if execCount == 0 || lastExec != CreateTableSQL(DefaultTable) {
		t.Fatalf("EnsureTable executed %q, want %q", lastExec, CreateTableSQL(DefaultTable))
	}

	ok, err := in.Handled(ctx, "msg-1")
	if err != nil {
		t.Fatalf("Handled(msg-1) before: %v", err)
	}
	if ok {
		t.Fatal("expected Handled=false before key is recorded")
	}

	st.mu.Lock()
	st.handled["msg-1"] = true
	st.mu.Unlock()

	ok, err = in.Handled(ctx, "msg-1")
	if err != nil {
		t.Fatalf("Handled(msg-1) after: %v", err)
	}
	if !ok {
		t.Fatal("expected Handled=true after key is recorded")
	}

	if _, err := in.Handled(ctx, ""); err == nil {
		t.Fatal("expected error for empty key")
	}
	var nilInbox *Inbox
	if err := nilInbox.EnsureTable(ctx); err == nil {
		t.Fatal("expected error for nil inbox EnsureTable")
	}
	if _, err := nilInbox.Handled(ctx, "msg-1"); err == nil {
		t.Fatal("expected error for nil inbox Handled")
	}
}

func TestEnsureTableAndHandleColumnParity(t *testing.T) {
	ctx := context.Background()
	d, err := db.Open(ctx, &db.Section{
		Driver: "inboxtest_shared",
		DSN:    config.Secret(t.Name()),
	}, nil)
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer func() { _ = d.Close() }()

	in, err := New(d, "", nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := in.EnsureTable(ctx); err != nil {
		t.Fatalf("EnsureTable: %v", err)
	}
	ok, err := in.Handle(ctx, "msg-parity", func(context.Context, *db.Tx) error { return nil })
	if err != nil || !ok {
		t.Fatalf("Handle: ok=%v err=%v", ok, err)
	}

	st := getState(t.Name())
	st.mu.Lock()
	defer st.mu.Unlock()
	if len(st.execs) < 2 {
		t.Fatalf("expected at least 2 execs (EnsureTable + Handle), got %d", len(st.execs))
	}
	if !strings.Contains(st.execs[0], "created_at") {
		t.Fatalf("EnsureTable DDL missing created_at: %q", st.execs[0])
	}
	if !strings.Contains(st.execs[1], "created_at") {
		t.Fatalf("Handle INSERT missing created_at: %q", st.execs[1])
	}
}
