package lifecycle

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/baibeicha/flecta"
)

// Run собирает приложение, ждёт SIGINT/SIGTERM и останавливает его
// с таймаутами из опций раннера.
func Run(app *flecta.App, opts ...Option) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return New(app, opts...).Run(ctx)
}
