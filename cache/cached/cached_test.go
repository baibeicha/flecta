package cached_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/baibeicha/flecta/cache"
	"github.com/baibeicha/flecta/cache/cached"
	"github.com/baibeicha/flecta/config"
	"github.com/baibeicha/flecta/db"
	"github.com/baibeicha/flecta/db/qb/repo"
	"github.com/baibeicha/flecta/db/sqlite"
)

// *repo.Repo[T] удовлетворяет интерфейсу cached.Repo[T] без адаптеров.
var _ cached.Repo[user] = (*repo.Repo[user])(nil)

// ─── тестовые типы ────────────────────────────────────────────────────────

type user struct {
	ID   int64  `db:"id"`
	Name string `db:"name"`
}

type item struct {
	ID   int64  `db:"id"`
	Name string `db:"name"`
}

const createItems = `CREATE TABLE items (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	name TEXT NOT NULL
)`

const selectItems = `SELECT id, name FROM items ORDER BY id`

const selectAfter = `SELECT id, name FROM items WHERE id > ? ORDER BY id`

// ─── fake Repo ────────────────────────────────────────────────────────────

// fakeRepo — Repo[user] в памяти со счётчиками вызовов и инъекцией ошибок.
type fakeRepo struct {
	mu     sync.Mutex
	rows   map[int64]user
	nextID int64

	byIDCalls   int
	insertCalls int
	updateCalls int
	deleteCalls int

	errByID   error
	errInsert error
	errUpdate error
	errDelete error
}

func newFakeRepo(users ...user) *fakeRepo {
	f := &fakeRepo{rows: make(map[int64]user, len(users))}
	for _, u := range users {
		f.rows[u.ID] = u
		if u.ID > f.nextID {
			f.nextID = u.ID
		}
	}
	return f
}

func (f *fakeRepo) ByID(_ context.Context, id any) (user, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.byIDCalls++
	if f.errByID != nil {
		return user{}, f.errByID
	}
	u, ok := f.rows[idInt(id)]
	if !ok {
		return user{}, db.ErrNoRows
	}
	return u, nil
}

func (f *fakeRepo) Insert(_ context.Context, v *user) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.insertCalls++
	if f.errInsert != nil {
		return f.errInsert
	}
	f.nextID++
	v.ID = f.nextID
	f.rows[v.ID] = *v
	return nil
}

func (f *fakeRepo) Update(_ context.Context, v *user) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.updateCalls++
	if f.errUpdate != nil {
		return f.errUpdate
	}
	if _, ok := f.rows[v.ID]; !ok {
		return db.ErrNoRows
	}
	f.rows[v.ID] = *v
	return nil
}

func (f *fakeRepo) Delete(_ context.Context, id any) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleteCalls++
	if f.errDelete != nil {
		return 0, f.errDelete
	}
	key := idInt(id)
	if _, ok := f.rows[key]; !ok {
		return 0, nil
	}
	delete(f.rows, key)
	return 1, nil
}

// calls возвращает счётчики вызовов.
func (f *fakeRepo) calls() (byID, insert, update, delete_ int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.byIDCalls, f.insertCalls, f.updateCalls, f.deleteCalls
}

// setRow меняет строку в обход декоратора (имитация внешней записи в БД).
func (f *fakeRepo) setRow(u user) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rows[u.ID] = u
}

func idInt(id any) int64 {
	switch v := id.(type) {
	case int:
		return int64(v)
	case int32:
		return int64(v)
	case int64:
		return v
	default:
		return -1
	}
}

// ─── fake Cache ───────────────────────────────────────────────────────────

// fakeCache — минимальная in-memory реализация cache.Cache.
type fakeCache struct {
	mu   sync.Mutex
	data map[string][]byte
	ttls map[string]time.Duration
	vers map[string]uint64

	bumps int

	versionErr error
	bumpErr    error
}

func newFakeCache() *fakeCache {
	return &fakeCache{
		data: map[string][]byte{},
		ttls: map[string]time.Duration{},
		vers: map[string]uint64{},
	}
}

