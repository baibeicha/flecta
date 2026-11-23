package repo_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/baibeicha/flecta/config"
	"github.com/baibeicha/flecta/db"
	"github.com/baibeicha/flecta/db/qb"
	"github.com/baibeicha/flecta/db/qb/repo"
	"github.com/baibeicha/flecta/db/sqlite"
)

type user struct {
	ID    int64   `db:"id"`
	Name  string  `db:"name"`
	Email *string `db:"email"`
	Age   int     `db:"age"`
}

const createUsers = `CREATE TABLE users (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	name TEXT NOT NULL,
	email TEXT,
	age INTEGER NOT NULL DEFAULT 0
)`

func ptr[T any](v T) *T { return &v }

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// openDB открывает изолированную in-memory SQLite на каждый тест.
func openDB(tb testing.TB) *db.DB {
	tb.Helper()
	sqlite.Enable()
	dsn := fmt.Sprintf("file:%s?mode=memory&cache=shared", strings.ReplaceAll(tb.Name(), "/", "_"))
	d, err := db.Open(context.Background(), &db.Section{
		Driver:  "sqlite",
		DSN:     config.Secret(dsn),
		MaxOpen: 1,
		MaxIdle: 1,
	}, discardLogger())
	if err != nil {
		tb.Fatalf("open sqlite: %v", err)
	}
	tb.Cleanup(func() { _ = d.Close() })
	return d
}

// setupUsers создаёт таблицу users и репозиторий поверх неё.
func setupUsers(t *testing.T) (*db.DB, *repo.Repo[user]) {
	t.Helper()
	d := openDB(t)
	if _, err := d.Exec(context.Background(), createUsers); err != nil {
		t.Fatalf("create table: %v", err)
	}
	return d, repo.New[user](d, "users")
}

// seed вставляет len(names) записей и возвращает их (с заполненными ID).
func seed(t *testing.T, r *repo.Repo[user], names ...string) []user {
	t.Helper()
	ctx := context.Background()
	out := make([]user, 0, len(names))
	for i, name := range names {
		u := user{
			Name:  name,
			Email: ptr(strings.ToLower(name) + "@example.com"),
			Age:   20 + i,
		}
		if err := r.Insert(ctx, &u); err != nil {
			t.Fatalf("insert %q: %v", name, err)
		}
		out = append(out, u)
	}
	return out
}

func ids(items []user) []int64 {
	out := make([]int64, len(items))
	for i, it := range items {
		out[i] = it.ID
	}
	return out
}

func equalIDs(got []user, want []int64) bool {
	g := ids(got)
	if len(g) != len(want) {
		return false
	}
	for i := range g {
		if g[i] != want[i] {
			return false
		}
	}
	return true
}

func TestInsert(t *testing.T) {
	_, r := setupUsers(t)
	ctx := context.Background()

	u := user{Name: "Ann", Email: ptr("ann@example.com"), Age: 30}
	if err := r.Insert(ctx, &u); err != nil {
		t.Fatalf("insert: %v", err)
	}
	if u.ID == 0 {
		t.Fatalf("insert must fill PK: %+v", u)
	}

	got, err := r.ByID(ctx, u.ID)
	if err != nil {
		t.Fatalf("by id: %v", err)
	}
	if got.Name != "Ann" || got.Age != 30 || got.Email == nil || *got.Email != "ann@example.com" {
		t.Fatalf("by id: %+v", got)
	}

	// NULL в необязательной колонке.
	bob := user{Name: "Bob", Age: 41}
	if err := r.Insert(ctx, &bob); err != nil {
		t.Fatalf("insert bob: %v", err)
	}
	gotBob, err := r.ByID(ctx, bob.ID)
	if err != nil {
		t.Fatalf("by id bob: %v", err)
	}
	if gotBob.Email != nil {
		t.Fatalf("NULL must map to nil: %+v", gotBob)
	}
	if gotBob.ID <= u.ID {
		t.Fatalf("generated ids must grow: %d, %d", gotBob.ID, u.ID)
	}

	if err := r.Insert(ctx, nil); err == nil {
		t.Fatal("nil value must fail")
	}
}

func TestByIDNotFound(t *testing.T) {
	_, r := setupUsers(t)

	_, err := r.ByID(context.Background(), int64(999))
	if !errors.Is(err, db.ErrNoRows) {
		t.Fatalf("want db.ErrNoRows, got %v", err)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("want sql.ErrNoRows, got %v", err)
	}
}

