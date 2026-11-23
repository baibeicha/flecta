package mongo_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/baibeicha/flecta/config"
	mongo "github.com/baibeicha/flecta/db/mongo"
)

// ─── unit-тесты (без сети) ───────────────────────────────────────────────

func TestEnableIdempotent(t *testing.T) {
	// Повторные вызовы не должны паниковать или регистрировать секцию дважды.
	mongo.Enable()
	mongo.Enable()
	mongo.Enable()
}

func TestNewNilConfig(t *testing.T) {
	_, err := mongo.New(t.Context(), nil)
	if err == nil {
		t.Fatal("nil config must fail")
	}
	if !strings.Contains(err.Error(), "nil config") {
		t.Fatalf("want nil config error, got %v", err)
	}
}

func TestNewValidation(t *testing.T) {
	tests := []struct {
		name string
		cfg  *mongo.Section
		want string
	}{
		{
			name: "missing uri",
			cfg:  &mongo.Section{Database: "flecta_test"},
			want: "uri is required",
		},
		{
			name: "blank uri",
			cfg:  &mongo.Section{URI: "   ", Database: "flecta_test"},
			want: "uri is required",
		},
		{
			name: "missing database",
			cfg:  &mongo.Section{URI: "mongodb://localhost:27017"},
			want: "database is required",
		},
		{
			name: "blank database",
			cfg:  &mongo.Section{URI: "mongodb://localhost:27017", Database: "  "},
			want: "database is required",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := mongo.New(t.Context(), tt.cfg)
			if err == nil {
				t.Fatal("invalid config must fail")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("want %q, got %v", tt.want, err)
			}
		})
	}
}

func TestNewInvalidURI(t *testing.T) {
	// Синтаксически неверный URI драйвер отвергает при разборе, без сети.
	// Короткий Timeout страхует от подвисания, если разбор всё-таки пройдёт.
	_, err := mongo.New(t.Context(), &mongo.Section{
		URI:      "definitely not a mongodb uri",
		Database: "flecta_test",
		Timeout:  200 * time.Millisecond,
	})
	if err == nil {
		t.Fatal("invalid URI must fail")
	}
	if !strings.HasPrefix(err.Error(), "mongo:") {
		t.Fatalf("error must be wrapped with mongo prefix, got %v", err)
	}
	t.Logf("expected failure: %v", err)
}

func TestNewRejectsInsecureURI(t *testing.T) {
	// Проверка URI выполняется до подключения: не-loopback mongodb:// без TLS
	// отвергается, сеть не трогается.
	_, err := mongo.New(t.Context(), &mongo.Section{
		URI:      "mongodb://db.example.com:27017",
		Database: "flecta_test",
	})
	if err == nil {
		t.Fatal("insecure URI must fail")
	}
	if !strings.Contains(err.Error(), "requires TLS") {
		t.Fatalf("error must explain the TLS requirement: %v", err)
	}
	if !strings.Contains(err.Error(), "allow_insecure") {
		t.Fatalf("error must mention allow_insecure: %v", err)
	}
	t.Logf("expected failure: %v", err)
}

func TestSectionDefaults(t *testing.T) {
	// default:"10s" применяет config.Loader: New получает уже заполненный
	// Timeout, даже если в файле/оверрайдах его нет.
	loader := config.New(
		config.Set("flecta.mongo.uri", "mongodb://localhost:27017"),
		config.Set("flecta.mongo.database", "flecta_defaults"),
	)
	if err := loader.Register(config.Section{
		Path: "flecta.mongo",
		Type: reflect.TypeFor[mongo.Section](),
	}); err != nil {
		t.Fatalf("register section: %v", err)
	}
	if err := loader.Load(t.Context()); err != nil {
		t.Fatalf("load config: %v", err)
	}
	v, ok := loader.Value(reflect.TypeFor[mongo.Section]())
	if !ok {
		t.Fatal("section is not loaded")
	}
	cfg, ok := v.(*mongo.Section)
	if !ok {
		t.Fatalf("section value is %T, want *mongo.Section", v)
	}
	if cfg.URI != "mongodb://localhost:27017" {
		t.Fatalf("uri = %q", cfg.URI)
	}
	if cfg.Database != "flecta_defaults" {
		t.Fatalf("database = %q", cfg.Database)
	}
	if cfg.Timeout != 10*time.Second {
		t.Fatalf("timeout = %v, want 10s", cfg.Timeout)
	}
	if cfg.MaxTime != mongo.DefaultMaxTime {
		t.Fatalf("max_time = %v, want %v", cfg.MaxTime, mongo.DefaultMaxTime)
	}
	if cfg.AllowInsecure {
		t.Fatal("allow_insecure must default to false")
	}
}