func (f *fakeCache) Get(_ context.Context, key string) ([]byte, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.data[key]
	if !ok {
		return nil, false, nil
	}
	return slices.Clone(v), true, nil
}

func (f *fakeCache) Set(_ context.Context, key string, val []byte, ttl time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.data[key] = slices.Clone(val)
	f.ttls[key] = ttl
	return nil
}

func (f *fakeCache) Delete(_ context.Context, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.data, key)
	delete(f.ttls, key)
	return nil
}

func (f *fakeCache) Version(_ context.Context, tag string) (uint64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.versionErr != nil {
		return 0, f.versionErr
	}
	return f.vers[tag], nil
}

func (f *fakeCache) Bump(_ context.Context, tags ...string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bumps++
	if f.bumpErr != nil {
		return f.bumpErr
	}
	for _, tag := range tags {
		f.vers[tag]++
	}
	return nil
}

func (f *fakeCache) keys() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.data))
	for k := range f.data {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func (f *fakeCache) ttlOf(key string) (time.Duration, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ttl, ok := f.ttls[key]
	return ttl, ok
}

func (f *fakeCache) version(tag string) uint64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.vers[tag]
}

func (f *fakeCache) bumpCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.bumps
}

// ─── Repository ───────────────────────────────────────────────────────────

func TestByIDCaches(t *testing.T) {
	ctx := context.Background()
	fr := newFakeRepo(user{ID: 1, Name: "ann"})
	fc := newFakeCache()
	r := cached.New[user](fr, fc, "users", time.Minute)

	u, err := r.ByID(ctx, 1)
	if err != nil || u.Name != "ann" {
		t.Fatalf("first by id: %+v, %v", u, err)
	}

	u, err = r.ByID(ctx, 1)
	if err != nil || u.Name != "ann" {
		t.Fatalf("second by id: %+v, %v", u, err)
	}
	if byID, _, _, _ := fr.calls(); byID != 1 {
		t.Fatalf("repo.ByID calls = %d, want 1 (hit expected)", byID)
	}
	if keys := fc.keys(); !slices.Equal(keys, []string{"users:v0:by_id:1"}) {
		t.Fatalf("cache keys = %v", keys)
	}

	// промах (ErrNoRows) не кэшируется — каждый вызов идёт в репозиторий
	for i := 0; i < 2; i++ {
		if _, err := r.ByID(ctx, 42); !errors.Is(err, db.ErrNoRows) {
			t.Fatalf("missing row: err = %v, want ErrNoRows", err)
		}
	}
	if byID, _, _, _ := fr.calls(); byID != 3 {
		t.Fatalf("repo.ByID calls = %d, want 3 (misses are not cached)", byID)
	}
	if got := len(fc.keys()); got != 1 {
		t.Fatalf("cache entries = %d, want 1", got)
	}
}

func TestUpdateInvalidatesCache(t *testing.T) {
	ctx := context.Background()
	fr := newFakeRepo(user{ID: 1, Name: "ann"})
	fc := newFakeCache()
	r := cached.New[user](fr, fc, "users", time.Minute)

	if _, err := r.ByID(ctx, 1); err != nil {
		t.Fatalf("by id: %v", err)
	}

	// запись мимо декоратора (без Bump) не видна
	fr.setRow(user{ID: 1, Name: "bob"})
	u, err := r.ByID(ctx, 1)
	if err != nil || u.Name != "ann" {
		t.Fatalf("cached read: %+v, %v (want ann)", u, err)
	}

	if err := r.Update(ctx, &user{ID: 1, Name: "cid"}); err != nil {
		t.Fatalf("update: %v", err)
	}
	if fc.version("users") != 1 {
		t.Fatalf("version = %d, want 1", fc.version("users"))
	}

	u, err = r.ByID(ctx, 1)
	if err != nil || u.Name != "cid" {
		t.Fatalf("after update: %+v, %v (want cid)", u, err)
	}
	if byID, _, _, _ := fr.calls(); byID != 2 {
		t.Fatalf("repo.ByID calls = %d, want 2", byID)
	}
	if keys := fc.keys(); !slices.Equal(keys, []string{"users:v0:by_id:1", "users:v1:by_id:1"}) {
		t.Fatalf("cache keys = %v", keys)
	}
}

