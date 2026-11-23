package auth

import (
	"context"
	"errors"
	"net/http"
	"net/url"

	"github.com/baibeicha/flecta/web"
)

// Verify проверяет Bearer-токен вне HTTP-обработчика (gRPC, брокеры,
// фоновые задачи) в рамках текущего scope запроса.
func Verify(ctx context.Context, token string) (*Principal, error) {
	if token == "" {
		return nil, errors.New("auth: empty token")
	}
	sc := web.Scope(ctx)
	if sc == nil {
		return nil, errors.New("auth: request scope is not available")
	}
	h, err := sc.Resolve[*handler]()
	if err != nil || h == nil {
		return nil, errors.New("auth: auth subsystem is not initialized")
	}

	req := &http.Request{Header: http.Header{}, URL: &url.URL{Path: "/"}}
	req.Header.Set("Authorization", "Bearer "+token)

	az, err := h.authorize(ctx, req)
	if err != nil {
		return nil, err
	}
	if az == nil || az.p == nil {
		return nil, errors.New("auth: anonymous")
	}
	return az.p, nil
}