func TestErrNotFound(t *testing.T) {
	if mongo.ErrNotFound == nil {
		t.Fatal("ErrNotFound must be defined")
	}
	if got, want := mongo.ErrNotFound.Error(), "mongo: not found"; got != want {
		t.Fatalf("ErrNotFound = %q, want %q", got, want)
	}
	wrapped := fmt.Errorf("wrapped: %w", mongo.ErrNotFound)
	if !errors.Is(wrapped, mongo.ErrNotFound) {
		t.Fatal("ErrNotFound must work with errors.Is")
	}
}

func TestCloseNil(t *testing.T) {
	var db *mongo.DB
	if err := db.Close(t.Context()); err != nil {
		t.Fatalf("first close: %v", err)
	}
	if err := db.Close(t.Context()); err != nil {
		t.Fatalf("second close: %v", err)
	}
}

// ─── интеграционные тесты (FLECTA_TEST_MONGO_URI) ────────────────────────

const (
	uriEnv       = "FLECTA_TEST_MONGO_URI"
	testDatabase = "flecta_test"
)

type testDoc struct {
	ID   bson.ObjectID `bson:"_id,omitempty"`
	Name string        `bson:"name"`
	Qty  int           `bson:"qty"`
}

// openIntegration подключается к MongoDB из окружения или пропускает тест.
func openIntegration(t *testing.T) *mongo.DB {
	t.Helper()
	uri := os.Getenv(uriEnv)
	if uri == "" {
		t.Skipf("%s is not set: skipping MongoDB integration test", uriEnv)
	}
	db, err := mongo.New(t.Context(), &mongo.Section{
		URI:      uri,
		Database: testDatabase,
		Timeout:  10 * time.Second,
	})
	if err != nil {
		t.Fatalf("mongo.New: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := db.Close(ctx); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	return db
}

// collectionName — уникальное имя коллекции, производное от имени теста.
func collectionName(tb testing.TB) string {
	tb.Helper()
	var b strings.Builder
	for _, r := range strings.ToLower(tb.Name()) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	return "flecta_it_" + b.String() + "_" + bson.NewObjectID().Hex()
}

// newCollection создаёт типизированную коллекцию и регистрирует её удаление.
func newCollection[T any](t *testing.T, db *mongo.DB) *mongo.Collection[T] {
	t.Helper()
	name := collectionName(t)
	coll := db.Collection[T](name)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := db.Database().Collection(name).Drop(ctx); err != nil {
			// Коллекция могла не создаться (например, тест упал до вставки).
			t.Logf("drop collection %s: %v", name, err)
		}
	})
	return coll
}

func TestIntegrationHealthAndClose(t *testing.T) {
	db := openIntegration(t)
	ctx := t.Context()

	if db.Client() == nil {
		t.Fatal("Client() must be non-nil")
	}
	if db.Database() == nil {
		t.Fatal("Database() must be non-nil")
	}
	if got := db.Database().Name(); got != testDatabase {
		t.Fatalf("database name = %q, want %q", got, testDatabase)
	}
	if err := db.Health(ctx); err != nil {
		t.Fatalf("health: %v", err)
	}

	// Close идемпотентен: повторный вызов не ошибка и не паника.
	if err := db.Close(ctx); err != nil {
		t.Fatalf("first close: %v", err)
	}
	if err := db.Close(ctx); err != nil {
		t.Fatalf("second close: %v", err)
	}
}

