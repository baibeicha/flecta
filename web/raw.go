package web

import (
	"context"
	"errors"
	"net/http"
)

// Raw адаптирует обычный http.Handler к web-хендлеру.
//
// Ответ хендлер пишет сам через web.Response(ctx); диспетчер не добавляет
// к нему статус и тело.
func Raw(h http.Handler) any {
	return func(ctx context.Context) error {
		req := Request(ctx)
		w := Response(ctx)
		if req == nil || w == nil {
			return errors.New("web: raw handler requires request context")
		}
		h.ServeHTTP(w, req)
		return nil
	}
}
