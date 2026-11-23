package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"sync/atomic"
	"time"

	jsonv2 "encoding/json/v2"

	"github.com/baibeicha/flecta/broker"
	brokerEvents "github.com/baibeicha/flecta/broker/events"
	"github.com/baibeicha/flecta/db"
	"github.com/baibeicha/flecta/events"
	"github.com/baibeicha/flecta/outbox"
	"github.com/baibeicha/flecta/web"
	"github.com/baibeicha/flecta/web/health"
	"github.com/baibeicha/flecta/web/metrics"
)

// Топики memory-брокера.
//
//	orders.created — надёжный поток: его наполняет outbox в той же
//	                 транзакции, что и строку orders (at-least-once);
//	orders.notify  — быстрый поток: локальная шина через broker/events.ToBroker.
const (
	topicOrderCreated = "orders.created"
	topicOrderNotify  = "orders.notify"
)

// metricOrdersCreated — прикладная метрика в реестре flecta/web/metrics.
const metricOrdersCreated = "flecta_demo_orders_created_total"

// DemoSection — секция конфига flecta.demo (имя выводится из типа:
// DemoSection → demo).
type DemoSection struct {
	OutboxTable    string        `json:"outbox_table" default:"orders_outbox"`
	OutboxBatch    int           `json:"outbox_batch" default:"100"`
	OutboxInterval time.Duration `json:"outbox_interval" default:"1s"`
	Workers        int           `json:"workers" default:"2"`
}

// Order — заказ в таблице orders.
type Order struct {
	ID        int64     `db:"id" json:"id"`
	Customer  string    `db:"customer" json:"customer"`
	Item      string    `db:"item" json:"item"`
	Amount    int64     `db:"amount" json:"amount"`
	CreatedAt time.Time `db:"created_at" json:"created_at"`
}

// OrderCreated — событие о создании заказа. Оно кодируется в JSON дважды:
// в outbox (гарантированная доставка) и в локальную шину (быстрая доставка
// через мост в брокер).
type OrderCreated struct {
	ID        int64     `json:"id"`
	Customer  string    `json:"customer"`
	Item      string    `json:"item"`
	Amount    int64     `json:"amount"`
	CreatedAt time.Time `json:"created_at"`
}

// createOrderIn — вход POST /orders: тело запроса привязывается тегом body
// и валидируется тегами validate вложенной структуры.
type createOrderIn struct {
	Body createOrderBody `body:""`
}

type createOrderBody struct {
	Customer string `json:"customer" validate:"required"`
	Item     string `json:"item" validate:"required"`
	Amount   int64  `json:"amount" validate:"min=1"`
}

// Demo — демонстрационный компонент приложения. Он владеет схемой БД,
// outbox'ом, подпиской брокера и мостом «шина → брокер», а также
// регистрирует HTTP-маршруты (web.Routable).
type Demo struct {
	db      *db.DB
	broker  *broker.Memory
	bus     *events.Bus
	cfg     *DemoSection
	log     *slog.Logger
	health  *health.Registry
	metrics *metrics.Registry

	outbox *outbox.Outbox

	subscription broker.Subscription
	cancelBridge func()
	cancelCtx    context.CancelFunc

	ready    atomic.Bool
	created  atomic.Int64
	notified atomic.Int64
}

// NewDemo собирает компонент из графа. Конструктор не трогает БД: миграции,
// подписки и запуск outbox'а выполняет Init, то есть фаза Start приложения.
func NewDemo(
	d *db.DB,
	b *broker.Memory,
	bus *events.Bus,
	cfg *DemoSection,
	log *slog.Logger,
	h *health.Registry,
	m *metrics.Registry,
) (*Demo, error) {
	if cfg == nil {
		cfg = &DemoSection{}
	}
	ob, err := outbox.New(d, b, &outbox.Section{
		Table:    cfg.OutboxTable,
		Batch:    cfg.OutboxBatch,
		Interval: cfg.OutboxInterval,
	}, log)
	if err != nil {
		return nil, err
	}
	return &Demo{
		db:      d,
		broker:  b,
		bus:     bus,
		cfg:     cfg,
		log:     log,
		health:  h,
		metrics: m,
		outbox:  ob,
	}, nil
}

// Init создаёт схему, мигрирует и запускает outbox, поднимает мост
// «локальная шина → memory broker» и подписку брокера.
func (d *Demo) Init(ctx context.Context) error {
	if err := d.migrate(ctx); err != nil {
		return err
	}
	if err := d.outbox.Migrate(ctx); err != nil {
		return err
	}

	// Контекст живёт до Shutdown: подписки не должны умирать вместе с
	// контекстом сборки.
	bridgeCtx, cancel := context.WithCancel(context.Background())

	cancelBridge, err := brokerEvents.ToBroker[OrderCreated](bridgeCtx, d.bus, d.broker, topicOrderNotify,
		brokerEvents.WithLogger(d.log))
	if err != nil {
		cancel()
		return err
	}

	sub, err := d.broker.Subscribe(bridgeCtx, topicOrderNotify, "demo", d.onOrderCreated,
		broker.Workers(d.cfg.Workers))
	if err != nil {
		cancelBridge()
		cancel()
		return err
	}

	d.cancelCtx = cancel
	d.cancelBridge = cancelBridge
	d.subscription = sub

	// /readyz проверяет БД через штатный реестр flecta/web/health.
	if d.health != nil {
		d.health.Add("db", d.db.Health)
	}

	if err := d.outbox.Start(); err != nil {
		return err
	}
	d.ready.Store(true)
	return nil
}