func TestDeleteInvalidatesCache(t *testing.T) {
	ctx := context.Background()
	fr := newFakeRepo(user{ID: 1, Name: "ann"})
	fc := newFakeCache()
	r := cached.New[user](fr, fc, "users", time.Minute)

	if _, err := r.ByID(ctx, 1); err != nil {
		t.Fatalf("by id: %v", err)
	}
	n, err := r.Delete(ctx, 1)
	if err != nil || n != 1 {
		t.Fatalf("delete: n=%d err=%v", n, err)
	}
	if fc.version("users") != 1 {
		t.Fatalf("version = %d, want 1", fc.version("users"))
	}
	if _, err := r.ByID(ctx, 1); !errors.Is(err, db.ErrNoRows) {
		t.Fatalf("after delete: err = %v, want ErrNoRows", err)
	}
	if byID, _, _, _ := fr.calls(); byID != 2 {
		t.Fatalf("repo.ByID calls = %d, want 2", byID)
	}

	// успешный Delete без удалённых строк тоже инвалидирует
	n, err = r.Delete(ctx, 1)
	if err != nil || n != 0 {
		t.Fatalf("delete missing: n=%d err=%v", n, err)
	}
	if fc.version("users") != 2 {
		t.Fatalf("version = %d, want 2", fc.version("users"))
	}
}

func TestInsertInvalidatesCache(t *testing.T) {
	ctx := context.Background()
	fr := newFakeRepo(user{ID: 1, Name: "ann"})
	fc := newFakeCache()
	r := cached.New[user](fr, fc, "users", time.Minute)

	if _, err := r.ByID(ctx, 1); err != nil {
		t.Fatalf("by id: %v", err)
	}
	bob := user{Name: "bob"}
	if err := r.Insert(ctx, &bob); err != nil {
		t.Fatalf("insert: %v", err)
	}
	if bob.ID == 0 {
		t.Fatalf("insert must fill PK: %+v", bob)
	}
	if fc.version("users") != 1 {
		t.Fatalf("version = %d, want 1", fc.version("users"))
	}

	if _, err := r.ByID(ctx, 1); err != nil {
		t.Fatalf("by id after insert: %v", err)
	}
	if byID, insert, _, _ := fr.calls(); byID != 2 || insert != 1 {
		t.Fatalf("calls: byID=%d insert=%d, want 2/1", byID, insert)
	}
}

func TestWriteErrorsDoNotBump(t *testing.T) {
	ctx := context.Background()
	boom := errors.New("boom")
	fr := newFakeRepo(user{ID: 1, Name: "ann"})
	fr.errInsert = boom
	fr.errUpdate = boom
	fr.errDelete = boom
	fc := newFakeCache()
	r := cached.New[user](fr, fc, "users", time.Minute)

	if err := r.Insert(ctx, &user{Name: "bob"}); !errors.Is(err, boom) {
		t.Fatalf("insert err = %v, want boom", err)
	}
	if err := r.Update(ctx, &user{ID: 1, Name: "bob"}); !errors.Is(err, boom) {
		t.Fatalf("update err = %v, want boom", err)
	}
	if _, err := r.Delete(ctx, 1); !errors.Is(err, boom) {
		t.Fatalf("delete err = %v, want boom", err)
	}
	if fc.bumpCount() != 0 {
		t.Fatalf("bumps = %d, want 0 (write failed)", fc.bumpCount())
	}
	if fc.version("users") != 0 {
		t.Fatalf("version = %d, want 0", fc.version("users"))
	}
}