func TestAll(t *testing.T) {
	_, r := setupUsers(t)
	ctx := context.Background()
	seed(t, r, "Ann", "Bob", "Cid")

	all, err := r.All(ctx, repo.OrderBy("id", false))
	if err != nil {
		t.Fatalf("all: %v", err)
	}
	if !equalIDs(all, []int64{1, 2, 3}) {
		t.Fatalf("all: %v", ids(all))
	}
	if all[1].Name != "Bob" || all[1].Email == nil {
		t.Fatalf("all[1]: %+v", all[1])
	}

	filtered, err := r.All(ctx,
		repo.Where(qb.Gt("id", int64(1))),
		repo.OrderBy("id", true),
		repo.Limit(1),
	)
	if err != nil {
		t.Fatalf("filtered: %v", err)
	}
	if len(filtered) != 1 || filtered[0].Name != "Cid" {
		t.Fatalf("filtered: %+v", filtered)
	}

	empty, err := r.All(ctx, repo.Where(qb.Eq("name", "nobody")))
	if err != nil {
		t.Fatalf("empty: %v", err)
	}
	if empty == nil || len(empty) != 0 {
		t.Fatalf("empty must be non-nil empty slice: %#v", empty)
	}

	if _, err := r.All(ctx, repo.Offset(1)); err == nil {
		t.Fatal("Offset without Limit must fail")
	}
}

// TestAllRejectsInvalidOrder проверяет, что сортировка из пользовательского
// ввода не может стать SQL-фрагментом.
func TestAllRejectsInvalidOrder(t *testing.T) {
	_, r := setupUsers(t)
	ctx := context.Background()
	seed(t, r, "Ann", "Bob")

	if _, err := r.All(ctx, repo.OrderBy("id; DROP TABLE users", false)); !errors.Is(err, qb.ErrInvalidIdentifier) {
		t.Fatalf("want ErrInvalidIdentifier, got %v", err)
	}
	// Колонка в WHERE проверяется предикатом.
	if _, err := r.All(ctx, repo.Where(qb.Eq("id; DROP TABLE users", 1))); !errors.Is(err, qb.ErrInvalidIdentifier) {
		t.Fatalf("where: want ErrInvalidIdentifier, got %v", err)
	}
	// Легитимная колонка с квалификатором таблицы проходит.
	all, err := r.All(ctx, repo.OrderBy("users.id", true))
	if err != nil {
		t.Fatalf("qualified order by: %v", err)
	}
	if len(all) != 2 || all[0].Name != "Bob" {
		t.Fatalf("qualified order by items: %+v", all)
	}
}

// TestNewRejectsInvalidIdentifiers проверяет проверку таблицы/колонок из
// конфигурации репозитория.
func TestNewRejectsInvalidIdentifiers(t *testing.T) {
	d := openDB(t)

	cases := []struct {
		name string
		err  error
	}{
		{
			name: "table injection",
			err:  repo.New[user](d, "users; DROP TABLE users").Err(),
		},
		{
			name: "table alias not allowed",
			err:  repo.New[user](d, "users u").Err(),
		},
		{
			name: "WithColumns injection",
			err:  repo.New[user](d, "users", repo.WithColumns("id; DROP TABLE users")).Err(),
		},
		{
			name: "WithPK injection",
			err:  repo.New[user](d, "users", repo.WithPK("id; DROP TABLE users")).Err(),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if !errors.Is(tc.err, qb.ErrInvalidIdentifier) {
				t.Fatalf("want ErrInvalidIdentifier, got %v", tc.err)
			}
		})
	}
}

func TestPageRejectsInvalidOrder(t *testing.T) {
	_, r := setupUsers(t)
	ctx := context.Background()

	if _, err := r.Page(ctx, repo.PageOpts{Limit: 1, Order: "id; DROP TABLE users"}); !errors.Is(err, qb.ErrInvalidIdentifier) {
		t.Fatalf("want ErrInvalidIdentifier, got %v", err)
	}
	if _, err := r.Page(ctx, repo.PageOpts{Limit: 1, Order: "users.id"}); err != nil {
		t.Fatalf("qualified order: %v", err)
	}
}

