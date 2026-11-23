// Микросервисное приложение на flecta: HTTP + gRPC + SQLite + outbox +
// события + метрики + OTel, собираемое одним графом компонентов.
//
// Что демонстрируется:
//
//   - web.Enable/health.Enable/metrics.Enable — HTTP-сервер с /orders,
//     /healthz, /readyz и /metrics; *Demo реализует web.Routable;
//   - grpc.Enable — gRPC-сервер со встроенными health (flecta.grpc.health)
//     и reflection, плюс *grpc.Manager для клиентских подключений;
//   - db.Enable + sqlite.Enable — пул SQLite (file:demo.db), generics-запросы
//     и транзакции;
//   - outbox — сообщение пишется в ту же транзакцию, что и заказ, а фоновая
//     публикация доставляет его в memory broker (at-least-once);
//   - broker/events.ToBroker — мост из локальной шины flecta/events
//     в memory broker: OrderCreated уходит подписчику сразу после коммита;
//   - otel.Enable — с пустым endpoint это штатный no-op: трейсинг не
//     требует коллектора, приложение собирается и работает как обычно;
//   - lifecycle.Runner — сборка с таймаутом, ожидание SIGINT/SIGTERM
//     и остановка с таймаутом.
//
// Запуск (из этого каталога, чтобы нашёлся config.json):
//
//	cd examples/microservices
//	go run .
//
// Проверка:
//
//	curl -s localhost:8080/healthz
//	curl -s -X POST localhost:8080/orders -H 'Content-Type: application/json' \
//	     -d '{"customer":"ann","item":"book","amount":42}'
//	curl -s localhost:8080/orders
//	curl -s localhost:8080/metrics | grep flecta_demo
package main

import (
	"context"
	"log/slog"
	"os"
	"time"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/broker"
	"github.com/baibeicha/flecta/db"
	"github.com/baibeicha/flecta/db/sqlite"
	"github.com/baibeicha/flecta/grpc"
	"github.com/baibeicha/flecta/lifecycle"
	"github.com/baibeicha/flecta/otel"
	"github.com/baibeicha/flecta/web"
	"github.com/baibeicha/flecta/web/health"
	"github.com/baibeicha/flecta/web/metrics"
)

func main() {
	enableModules()

	runner := lifecycle.New(
		flecta.New(components()...),
		lifecycle.WithBuildTimeout(30*time.Second),
		lifecycle.WithStopTimeout(10*time.Second),
	)
	if err := runner.Run(context.Background()); err != nil {
		slog.Error("microservices: application failed", "err", err)
		os.Exit(1)
	}
}

// enableModules включает модули flecta. Все функции идемпотентны и
// складывают компоненты в глобальный реестр, который читает flecta.New.
func enableModules() {
	web.Enable()
	health.Enable()
	metrics.Enable()
	grpc.Enable()
	sqlite.Enable()
	db.Enable()
	otel.Enable()
}

// components возвращает компоненты приложения: memory broker как брокер
// по умолчанию, закрытие пула БД и демонстрационный контроллер.
func components() []any {
	return []any{
		flecta.Config[DemoSection](),
		flecta.Value(broker.NewMemory()),
		flecta.Of(newDBCloser),
		flecta.Of(NewDemo),
	}
}

// dbCloser закрывает пул соединений при остановке приложения.
//
// flecta/db отдаёт *db.DB как компонент графа, но не реализует Shutdown-хук
// (у пула есть только Close), поэтому приложение регистрирует замыкающий
// компонент само. Он объявлен до Demo: DI вызывает Shutdown в обратном
// топологическом порядке, поэтому пул закроется последним — уже после того,
// как Demo остановит outbox.
type dbCloser struct {
	db *db.DB
}

func newDBCloser(d *db.DB) *dbCloser { return &dbCloser{db: d} }

// Shutdown реализует lifecycle-хук DI.
func (c *dbCloser) Shutdown(context.Context) error { return c.db.Close() }