func TestBumpFailureDoesNotMaskWrite(t *testing.T) {
	ctx := context.Background()
	fr := newFakeRepo(user{ID: 1, Name: "ann"})
	fc := newFakeCache()
	fc.bumpErr = errors.New("cache is down")
	r := cached.New[user](fr, fc, "users", time.Minute)

	if err := r.Insert(ctx, &user{Name: "bob"}); err != nil {
		t.Fatalf("insert must succeed despite bump failure: %v", err)
	}
	if err := r.Update(ctx, &user{ID: 1, Name: "ann2"}); err != nil {
		t.Fatalf("update must succeed despite bump failure: %v", err)
	}
	n, err := r.Delete(ctx, 1)
	if err != nil || n != 1 {
		t.Fatalf("delete must succeed despite bump failure: n=%d err=%v", n, err)
	}
	if fc.bumpCount() != 3 {
		t.Fatalf("bump attempts = %d, want 3", fc.bumpCount())
	}
}

func TestReadFailsOpenWhenCacheIsDown(t *testing.T) {
	ctx := context.Background()
	fr := newFakeRepo(user{ID: 1, Name: "ann"})
	fc := newFakeCache()
	fc.versionErr = errors.New("cache is down")
	r := cached.New[user](fr, fc, "users", time.Minute)

	for i := 0; i < 2; i++ {
		u, err := r.ByID(ctx, 1)
		if err != nil || u.Name != "ann" {
			t.Fatalf("read %d: %+v, %v", i, u, err)
		}
	}
	if byID, _, _, _ := fr.calls(); byID != 2 {
		t.Fatalf("repo.ByID calls = %d, want 2 (cache bypassed)", byID)
	}
	if keys := fc.keys(); len(keys) != 0 {
		t.Fatalf("cache must stay empty, got %v", keys)
	}
}

func TestNilCachePassthrough(t *testing.T) {
	ctx := context.Background()
	fr := newFakeRepo(user{ID: 1, Name: "ann"})
	r := cached.New[user](fr, nil, "users", 0)

	for i := 0; i < 2; i++ {
		u, err := r.ByID(ctx, 1)
		if err != nil || u.Name != "ann" {
			t.Fatalf("read %d: %+v, %v", i, u, err)
		}
	}
	if byID, _, _, _ := fr.calls(); byID != 2 {
		t.Fatalf("repo.ByID calls = %d, want 2 (no cache)", byID)
	}
	if err := r.Insert(ctx, &user{Name: "bob"}); err != nil {
		t.Fatalf("insert: %v", err)
	}
}

func TestNilRepo(t *testing.T) {
	ctx := context.Background()
	r := cached.New[user](nil, newFakeCache(), "users", time.Minute)

	if _, err := r.ByID(ctx, 1); !errors.Is(err, cached.ErrNilRepo) {
		t.Fatalf("by id err = %v, want ErrNilRepo", err)
	}
	if err := r.Insert(ctx, &user{}); !errors.Is(err, cached.ErrNilRepo) {
		t.Fatalf("insert err = %v, want ErrNilRepo", err)
	}
	if err := r.Update(ctx, &user{}); !errors.Is(err, cached.ErrNilRepo) {
		t.Fatalf("update err = %v, want ErrNilRepo", err)
	}
	if _, err := r.Delete(ctx, 1); !errors.Is(err, cached.ErrNilRepo) {
		t.Fatalf("delete err = %v, want ErrNilRepo", err)
	}
}

func TestRepositoryTTLDefaults(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name string
		ttl  time.Duration
		want time.Duration
	}{
		{"zero", 0, cache.DefaultTTL},
		{"negative", -time.Second, cache.DefaultTTL},
		{"explicit", 90 * time.Second, 90 * time.Second},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fr := newFakeRepo(user{ID: 1, Name: "ann"})
			fc := newFakeCache()
			r := cached.New[user](fr, fc, "users", tc.ttl)
			if _, err := r.ByID(ctx, 1); err != nil {
				t.Fatalf("by id: %v", err)
			}
			keys := fc.keys()
			if len(keys) != 1 {
				t.Fatalf("cache keys = %v", keys)
			}
			got, ok := fc.ttlOf(keys[0])
			if !ok || got != tc.want {
				t.Fatalf("ttl = %v (found=%v), want %v", got, ok, tc.want)
			}
		})
	}
}

