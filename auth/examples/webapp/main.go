// Пример полного приложения: web + auth + health + CORS + rate limit + SSE +
// upload + OpenAPI + lifecycle.
//
// Запуск: go run ./examples/webapp из модуля auth.
// Конфиг ищется в config.json/config.yaml в рабочем каталоге.
package main

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/auth"
	"github.com/baibeicha/flecta/lifecycle"
	"github.com/baibeicha/flecta/web"
	"github.com/baibeicha/flecta/web/cors"
	"github.com/baibeicha/flecta/web/health"
	"github.com/baibeicha/flecta/web/metrics"
	"github.com/baibeicha/flecta/web/openapi"
	"github.com/baibeicha/flecta/web/ratelimit"
	"github.com/baibeicha/flecta/web/sse"
)

type Admin struct{}

type uploadIn struct {
	File *web.Upload `file:"file" validate:"required"`
}

func (Admin) Routes(r *web.Router) {
	r.GET("/admin", func(context.Context) (map[string]string, error) {
		return map[string]string{"ok": "true"}, nil
	}, web.HasRole("admin"))

	r.POST("/upload", func(_ context.Context, in *uploadIn) (map[string]any, error) {
		data, err := in.File.ReadAll()
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"name": in.File.Filename,
			"size": len(data),
			"type": in.File.ContentType,
		}, nil
	})

	r.GET("/stream", func(ctx context.Context) error {
		return sse.Stream(ctx, func(ctx context.Context, w *sse.Writer) error {
			for i := 0; i < 3; i++ {
				if err := w.SendJSON("tick", map[string]int{"i": i}); err != nil {
					return err
				}
				select {
				case <-ctx.Done():
					return nil
				case <-time.After(500 * time.Millisecond):
				}
			}
			return nil
		}, sse.WithHeartbeat(15*time.Second))
	})

	info := openapi.Info{
		Title:       "flecta example",
		Version:     "0.1.0",
		Description: "web + auth + health + cors + ratelimit + sse + upload",
	}
	r.GET("/openapi.json", openapi.Handler(r.Routes(), info, openapi.WithBearerAuth("JWT access token")))
	r.GET("/openapi.yaml", openapi.HandlerYAML(r.Routes(), info, openapi.WithBearerAuth("JWT access token")))
}

func main() {
	web.Enable()
	auth.Enable(auth.WithAuthenticator(authenticate))
	health.Enable()
	cors.Enable()
	ratelimit.Enable()
	metrics.Enable()

	app := flecta.New(flecta.Of(func() *Admin { return &Admin{} }))
	if err := lifecycle.Run(app,
		lifecycle.WithBuildTimeout(20*time.Second),
		lifecycle.WithStopTimeout(10*time.Second),
	); err != nil {
		slog.Error("application stopped with error", "err", err)
	}
}

func authenticate(_ context.Context, c auth.Credentials) (*auth.Principal, error) {
	if c.Username == "admin" && c.Password == "admin" {
		return auth.NewPrincipal("admin").WithRoles("admin"), nil
	}
	return nil, errors.New("invalid credentials")
}