func TestIntegrationCRUD(t *testing.T) {
	db := openIntegration(t)
	coll := newCollection[testDoc](t, db)
	ctx := t.Context()

	// Пустая вставка — no-op, nil-документ — ошибка.
	if err := coll.Insert(ctx); err != nil {
		t.Fatalf("empty insert: %v", err)
	}
	if err := coll.Insert(ctx, nil); err == nil {
		t.Fatal("nil document must fail")
	}

	ann := &testDoc{ID: bson.NewObjectID(), Name: "Ann", Qty: 1}
	bob := &testDoc{ID: bson.NewObjectID(), Name: "Bob", Qty: 2}
	if err := coll.Insert(ctx, ann, bob); err != nil {
		t.Fatalf("insert: %v", err)
	}

	// Find: nil-фильтр означает «все документы», сортировка по возрастанию.
	all, err := coll.Find(ctx, nil, mongo.Sort("name", false))
	if err != nil {
		t.Fatalf("find: %v", err)
	}
	if len(all) != 2 {
		t.Fatalf("find: %d docs, want 2", len(all))
	}
	if all[0].ID != ann.ID || all[0].Name != "Ann" || all[0].Qty != 1 {
		t.Fatalf("all[0] = %+v", all[0])
	}
	if all[1].ID != bob.ID || all[1].Name != "Bob" || all[1].Qty != 2 {
		t.Fatalf("all[1] = %+v", all[1])
	}

	// Sort desc + Limit.
	desc, err := coll.Find(ctx, bson.M{}, mongo.Sort("name", true), mongo.Limit(1))
	if err != nil {
		t.Fatalf("find sorted desc: %v", err)
	}
	if len(desc) != 1 || desc[0].Name != "Bob" {
		t.Fatalf("desc = %+v", desc)
	}

	// Skip + Limit по фильтру.
	page, err := coll.Find(ctx, bson.M{"qty": bson.M{"$gte": 1}},
		mongo.Sort("qty", false), mongo.Skip(1), mongo.Limit(1))
	if err != nil {
		t.Fatalf("find page: %v", err)
	}
	if len(page) != 1 || page[0].Name != "Bob" {
		t.Fatalf("page = %+v", page)
	}

	// FindOne по полю.
	one, err := coll.FindOne(ctx, bson.M{"name": "Bob"})
	if err != nil {
		t.Fatalf("find one: %v", err)
	}
	if one.ID != bob.ID || one.Qty != 2 {
		t.Fatalf("one = %+v", one)
	}

	// FindOne: mongo.ErrNoDocuments → ErrNotFound.
	_, err = coll.FindOne(ctx, bson.M{"_id": bson.NewObjectID()})
	if !errors.Is(err, mongo.ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}

	// Count.
	n, err := coll.Count(ctx, bson.M{})
	if err != nil {
		t.Fatalf("count all: %v", err)
	}
	if n != 2 {
		t.Fatalf("count all = %d, want 2", n)
	}
	n, err = coll.Count(ctx, bson.M{"qty": bson.M{"$gte": 2}})
	if err != nil {
		t.Fatalf("count filtered: %v", err)
	}
	if n != 1 {
		t.Fatalf("count filtered = %d, want 1", n)
	}

	// UpdateByID: изменяем документ и проверяем результат.
	n, err = coll.UpdateByID(ctx, ann.ID, bson.M{"$set": bson.M{"name": "Ann Updated", "qty": 10}})
	if err != nil {
		t.Fatalf("update by id: %v", err)
	}
	if n != 1 {
		t.Fatalf("update by id affected %d docs, want 1", n)
	}
	updated, err := coll.FindOne(ctx, bson.M{"_id": ann.ID})
	if err != nil {
		t.Fatalf("find updated: %v", err)
	}
	if updated.Name != "Ann Updated" || updated.Qty != 10 {
		t.Fatalf("updated = %+v", updated)
	}

	// UpdateByID несуществующего документа — 0 без ошибки.
	n, err = coll.UpdateByID(ctx, bson.NewObjectID(), bson.M{"$set": bson.M{"name": "Nobody"}})
	if err != nil {
		t.Fatalf("update missing: %v", err)
	}
	if n != 0 {
		t.Fatalf("update missing affected %d docs, want 0", n)
	}

	// DeleteByID: удаляем Bob, проверяем Count и ErrNotFound.
	n, err = coll.DeleteByID(ctx, bob.ID)
	if err != nil {
		t.Fatalf("delete by id: %v", err)
	}
	if n != 1 {
		t.Fatalf("delete by id affected %d docs, want 1", n)
	}
	n, err = coll.Count(ctx, bson.M{})
	if err != nil {
		t.Fatalf("count after delete: %v", err)
	}
	if n != 1 {
		t.Fatalf("count after delete = %d, want 1", n)
	}
	_, err = coll.FindOne(ctx, bson.M{"_id": bob.ID})
	if !errors.Is(err, mongo.ErrNotFound) {
		t.Fatalf("deleted doc: want ErrNotFound, got %v", err)
	}

	// Повторное удаление — 0 без ошибки.
	n, err = coll.DeleteByID(ctx, bob.ID)
	if err != nil {
		t.Fatalf("delete twice: %v", err)
	}
	if n != 0 {
		t.Fatalf("delete twice affected %d docs, want 0", n)
	}
}