func TestUpdate(t *testing.T) {
	_, r := setupUsers(t)
	ctx := context.Background()

	u := user{Name: "Ann", Email: ptr("ann@example.com"), Age: 30}
	if err := r.Insert(ctx, &u); err != nil {
		t.Fatal(err)
	}

	u.Name = "Anna"
	u.Age = 31
	u.Email = nil
	if err := r.Update(ctx, &u); err != nil {
		t.Fatalf("update: %v", err)
	}

	got, err := r.ByID(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "Anna" || got.Age != 31 || got.Email != nil {
		t.Fatalf("after update: %+v", got)
	}

	if err := r.Update(ctx, &user{Name: "no-id"}); err == nil {
		t.Fatal("zero PK must fail")
	}
}

func TestDelete(t *testing.T) {
	_, r := setupUsers(t)
	ctx := context.Background()
	users := seed(t, r, "Ann", "Bob")

	n, err := r.Delete(ctx, users[0].ID)
	if err != nil {
		t.Fatalf("delete: %v", err)
	}
	if n != 1 {
		t.Fatalf("deleted %d rows, want 1", n)
	}
	if _, err := r.ByID(ctx, users[0].ID); !errors.Is(err, db.ErrNoRows) {
		t.Fatalf("deleted row must be gone: %v", err)
	}

	n, err = r.Delete(ctx, int64(999))
	if err != nil {
		t.Fatalf("delete missing: %v", err)
	}
	if n != 0 {
		t.Fatalf("deleted %d rows for missing id, want 0", n)
	}

	if _, err := r.Delete(ctx, nil); err == nil {
		t.Fatal("nil PK must fail")
	}
}

func TestPageKeyset(t *testing.T) {
	_, r := setupUsers(t)
	ctx := context.Background()
	users := seed(t, r, "Ann", "Bob", "Cid", "Dan", "Eve")

	// страница 1
	p1, err := r.Page(ctx, repo.PageOpts{Limit: 2})
	if err != nil {
		t.Fatalf("page 1: %v", err)
	}
	if !equalIDs(p1.Items, []int64{users[0].ID, users[1].ID}) {
		t.Fatalf("page 1 items: %v", ids(p1.Items))
	}
	if p1.Limit != 2 || p1.Offset != 0 || !p1.HasMore {
		t.Fatalf("page 1 meta: limit=%d offset=%d hasMore=%v", p1.Limit, p1.Offset, p1.HasMore)
	}
	if p1.Next != users[1].ID {
		t.Fatalf("page 1 next: %v, want %v", p1.Next, users[1].ID)
	}

	// страница 2 — курсор с предыдущей страницы
	p2, err := r.Page(ctx, repo.PageOpts{Limit: 2, After: p1.Next})
	if err != nil {
		t.Fatalf("page 2: %v", err)
	}
	if !equalIDs(p2.Items, []int64{users[2].ID, users[3].ID}) {
		t.Fatalf("page 2 items: %v", ids(p2.Items))
	}
	if !p2.HasMore || p2.Next != users[3].ID {
		t.Fatalf("page 2 meta: hasMore=%v next=%v", p2.HasMore, p2.Next)
	}

	// страница 3 — последняя
	p3, err := r.Page(ctx, repo.PageOpts{Limit: 2, After: p2.Next})
	if err != nil {
		t.Fatalf("page 3: %v", err)
	}
	if !equalIDs(p3.Items, []int64{users[4].ID}) {
		t.Fatalf("page 3 items: %v", ids(p3.Items))
	}
	if p3.HasMore || p3.Next != nil {
		t.Fatalf("page 3 must be final: hasMore=%v next=%v", p3.HasMore, p3.Next)
	}
}

func TestPageDesc(t *testing.T) {
	_, r := setupUsers(t)
	ctx := context.Background()
	users := seed(t, r, "Ann", "Bob", "Cid", "Dan", "Eve")

	p1, err := r.Page(ctx, repo.PageOpts{Limit: 2, Desc: true})
	if err != nil {
		t.Fatalf("page 1: %v", err)
	}
	if !equalIDs(p1.Items, []int64{users[4].ID, users[3].ID}) {
		t.Fatalf("page 1 items: %v", ids(p1.Items))
	}
	if p1.Next != users[3].ID {
		t.Fatalf("page 1 next: %v, want %v", p1.Next, users[3].ID)
	}

	p2, err := r.Page(ctx, repo.PageOpts{Limit: 2, After: p1.Next, Desc: true})
	if err != nil {
		t.Fatalf("page 2: %v", err)
	}
	if !equalIDs(p2.Items, []int64{users[2].ID, users[1].ID}) {
		t.Fatalf("page 2 items: %v", ids(p2.Items))
	}

	p3, err := r.Page(ctx, repo.PageOpts{Limit: 2, After: p2.Next, Desc: true})
	if err != nil {
		t.Fatalf("page 3: %v", err)
	}
	if !equalIDs(p3.Items, []int64{users[0].ID}) {
		t.Fatalf("page 3 items: %v", ids(p3.Items))
	}
	if p3.HasMore || p3.Next != nil {
		t.Fatalf("page 3 must be final: hasMore=%v next=%v", p3.HasMore, p3.Next)
	}
}

func TestPageOffset(t *testing.T) {
	_, r := setupUsers(t)
	ctx := context.Background()
	users := seed(t, r, "Ann", "Bob", "Cid", "Dan", "Eve")

	// Первая страница общая с keyset-режимом: Next — PK последней записи.
	p1, err := r.Page(ctx, repo.PageOpts{Limit: 2})
	if err != nil {
		t.Fatalf("page 1: %v", err)
	}
	if !equalIDs(p1.Items, []int64{users[0].ID, users[1].ID}) || !p1.HasMore || p1.Next != users[1].ID {
		t.Fatalf("page 1: items=%v hasMore=%v next=%v", ids(p1.Items), p1.HasMore, p1.Next)
	}

	// Далее — offset-режим: Next = Offset+Limit.
	p2, err := r.Page(ctx, repo.PageOpts{Limit: 2, Offset: 2})
	if err != nil {
		t.Fatalf("page 2: %v", err)
	}
	if !equalIDs(p2.Items, []int64{users[2].ID, users[3].ID}) || !p2.HasMore || p2.Next != 4 {
		t.Fatalf("page 2: items=%v hasMore=%v next=%v", ids(p2.Items), p2.HasMore, p2.Next)
	}
	if p2.Offset != 2 {
		t.Fatalf("page 2 offset: %d", p2.Offset)
	}

	p3, err := r.Page(ctx, repo.PageOpts{Limit: 2, Offset: 4})
	if err != nil {
		t.Fatalf("page 3: %v", err)
	}
	if !equalIDs(p3.Items, []int64{users[4].ID}) || p3.HasMore || p3.Next != nil {
		t.Fatalf("page 3: items=%v hasMore=%v next=%v", ids(p3.Items), p3.HasMore, p3.Next)
	}
}

func TestPageEmptyAndDefaultLimit(t *testing.T) {
	_, r := setupUsers(t)
	ctx := context.Background()

	p, err := r.Page(ctx, repo.PageOpts{})
	if err != nil {
		t.Fatalf("page: %v", err)
	}
	if p.Items == nil || len(p.Items) != 0 {
		t.Fatalf("empty page items: %#v", p.Items)
	}
	if p.HasMore || p.Next != nil {
		t.Fatalf("empty page: hasMore=%v next=%v", p.HasMore, p.Next)
	}
	if p.Limit != repo.DefaultLimit {
		t.Fatalf("default limit: %d, want %d", p.Limit, repo.DefaultLimit)
	}
}

type account struct {
	AccountID int64  `db:"account_id"`
	Name      string `db:"name"`
}

type tagged struct {
	UID  int64  `db:"uid,pk"`
	Name string `db:"name"`
}

func TestCustomPK(t *testing.T) {
	d := openDB(t)
	ctx := context.Background()

	if _, err := d.Exec(ctx, `CREATE TABLE accounts (
		account_id INTEGER PRIMARY KEY AUTOINCREMENT,
		name TEXT NOT NULL
	)`); err != nil {
		t.Fatalf("create accounts: %v", err)
	}
	if _, err := d.Exec(ctx, `CREATE TABLE tagged (
		uid INTEGER PRIMARY KEY AUTOINCREMENT,
		name TEXT NOT NULL
	)`); err != nil {
		t.Fatalf("create tagged: %v", err)
	}

	// PK через WithPK.
	ar := repo.New[account](d, "accounts", repo.WithPK("account_id"))
	a := account{Name: "Ann"}
	if err := ar.Insert(ctx, &a); err != nil {
		t.Fatalf("insert account: %v", err)
	}
	if a.AccountID == 0 {
		t.Fatalf("custom PK must be filled: %+v", a)
	}
	got, err := ar.ByID(ctx, a.AccountID)
	if err != nil {
		t.Fatalf("account by id: %v", err)
	}
	if got.Name != "Ann" {
		t.Fatalf("account: %+v", got)
	}
	if n, err := ar.Delete(ctx, a.AccountID); err != nil || n != 1 {
		t.Fatalf("delete account: n=%d err=%v", n, err)
	}

	// PK через тег db:",pk".
	tr := repo.New[tagged](d, "tagged")
	tg := tagged{Name: "Bob"}
	if err := tr.Insert(ctx, &tg); err != nil {
		t.Fatalf("insert tagged: %v", err)
	}
	if tg.UID == 0 {
		t.Fatalf("tag PK must be filled: %+v", tg)
	}
	if _, err := tr.ByID(ctx, tg.UID); err != nil {
		t.Fatalf("tagged by id: %v", err)
	}
}

func TestWithColumns(t *testing.T) {
	d, full := setupUsers(t)
	ctx := context.Background()

	partial := repo.New[user](d, "users", repo.WithColumns("id", "name"))
	u := user{Name: "Cid", Email: ptr("cid@example.com"), Age: 42}
	if err := partial.Insert(ctx, &u); err != nil {
		t.Fatalf("partial insert: %v", err)
	}
	if u.ID == 0 {
		t.Fatalf("PK must be filled: %+v", u)
	}

	got, err := full.ByID(ctx, u.ID)
	if err != nil {
		t.Fatalf("full by id: %v", err)
	}
	if got.Name != "Cid" {
		t.Fatalf("name: %+v", got)
	}
	if got.Email != nil || got.Age != 0 {
		t.Fatalf("columns outside WithColumns must stay default: %+v", got)
	}

	u.Name = "Cid2"
	if err := partial.Update(ctx, &u); err != nil {
		t.Fatalf("partial update: %v", err)
	}
	got, err = full.ByID(ctx, u.ID)
	if err != nil {
		t.Fatalf("full by id after update: %v", err)
	}
	if got.Name != "Cid2" || got.Age != 0 {
		t.Fatalf("after partial update: %+v", got)
	}
}

type noKey struct {
	Name string `db:"name"`
}

func TestConfigErrors(t *testing.T) {
	d := openDB(t)
	ctx := context.Background()

	cases := []struct {
		name string
		err  error
		want string
	}{
		{
			name: "non-struct T",
			err:  repo.New[int](d, "t").Err(),
			want: "must be a struct",
		},
		{
			name: "nil db",
			err:  repo.New[user](nil, "users").Err(),
			want: "nil db",
		},
		{
			name: "empty table",
			err:  repo.New[user](d, "  ").Err(),
			want: "empty table name",
		},
		{
			name: "no primary key",
			err:  repo.New[noKey](d, "t").Err(),
			want: "primary key",
		},
		{
			name: "unknown WithColumns",
			err:  repo.New[user](d, "users", repo.WithColumns("nope")).Err(),
			want: "unknown column",
		},
		{
			name: "PK excluded by WithColumns",
			err:  repo.New[user](d, "users", repo.WithColumns("name")).Err(),
			want: "not included",
		},
		{
			name: "unknown WithPK",
			err:  repo.New[user](d, "users", repo.WithPK("nope")).Err(),
			want: "not found",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.err == nil {
				t.Fatalf("want error containing %q", tc.want)
			}
			if !strings.Contains(tc.err.Error(), tc.want) {
				t.Fatalf("error %q must contain %q", tc.err, tc.want)
			}
		})
	}

	// Ошибка конфигурации возвращается из каждого метода.
	bad := repo.New[int](d, "t")
	if _, err := bad.ByID(ctx, 1); err == nil {
		t.Fatal("ByID must return config error")
	}
	if _, err := bad.All(ctx); err == nil {
		t.Fatal("All must return config error")
	}
	if err := bad.Insert(ctx, nil); err == nil {
		t.Fatal("Insert must return config error")
	}
	if err := bad.Update(ctx, nil); err == nil {
		t.Fatal("Update must return config error")
	}
	if _, err := bad.Delete(ctx, 1); err == nil {
		t.Fatal("Delete must return config error")
	}
	if _, err := bad.Page(ctx, repo.PageOpts{}); err == nil {
		t.Fatal("Page must return config error")
	}
}