// Shutdown останавливает outbox, снимает подписки и закрывает мост.
func (d *Demo) Shutdown(context.Context) error {
	d.ready.Store(false)

	var errs []error
	if err := d.outbox.Stop(context.Background()); err != nil {
		errs = append(errs, err)
	}
	if d.subscription != nil {
		if err := d.subscription.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if d.cancelBridge != nil {
		d.cancelBridge()
	}
	if d.cancelCtx != nil {
		d.cancelCtx()
	}
	return errors.Join(errs...)
}

// Routes регистрирует HTTP-маршруты (web.Routable).
func (d *Demo) Routes(r *web.Router) {
	r.GET("/orders", d.listOrders)
	r.POST("/orders", d.createOrder)
}

// listOrders отдаёт заказы из SQLite.
func (d *Demo) listOrders(ctx context.Context) ([]Order, error) {
	if !d.ready.Load() {
		return nil, web.StatusError(http.StatusServiceUnavailable, "demo: not ready")
	}
	orders, err := d.db.Query[Order](ctx,
		`SELECT id, customer, item, amount, created_at FROM orders ORDER BY id`)
	if err != nil {
		return nil, err
	}
	if orders == nil {
		orders = []Order{}
	}
	return orders, nil
}

// createOrder в одной транзакции пишет заказ и сообщение outbox, после
// коммита публикует OrderCreated в локальную шину.
func (d *Demo) createOrder(ctx context.Context, in *createOrderIn) (web.ResponseBody, error) {
	if !d.ready.Load() {
		return web.ResponseBody{}, web.StatusError(http.StatusServiceUnavailable, "demo: not ready")
	}

	now := time.Now().UTC()
	var (
		order Order
		event OrderCreated
	)

	err := d.db.Tx(ctx, func(tx *db.Tx) error {
		res, err := tx.Exec(ctx,
			`INSERT INTO orders(customer, item, amount, created_at)
			 VALUES (:customer, :item, :amount, :created_at)`,
			db.Named{
				"customer":   in.Body.Customer,
				"item":       in.Body.Item,
				"amount":     in.Body.Amount,
				"created_at": now,
			})
		if err != nil {
			return err
		}
		id, err := res.LastInsertId()
		if err != nil {
			return err
		}

		order = Order{
			ID:        id,
			Customer:  in.Body.Customer,
			Item:      in.Body.Item,
			Amount:    in.Body.Amount,
			CreatedAt: now,
		}
		event = OrderCreated{
			ID:        id,
			Customer:  in.Body.Customer,
			Item:      in.Body.Item,
			Amount:    in.Body.Amount,
			CreatedAt: now,
		}

		body, err := jsonv2.Marshal(event)
		if err != nil {
			return err
		}
		// outbox.Add пишет в ту же транзакцию: заказ и событие фиксируются
		// вместе, поэтому событие не потеряется и не появится дважды.
		return d.outbox.Add(ctx, tx, broker.Message{
			Topic:     topicOrderCreated,
			Key:       strconv.FormatInt(id, 10),
			Headers:   map[string]string{"content-type": "application/json", "event": "OrderCreated"},
			Body:      body,
			Timestamp: now,
		})
	})
	if err != nil {
		return web.ResponseBody{}, err
	}

	d.created.Add(1)
	if d.metrics != nil {
		d.metrics.Inc(metricOrdersCreated, "Orders created by the demo HTTP API.", nil)
	}

	// Быстрый путь: событие в локальную шину, оттуда мост кладёт его
	// в memory broker. Ошибка публикации не отменяет заказ — надёжный
	// путь уже зафиксирован в outbox.
	if err := d.bus.Publish(ctx, event); err != nil {
		d.log.Warn("demo: publish OrderCreated to bus", "err", err)
	}

	return web.JSON(http.StatusCreated, order), nil
}

// onOrderCreated — подписчик memory-брокера: пишет лог и увеличивает счётчик.
func (d *Demo) onOrderCreated(_ context.Context, m broker.Message) error {
	var event OrderCreated
	if err := jsonv2.Unmarshal(m.Body, &event); err != nil {
		return err
	}
	d.notified.Add(1)
	d.log.Info("demo: OrderCreated through broker",
		"topic", m.Topic, "order_id", event.ID, "customer", event.Customer, "item", event.Item)
	return nil
}

// migrate создаёт таблицу заказов.
func (d *Demo) migrate(ctx context.Context) error {
	const ddl = `CREATE TABLE IF NOT EXISTS orders (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		customer TEXT NOT NULL,
		item TEXT NOT NULL,
		amount INTEGER NOT NULL,
		created_at TIMESTAMP NOT NULL
	)`
	_, err := d.db.Exec(ctx, ddl)
	return err
}

// Created возвращает число заказов, принятых HTTP API.
func (d *Demo) Created() int64 { return d.created.Load() }

// Notified возвращает число событий, доставленных из локальной шины
// в memory broker через мост.
func (d *Demo) Notified() int64 { return d.notified.Load() }
