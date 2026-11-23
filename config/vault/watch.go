package vault

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"time"
)

// Watch опрашивает секрет path с периодом WatchInterval и вызывает fn при
// каждом изменении.
//
// Первое значение доставляется сразу после успешного запроса, дальше fn
// вызывается только когда набор полей изменился (сравнение — reflect.DeepEqual
// по значениям). В fn уходит поверхностная копия карты: изменения, сделанные
// callback'ом, не влияют на следующие сравнения, но вложенные объекты общие.
//
// Watch блокируется до отмены ctx: при отмене возвращается ctx.Err() (обычно
// context.Canceled), при сбое запроса — ошибка запроса. Сбой завершает Watch —
// повторный запуск остаётся за вызывающим: молча глотать ошибку нельзя, иначе
// наблюдатель навсегда останется со старым секретом. Пустой path означает
// Section.Path.
func (c *Client) Watch(ctx context.Context, path string, fn func(map[string]any)) error {
	if c == nil {
		return errors.New("vault: nil client")
	}
	if fn == nil {
		return errors.New("vault: watch: nil callback")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if c.closed.Load() {
		return fmt.Errorf("vault: watch: %w", ErrClosed)
	}
	secretPath, err := c.secretPath(path)
	if err != nil {
		return err
	}

	vals, err := c.get(ctx, secretPath)
	if err != nil {
		return err
	}
	fn(cloneSecret(vals))
	last := vals

	ticker := time.NewTicker(c.watchInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			vals, err := c.get(ctx, secretPath)
			if err != nil {
				return err
			}
			if reflect.DeepEqual(vals, last) {
				continue
			}
			last = vals
			fn(cloneSecret(vals))
		}
	}
}

// cloneSecret делает поверхностную копию карты полей.
func cloneSecret(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