// TestRepositoryWithRealRepo прогоняет декоратор поверх настоящего
// flecta/db/qb/repo и SQLite.
func TestRepositoryWithRealRepo(t *testing.T) {
	ctx := context.Background()
	d := openDB(t)
	mustExec(t, d, `CREATE TABLE users (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		name TEXT NOT NULL
	)`)

	fc := newFakeCache()
	r := cached.New[user](repo.New[user](d, "users"), fc, "users", time.Minute)

	ann := user{Name: "ann"}
	if err := r.Insert(ctx, &ann); err != nil {
		t.Fatalf("insert: %v", err)
	}
	if ann.ID == 0 {
		t.Fatalf("insert must fill PK: %+v", ann)
	}

	got, err := r.ByID(ctx, ann.ID)
	if err != nil || got.Name != "ann" {
		t.Fatalf("by id: %+v, %v", got, err)
	}
	if _, err := r.ByID(ctx, ann.ID); err != nil {
		t.Fatalf("second by id: %v", err)
	}

	// Update через декоратор бампает версию: следующее чтение — свежее.
	ann.Name = "ann2"
	if err := r.Update(ctx, &ann); err != nil {
		t.Fatalf("update: %v", err)
	}
	got, err = r.ByID(ctx, ann.ID)
	if err != nil || got.Name != "ann2" {
		t.Fatalf("after update: %+v, %v", got, err)
	}

	if n, err := r.Delete(ctx, ann.ID); err != nil || n != 1 {
		t.Fatalf("delete: n=%d err=%v", n, err)
	}
	if _, err := r.ByID(ctx, ann.ID); !errors.Is(err, db.ErrNoRows) {
		t.Fatalf("after delete: err = %v, want ErrNoRows", err)
	}
}

// ─── Query ────────────────────────────────────────────────────────────────

func TestQueryCachesWithSQLite(t *testing.T) {
	ctx := context.Background()
	d := openDB(t)
	mustExec(t, d, createItems)
	mustExec(t, d, `INSERT INTO items (name) VALUES ('ann'), ('bob')`)

	counter := &queryCounter{}
	db.RegisterObserver(counter)

	c := newFakeCache()
	got, err := cached.Query[item](ctx, c, d, []string{"items"}, time.Minute, selectItems)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if len(got) != 2 || got[0].Name != "ann" || got[1].Name != "bob" {
		t.Fatalf("rows = %+v", got)
	}
	if n := counter.count(selectItems); n != 1 {
		t.Fatalf("sql queries = %d, want 1", n)
	}

	// второй вызов — из кэша, SQL не выполняется
	if _, err := cached.Query[item](ctx, c, d, []string{"items"}, time.Minute, selectItems); err != nil {
		t.Fatalf("second query: %v", err)
	}
	if n := counter.count(selectItems); n != 1 {
		t.Fatalf("sql queries after cache hit = %d, want 1", n)
	}

	// изменение в обход кэша не видно: версия тега не менялась
	mustExec(t, d, `UPDATE items SET name = 'changed' WHERE id = 1`)
	got, err = cached.Query[item](ctx, c, d, []string{"items"}, time.Minute, selectItems)
	if err != nil {
		t.Fatalf("stale query: %v", err)
	}
	if got[0].Name != "ann" {
		t.Fatalf("cached row = %q, want stale %q", got[0].Name, "ann")
	}

	// bump инвалидирует — видно новое значение
	if err := c.Bump(ctx, "items"); err != nil {
		t.Fatalf("bump: %v", err)
	}
	got, err = cached.Query[item](ctx, c, d, []string{"items"}, time.Minute, selectItems)
	if err != nil {
		t.Fatalf("query after bump: %v", err)
	}
	if got[0].Name != "changed" {
		t.Fatalf("row after bump = %q, want %q", got[0].Name, "changed")
	}
	if n := counter.count(selectItems); n != 2 {
		t.Fatalf("sql queries = %d, want 2 (one per version)", n)
	}
}

