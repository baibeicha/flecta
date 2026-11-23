// Package cached — кэширующий декоратор репозитория flecta/db/qb/repo и
// кэширование произвольных SELECT-запросов поверх flecta/cache.
//
// Инвалидация версионная: таблица (для Repository) и переданные теги (для
// Query) — это теги cache.Cache. Любая запись через декоратор вызывает
// cache.Bump, поэтому все ключи таблицы/тегов перестают читаться разом;
// поштучно удалять ключи не нужно.
//
//	users := cached.New[User](repo.New[User](d, "users"), c, "users", time.Minute)
//	u, err := users.ByID(ctx, 1)
//
//	items, err := cached.Query[Item](ctx, c, d, []string{"items"}, time.Minute,
//		"SELECT id, name FROM items WHERE id > ? ORDER BY id", 10)
//
// Кэш работает best-effort и не становится источником ошибок чтения:
//   - если VersionedKey вычислить не удалось (кэш недоступен), запрос
//     выполняется напрямую в обход кэша (fail-open);
//   - ошибка Bump после успешной записи игнорируется: запись уже
//     зафиксирована в БД, откатывать её из-за кэша нельзя. В этом случае
//     старые ключи остаются валидными до истечения TTL — свежесть данных
//     деградирует, но запись не теряется;
//   - ошибки загрузки из БД не кэшируются (GetOrLoad пишет только успех).
//
// TTL <= 0 означает cache.DefaultTTL.
package cached

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/baibeicha/flecta/cache"
	"github.com/baibeicha/flecta/db"
)

// Repo — минимальный интерфейс репозитория, который кэширует Repository.
// Ему удовлетворяет *repo.Repo[T] из flecta/db/qb/repo.
type Repo[T any] interface {
	// ByID возвращает запись по первичному ключу (db.ErrNoRows, если нет).
	ByID(ctx context.Context, id any) (T, error)
	// Insert вставляет запись и записывает сгенерированный PK обратно в v.
	Insert(ctx context.Context, v *T) error
	// Update перезаписывает запись по первичному ключу.
	Update(ctx context.Context, v *T) error
	// Delete удаляет запись по первичному ключу и возвращает число строк.
	Delete(ctx context.Context, id any) (int64, error)
}

var (
	// ErrNilRepo — Repository создан без репозитория.
	ErrNilRepo = errors.New("cached: nil repository")
	// ErrNilDB — Query вызван без соединения с БД.
	ErrNilDB = errors.New("cached: nil db")
)

// Repository — кэширующий декоратор репозитория одной таблицы.
//
// Чтения кэшируются по ключу "<table>:v<N>:by_id:<id>", записи инвалидируют
// кэш через Bump(table). Нулевое значение непригодно: используйте New.
type Repository[T any] struct {
	repo  Repo[T]
	cache cache.Cache
	table string
	ttl   time.Duration
}

// New оборачивает repo кэшем c. table — имя таблицы и одновременно тег
// версии для инвалидации (cache.Bump). TTL <= 0 заменяется на
// cache.DefaultTTL.
//
// Если c == nil, декоратор работает как прозрачный passthrough (без
// кэширования и без инвалидации). Если repo == nil, методы возвращают
// ErrNilRepo.
func New[T any](repo Repo[T], c cache.Cache, table string, ttl time.Duration) *Repository[T] {
	if ttl <= 0 {
		ttl = cache.DefaultTTL
	}
	return &Repository[T]{
		repo:  repo,
		cache: c,
		table: table,
		ttl:   ttl,
	}
}

// ByID возвращает запись по первичному ключу.
//
// Первое чтение идёт в репозиторий, результат кэшируется; повторное — из
// кэша. Ошибки репозитория (включая db.ErrNoRows) не кэшируются.
func (r *Repository[T]) ByID(ctx context.Context, id any) (T, error) {
	var zero T
	if r == nil || r.repo == nil {
		return zero, ErrNilRepo
	}
	if r.cache == nil {
		return r.repo.ByID(ctx, id)
	}

	key, err := cache.VersionedKey(ctx, r.cache, []string{r.table}, fmt.Sprintf("by_id:%v", id))
	if err != nil {
		// fail-open: недоступность кэша не должна ломать чтение
		return r.repo.ByID(ctx, id)
	}
	return cache.GetOrLoad[T](ctx, r.cache, key, r.ttl, func(ctx context.Context) (T, error) {
		return r.repo.ByID(ctx, id)
	})
}

