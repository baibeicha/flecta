package cache

import (
	"context"
	"math/rand/v2"
	"time"
)

const (
	// lockWaitMin и lockWaitMax ограничивают паузу ожидающего читателя.
	// Разброс (jitter) не даёт всем ожидающим проснуться одновременно.
	lockWaitMin = 10 * time.Millisecond
	lockWaitMax = 20 * time.Millisecond
)

// Locker — распределённая блокировка для защиты от cache stampede между
// процессами.
//
// Acquire пытается взять блокировку key на ttl и возвращает:
//   - release — функцию освобождения; она безопасна для вызова, даже если
//     срок аренды уже истёк (чужая блокировка при этом не снимается — это
//     забота реализации);
//   - ok — false, если блокировка занята другим владельцем;
//   - err — ошибка хранилища блокировок.
//
// Реализация должна освобождать блокировку после истечения ttl сама: процесс,
// упавший между Acquire и release, не должен держать её вечно.
type Locker interface {
	Acquire(ctx context.Context, key string, ttl time.Duration) (release func(), ok bool, err error)
}

// LockedGetOrLoad возвращает значение из кэша или загружает его под
// распределённой блокировкой.
//
// Если значение уже в кэше, оно возвращается без обращения к locker.
// При промахе вызывается Acquire:
//   - блокировка взята — кэш проверяется повторно (пока шли переговоры,
//     значение мог записать другой процесс), затем вызывается load, результат
//     пишется в кэш и блокировка освобождается;
//   - блокировка занята — читатель каждые 10–20 мс перепроверяет кэш, пока
//     не увидит значение или не закончится ctx. После этого выполняется
//     fail-open: load вызывается без блокировки, чтобы недоступность
//     блокировки не превращалась в отказ чтения;
//   - Acquire вернул ошибку — сразу fail-open load.
//
// ttl — TTL и записи в кэше, и аренды блокировки. Для Redis-локера
// неположительный ttl означает TTL по умолчанию.
//
// Ожидание ограничено только ctx: с context.Background() читатель будет
// ждать, пока владелец запишет значение, поэтому вызывающей стороне стоит
// передавать контекст с дедлайном.
//
// В отличие от GetOrLoad, блокировка работает между процессами; в рамках
// одного процесса load дополнительно дедуплицируется singleflight внутри
// GetOrLoad. Если ctx уже отменён к моменту fail-open load, load получит
// именно этот ctx — вызывающая сторона должна понимать, что загрузка может
// сразу завершиться с context.Canceled.
func LockedGetOrLoad[T any](ctx context.Context, c Cache, locker Locker, key string, ttl time.Duration, load func(context.Context) (T, error)) (T, error) {
	if v, ok, err := GetJSON[T](ctx, c, key); err == nil && ok {
		return v, nil
	}

	// Без локера поведение вырождается в обычный GetOrLoad.
	if locker == nil {
		return GetOrLoad(ctx, c, key, ttl, load)
	}

	release, ok, err := locker.Acquire(ctx, key, ttl)
	if err != nil {
		// fail-open: ошибка хранилища блокировок не должна ломать чтение.
		return GetOrLoad(ctx, c, key, ttl, load)
	}
	if !ok {
		// Пока мы собирались взять блокировку, владелец мог успеть записать
		// значение, — проверяем кэш до начала ожидания.
		if v, ok, err := GetJSON[T](ctx, c, key); err == nil && ok {
			return v, nil
		}
		if v, ok := waitForLockedValue[T](ctx, c, key); ok {
			return v, nil
		}
		// ctx закончился, а значения так и нет: грузим сами (fail-open).
		return GetOrLoad(ctx, c, key, ttl, load)
	}
	if release != nil {
		defer release()
	}

	// Двойная проверка: пока мы брали блокировку, значение мог записать
	// процесс, отпустивший её раньше.
	if v, ok, err := GetJSON[T](ctx, c, key); err == nil && ok {
		return v, nil
	}
	return GetOrLoad(ctx, c, key, ttl, load)
}

// waitForLockedValue перечитывает кэш с паузами 10–20 мс, пока не появится
// значение или не закончится ctx. ok=false означает, что ctx завершился.
func waitForLockedValue[T any](ctx context.Context, c Cache, key string) (T, bool) {
	timer := time.NewTimer(lockWait())
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			var zero T
			return zero, false
		case <-timer.C:
			if v, ok, err := GetJSON[T](ctx, c, key); err == nil && ok {
				return v, true
			}
			timer.Reset(lockWait())
		}
	}
}

// lockWait возвращает случайную паузу из [lockWaitMin, lockWaitMax).
func lockWait() time.Duration {
	return lockWaitMin + rand.N(lockWaitMax-lockWaitMin)
}