func TestQueryArgsArePartOfKey(t *testing.T) {
	ctx := context.Background()
	d := openDB(t)
	mustExec(t, d, createItems)
	mustExec(t, d, `INSERT INTO items (name) VALUES ('ann'), ('bob')`)

	counter := &queryCounter{}
	db.RegisterObserver(counter)
	c := newFakeCache()

	got, err := cached.Query[item](ctx, c, d, []string{"items"}, time.Minute, selectAfter, int64(1))
	if err != nil || len(got) != 1 || got[0].Name != "bob" {
		t.Fatalf("query id > 1: %+v, %v", got, err)
	}
	if _, err := cached.Query[item](ctx, c, d, []string{"items"}, time.Minute, selectAfter, int64(1)); err != nil {
		t.Fatalf("second query: %v", err)
	}
	if n := counter.count(selectAfter); n != 1 {
		t.Fatalf("sql queries = %d, want 1", n)
	}

	got, err = cached.Query[item](ctx, c, d, []string{"items"}, time.Minute, selectAfter, int64(0))
	if err != nil || len(got) != 2 {
		t.Fatalf("query id > 0: %+v, %v", got, err)
	}
	if n := counter.count(selectAfter); n != 2 {
		t.Fatalf("sql queries = %d, want 2 (args differ)", n)
	}
	if keys := c.keys(); len(keys) != 2 {
		t.Fatalf("cache keys = %v, want 2 entries", keys)
	}
}

