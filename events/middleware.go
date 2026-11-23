package events

import (
	"context"
	"fmt"
	"log/slog"
	"time"
)

// Recover превращает панику хендлера в ошибку.
func Recover() Middleware {
	return func(next Handler) Handler {
		return func(ctx context.Context, e Event) (err error) {
			defer func() {
				if r := recover(); r != nil {
					err = fmt.Errorf("events: panic in handler for %s: %v", e.Type, r)
				}
			}()
			return next(ctx, e)
		}
	}
}

// Log логирует событие и ошибку доставки.
func Log(l *slog.Logger) Middleware {
	if l == nil {
		l = slog.Default()
	}
	return func(next Handler) Handler {
		return func(ctx context.Context, e Event) error {
			start := time.Now()
			err := next(ctx, e)
			attrs := []any{
				"event", e.Type.String(),
				"id", e.ID.String(),
				"dur", time.Since(start),
			}
			if err != nil {
				attrs = append(attrs, "err", err)
				l.Error("event failed", attrs...)
			} else {
				l.Debug("event handled", attrs...)
			}
			return err
		}
	}
}

// Trace прокидывает идентификатор события в контекст.
func Trace() Middleware {
	return func(next Handler) Handler {
		return func(ctx context.Context, e Event) error {
			return next(context.WithValue(ctx, eventIDKey{}, e.ID), e)
		}
	}
}

type eventIDKey struct{}

// EventID достаёт идентификатор обрабатываемого события из контекста.
func EventID(ctx context.Context) (string, bool) {
	v, ok := ctx.Value(eventIDKey{}).(uuidStringer)
	if !ok {
		return "", false
	}
	return v.String(), true
}

type uuidStringer interface{ String() string }

// Timeout ограничивает время обработки одного события.
func Timeout(d time.Duration) Middleware {
	return func(next Handler) Handler {
		return func(ctx context.Context, e Event) error {
			tctx, cancel := context.WithTimeout(ctx, d)
			defer cancel()
			err := next(tctx, e)
			if err == nil && tctx.Err() != nil {
				return fmt.Errorf("events: handler for %s timed out after %s", e.Type, d)
			}
			return err
		}
	}
}
