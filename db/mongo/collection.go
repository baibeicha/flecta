package mongo

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	mongoDriver "go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// ErrNotFound — документ не найден. FindOne возвращает его вместо
// mongo.ErrNoDocuments, поэтому проверять надо через errors.Is.
var ErrNotFound = errors.New("mongo: not found")

// FindOption настраивает Find.
type FindOption func(*findOptions)

// findOptions — накопленные опции Find.
type findOptions struct {
	limit    int64
	limitSet bool
	skip     int64
	skipSet  bool
	sort     bson.D
}

// Limit ограничивает число возвращаемых документов. n = 0 снимает
// ограничение; отрицательное значение, как и в mongo-driver, означает
// выдачу одним батчем.
func Limit(n int) FindOption {
	return func(o *findOptions) {
		o.limit = int64(n)
		o.limitSet = true
	}
}

// Skip пропускает первые n документов.
func Skip(n int) FindOption {
	return func(o *findOptions) {
		o.skip = int64(n)
		o.skipSet = true
	}
}

// Sort задаёт сортировку по полю. Несколько Sort образуют составной ключ
// в порядке вызова.
func Sort(field string, desc bool) FindOption {
	return func(o *findOptions) {
		if field == "" {
			return
		}
		direction := int32(1)
		if desc {
			direction = -1
		}
		o.sort = append(o.sort, bson.E{Key: field, Value: direction})
	}
}

// Collection — типизированная коллекция MongoDB. Фильтры и update-документы
// проходят проверку sanitizeFilter (запрет $where/$function/$expr/...) и
// передаются драйверу; типизирован только результат. Операции Find, FindOne,
// UpdateByID, DeleteByID и Count ограничены по времени MaxTime (по умолчанию
// 30s), если у контекста нет своего дедлайна.
type Collection[T any] struct {
	coll    *mongoDriver.Collection
	name    string
	maxTime time.Duration
}

// withMaxTime ограничивает операцию MaxTime, если у контекста нет дедлайна.
// Драйвер mongo-driver v2 сам превращает дедлайн контекста в maxTimeMS.
func (c *Collection[T]) withMaxTime(ctx context.Context) (context.Context, context.CancelFunc) {
	limit := maxTimeOrDefault(c.maxTime)
	if limit <= 0 {
		return ctx, func() {}
	}
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, limit)
}

func (c *Collection[T]) findOptions(opts []FindOption) *options.FindOptionsBuilder {
	o := findOptions{}
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	find := options.Find()
	if o.limitSet {
		find.SetLimit(o.limit)
	}
	if o.skipSet {
		find.SetSkip(o.skip)
	}
	if len(o.sort) > 0 {
		find.SetSort(o.sort)
	}
	return find
}

// Insert вставляет документы. Пустой список — no-op. nil-документ — ошибка.
func (c *Collection[T]) Insert(ctx context.Context, docs ...*T) error {
	if len(docs) == 0 {
		return nil
	}
	values := make([]any, 0, len(docs))
	for i, doc := range docs {
		if doc == nil {
			return fmt.Errorf("mongo: %s: insert: document %d is nil", c.name, i)
		}
		values = append(values, doc)
	}
	if _, err := c.coll.InsertMany(ctx, values); err != nil {
		return fmt.Errorf("mongo: %s: insert: %w", c.name, err)
	}
	return nil
}

// Find возвращает документы, удовлетворяющие фильтру. nil-фильтр означает
// «все документы». Небезопасные операторы отвергаются с ErrUnsafeFilter.
func (c *Collection[T]) Find(ctx context.Context, filter any, opts ...FindOption) ([]T, error) {
	if err := sanitizeFilter(filter); err != nil {
		return nil, fmt.Errorf("mongo: %s: find: %w", c.name, err)
	}
	ctx, cancel := c.withMaxTime(ctx)
	defer cancel()

	cursor, err := c.coll.Find(ctx, emptyFilter(filter), c.findOptions(opts))
	if err != nil {
		return nil, fmt.Errorf("mongo: %s: find: %w", c.name, err)
	}

	var out []T
	if err := cursor.All(ctx, &out); err != nil {
		return nil, fmt.Errorf("mongo: %s: find: %w", c.name, err)
	}
	return out, nil
}

// FindOne возвращает первый документ, удовлетворяющий фильтру. Если документ
// не найден, возвращается ErrNotFound.
func (c *Collection[T]) FindOne(ctx context.Context, filter any) (T, error) {
	var out T
	if err := sanitizeFilter(filter); err != nil {
		return out, fmt.Errorf("mongo: %s: find one: %w", c.name, err)
	}
	ctx, cancel := c.withMaxTime(ctx)
	defer cancel()

	err := c.coll.FindOne(ctx, emptyFilter(filter)).Decode(&out)
	switch {
	case err == nil:
		return out, nil
	case errors.Is(err, mongoDriver.ErrNoDocuments):
		return out, ErrNotFound
	default:
		return out, fmt.Errorf("mongo: %s: find one: %w", c.name, err)
	}
}

// UpdateByID обновляет документ по _id и возвращает число изменённых
// документов (ModifiedCount). Если документ не найден, возвращается 0 без
// ошибки.
func (c *Collection[T]) UpdateByID(ctx context.Context, id any, update any) (int64, error) {
	if id == nil {
		return 0, fmt.Errorf("mongo: %s: update by id: id is nil", c.name)
	}
	if err := sanitizeID(id); err != nil {
		return 0, fmt.Errorf("mongo: %s: update by id: %w", c.name, err)
	}
	if err := sanitizeFilter(update); err != nil {
		return 0, fmt.Errorf("mongo: %s: update by id: %w", c.name, err)
	}
	ctx, cancel := c.withMaxTime(ctx)
	defer cancel()

	res, err := c.coll.UpdateByID(ctx, id, update)
	if err != nil {
		return 0, fmt.Errorf("mongo: %s: update by id: %w", c.name, err)
	}
	return res.ModifiedCount, nil
}

// DeleteByID удаляет документ по _id и возвращает число удалённых документов.
// Если документ не найден, возвращается 0 без ошибки.
func (c *Collection[T]) DeleteByID(ctx context.Context, id any) (int64, error) {
	if id == nil {
		return 0, fmt.Errorf("mongo: %s: delete by id: id is nil", c.name)
	}
	filter := bson.M{"_id": id}
	if err := sanitizeID(id); err != nil {
		return 0, fmt.Errorf("mongo: %s: delete by id: %w", c.name, err)
	}
	ctx, cancel := c.withMaxTime(ctx)
	defer cancel()

	res, err := c.coll.DeleteOne(ctx, filter)
	if err != nil {
		return 0, fmt.Errorf("mongo: %s: delete by id: %w", c.name, err)
	}
	return res.DeletedCount, nil
}

// Count возвращает число документов, удовлетворяющих фильтру.
func (c *Collection[T]) Count(ctx context.Context, filter any) (int64, error) {
	if err := sanitizeFilter(filter); err != nil {
		return 0, fmt.Errorf("mongo: %s: count: %w", c.name, err)
	}
	ctx, cancel := c.withMaxTime(ctx)
	defer cancel()

	n, err := c.coll.CountDocuments(ctx, emptyFilter(filter))
	if err != nil {
		return 0, fmt.Errorf("mongo: %s: count: %w", c.name, err)
	}
	return n, nil
}

// emptyFilter превращает nil в пустой фильтр: mongo-driver v2 отвергает
// nil-документ (ErrNilDocument), а для выборки «все документы» это удобный и
// ожидаемый вариант.
func emptyFilter(filter any) any {
	if filter == nil {
		return bson.M{}
	}
	return filter
}