func TestQueryEmptyResultCached(t *testing.T) {
	ctx := context.Background()
	d := openDB(t)
	mustExec(t, d, createItems)
	c := newFakeCache()

	got, err := cached.Query[item](ctx, c, d, []string{"items"}, time.Minute, selectItems)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if got == nil || len(got) != 0 {
		t.Fatalf("empty result = %#v, want non-nil empty slice", got)
	}

	// строка появилась в обход кэша, но пустой результат уже закэширован
	mustExec(t, d, `INSERT INTO items (name) VALUES ('ann')`)
	got, err = cached.Query[item](ctx, c, d, []string{"items"}, time.Minute, selectItems)
	if err != nil {
		t.Fatalf("second query: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("cached empty result leaked %d rows", len(got))
	}

	if err := c.Bump(ctx, "items"); err != nil {
		t.Fatalf("bump: %v", err)
	}
	got, err = cached.Query[item](ctx, c, d, []string{"items"}, time.Minute, selectItems)
	if err != nil || len(got) != 1 {
		t.Fatalf("after bump: %+v, %v", got, err)
	}
}

func TestQueryKeyFormatAndTTL(t *testing.T) {
	ctx := context.Background()
	d := openDB(t)
	mustExec(t, d, createItems)
	c := newFakeCache()

	if _, err := cached.Query[item](ctx, c, d, []string{"items"}, 0, selectItems); err != nil {
		t.Fatalf("query: %v", err)
	}

	wantKey := "items:v0:" + cache.HashKey("items", selectItems)
	keys := c.keys()
	if !slices.Equal(keys, []string{wantKey}) {
		t.Fatalf("cache keys = %v, want [%s]", keys, wantKey)
	}
	if ttl, ok := c.ttlOf(wantKey); !ok || ttl != cache.DefaultTTL {
		t.Fatalf("ttl = %v (found=%v), want %v", ttl, ok, cache.DefaultTTL)
	}

	// bump меняет версию в ключе, старый ключ остаётся до TTL
	if err := c.Bump(ctx, "items"); err != nil {
		t.Fatalf("bump: %v", err)
	}
	if _, err := cached.Query[item](ctx, c, d, []string{"items"}, 0, selectItems); err != nil {
		t.Fatalf("query after bump: %v", err)
	}
	wantV1 := "items:v1:" + cache.HashKey("items", selectItems)
	if keys := c.keys(); !slices.Equal(keys, []string{wantKey, wantV1}) {
		t.Fatalf("cache keys = %v, want [%s %s]", keys, wantKey, wantV1)
	}

	// явный TTL доходит до Cache.Set
	if _, err := cached.Query[item](ctx, c, d, []string{"items"}, 2*time.Minute, selectAfter, int64(0)); err != nil {
		t.Fatalf("query with args: %v", err)
	}
	argKey := "items:v1:" + cache.HashKey("items", selectAfter, int64(0))
	if ttl, ok := c.ttlOf(argKey); !ok || ttl != 2*time.Minute {
		t.Fatalf("ttl = %v (found=%v), want 2m", ttl, ok)
	}
}

func TestQueryMultiTagVersions(t *testing.T) {
	ctx := context.Background()
	d := openDB(t)
	mustExec(t, d, createItems)
	c := newFakeCache()

	tags := []string{"items", "catalog"}
	if _, err := cached.Query[item](ctx, c, d, tags, time.Minute, selectItems); err != nil {
		t.Fatalf("query: %v", err)
	}
	want0 := "items:v0:catalog:v0:" + cache.HashKey(strings.Join(tags, ","), selectItems)
	if keys := c.keys(); !slices.Equal(keys, []string{want0}) {
		t.Fatalf("cache keys = %v, want [%s]", keys, want0)
	}

	// Bump любого тега из набора инвалидирует запрос
	if err := c.Bump(ctx, "catalog"); err != nil {
		t.Fatalf("bump: %v", err)
	}
	if _, err := cached.Query[item](ctx, c, d, tags, time.Minute, selectItems); err != nil {
		t.Fatalf("query after bump: %v", err)
	}
	want1 := "items:v0:catalog:v1:" + cache.HashKey(strings.Join(tags, ","), selectItems)
	if keys := c.keys(); !slices.Equal(keys, []string{want0, want1}) {
		t.Fatalf("cache keys = %v, want [%s %s]", keys, want0, want1)
	}
}

func TestQueryNilDB(t *testing.T) {
	_, err := cached.Query[item](context.Background(), newFakeCache(), nil, []string{"items"}, time.Minute, selectItems)
	if !errors.Is(err, cached.ErrNilDB) {
		t.Fatalf("err = %v, want ErrNilDB", err)
	}
}

func TestQueryNilCachePassthrough(t *testing.T) {
	ctx := context.Background()
	d := openDB(t)
	mustExec(t, d, createItems)
	mustExec(t, d, `INSERT INTO items (name) VALUES ('ann')`)

	counter := &queryCounter{}
	db.RegisterObserver(counter)

	for i := 0; i < 2; i++ {
		got, err := cached.Query[item](ctx, nil, d, []string{"items"}, time.Minute, selectItems)
		if err != nil || len(got) != 1 {
			t.Fatalf("query %d: %+v, %v", i, got, err)
		}
	}
	if n := counter.count(selectItems); n != 2 {
		t.Fatalf("sql queries = %d, want 2 (no cache)", n)
	}
}

// ─── SQLite и счётчик SQL-запросов ────────────────────────────────────────

// queryCounter считает события db.Observer (op=query) по подстроке SQL.
type queryCounter struct {
	mu      sync.Mutex
	queries []string
}

func (c *queryCounter) Observe(_ context.Context, ev db.Event) {
	if ev.Op != "query" {
		return
	}
	c.mu.Lock()
	c.queries = append(c.queries, ev.Query)
	c.mu.Unlock()
}

func (c *queryCounter) count(substr string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, q := range c.queries {
		if strings.Contains(q, substr) {
			n++
		}
	}
	return n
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
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		tb.Fatalf("open sqlite: %v", err)
	}
	tb.Cleanup(func() { _ = d.Close() })
	return d
}

func mustExec(tb testing.TB, d *db.DB, query string) {
	tb.Helper()
	if _, err := d.Exec(context.Background(), query); err != nil {
		tb.Fatalf("exec %q: %v", query, err)
	}
}