// Insert вставляет v через репозиторий и инвалидирует кэш таблицы.
//
// Ошибка инвалидации не возвращается и не откатывает вставку: запись уже
// выполнена, а кэш — best-effort (см. пакетную документацию).
func (r *Repository[T]) Insert(ctx context.Context, v *T) error {
	if r == nil || r.repo == nil {
		return ErrNilRepo
	}
	if err := r.repo.Insert(ctx, v); err != nil {
		return err
	}
	r.bump(ctx)
	return nil
}

// Update перезаписывает v через репозиторий и инвалидирует кэш таблицы.
//
// Ошибка инвалидации не возвращается и не откатывает обновление: запись уже
// выполнена, а кэш — best-effort (см. пакетную документацию).
func (r *Repository[T]) Update(ctx context.Context, v *T) error {
	if r == nil || r.repo == nil {
		return ErrNilRepo
	}
	if err := r.repo.Update(ctx, v); err != nil {
		return err
	}
	r.bump(ctx)
	return nil
}

// Delete удаляет запись по первичному ключу и инвалидирует кэш таблицы.
//
// Bump выполняется после любой успешной операции, в том числе когда удалено
// 0 строк: лишняя инвалидация безопаснее пропущенной. Ошибка инвалидации не
// возвращается (best-effort).
func (r *Repository[T]) Delete(ctx context.Context, id any) (int64, error) {
	if r == nil || r.repo == nil {
		return 0, ErrNilRepo
	}
	n, err := r.repo.Delete(ctx, id)
	if err != nil {
		return n, err
	}
	r.bump(ctx)
	return n, nil
}

// bump инвалидирует ключи таблицы. Best-effort: ошибка Bump не возвращается,
// потому что запись в БД уже успешна и откатывать её нельзя.
func (r *Repository[T]) bump(ctx context.Context) {
	if r.cache == nil {
		return
	}
	_ = r.cache.Bump(ctx, r.table)
}

// Query выполняет SELECT через d.Query[T] и кэширует результат.
//
// Ключ: VersionedKey(tags, HashKey(strings.Join(tags, ","), query, args...)).
// VersionedKey добавляет версии тегов, поэтому Bump любого из tags
// инвалидирует закэшированный результат. Аргументы сериализуются HashKey в
// JSON, поэтому должны быть стабильно представимы в JSON (map сортируются,
// но, например, func или канал приведут к fallback-формату %v).
//
// TTL <= 0 означает cache.DefaultTTL. Пустой результат кэшируется наравне с
// непустым и возвращается как непустой (non-nil) срез []T{}. Если c == nil,
// запрос выполняется напрямую, без кэширования.
func Query[T any](ctx context.Context, c cache.Cache, d *db.DB, tags []string, ttl time.Duration, query string, args ...any) ([]T, error) {
	if d == nil {
		return nil, ErrNilDB
	}
	if ttl <= 0 {
		ttl = cache.DefaultTTL
	}

	load := func(ctx context.Context) ([]T, error) {
		items, err := d.Query[T](ctx, query, args...)
		if err != nil {
			return nil, err
		}
		if items == nil {
			items = []T{}
		}
		return items, nil
	}

	if c == nil {
		return load(ctx)
	}

	key := cache.HashKey(strings.Join(tags, ","), query, args...)
	versioned, err := cache.VersionedKey(ctx, c, tags, key)
	if err != nil {
		// fail-open: недоступность кэша не должна ломать чтение
		return load(ctx)
	}

	items, err := cache.GetOrLoad[[]T](ctx, c, versioned, ttl, load)
	if err != nil {
		return nil, err
	}
	if items == nil {
		items = []T{}
	}
	return items, nil
}
