package redis

import (
	"context"
	"errors"
	"fmt"

	"github.com/redis/go-redis/v9"
)

// invalidateChannelName — суффикс канала инвалидации: Prefix+invalidate.
const invalidateChannelName = "invalidate"

// invalidateChannel возвращает канал, в который Bump публикует теги.
func (c *Cache) invalidateChannel() string {
	return c.prefix + invalidateChannelName
}

// publishInvalidate публикует тег в канал инвалидации. Ошибка публикации
// означает, что соседние процессы не узнают об изменении версии сразу и
// увидят его только после истечения локального TTL версий.
func (c *Cache) publishInvalidate(ctx context.Context, tag string) error {
	if err := c.client.Publish(ctx, c.invalidateChannel(), tag).Err(); err != nil {
		return fmt.Errorf("cache/redis: publish invalidate %q: %w", tag, err)
	}
	return nil
}

// Watch подписывается на канал Prefix+"invalidate" и синхронно вызывает fn
// для каждого полученного тега. Метод блокируется до отмены ctx.
//
// Отмена ctx возвращает ctx.Err() — так же, как другие блокирующиеся операции
// flecta. Ошибка также возвращается, если c или fn равны nil, клиент вернул
// nil-подписку либо канал подписки закрылся, пока ctx ещё жив.
//
// fn выполняется в цикле получения сообщений: долгая обработка задерживает
// следующие уведомления (буфер канала go-redis ограничен), поэтому тяжёлую
// работу лучше передавать в отдельную горутину. Типичное использование —
// сброс локального кэша версий:
//
//	vc := cache.NewVersionCache(c, time.Second).(*cache.VersionCache)
//	go c.Watch(ctx, vc.Invalidate)
func (c *Cache) Watch(ctx context.Context, fn func(tag string)) error {
	if c == nil || c.client == nil {
		return errors.New("cache/redis: watch: nil client")
	}
	if fn == nil {
		return errors.New("cache/redis: watch: nil handler")
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	sub := c.client.Subscribe(ctx, c.invalidateChannel())
	if sub == nil {
		return errors.New("cache/redis: watch: nil subscription")
	}
	defer func() { _ = sub.Close() }()

	return watchMessages(ctx, sub.Channel(), fn)
}

// watchMessages вызывает fn для сообщений из ch, пока не закончится ctx или
// не закроется канал. Вынесено отдельно, чтобы проверять цикл без Redis.
func watchMessages(ctx context.Context, ch <-chan *redis.Message, fn func(tag string)) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case msg, ok := <-ch:
			if !ok {
				if err := ctx.Err(); err != nil {
					return err
				}
				return errors.New("cache/redis: watch: subscription closed")
			}
			if msg == nil {
				continue
			}
			fn(msg.Payload)
		}
	}
}
