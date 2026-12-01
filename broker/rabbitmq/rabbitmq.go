// Package rabbitmq — RabbitMQ-драйвер брокера flecta.
//
// Драйвер реализует broker.Broker поверх github.com/rabbitmq/amqp091-go:
//
//	b, err := rabbitmq.New(&rabbitmq.Section{URL: "amqps://user:password@rabbit:5671/"})
//	if err != nil {
//		return err
//	}
//	defer b.Close(context.Background())
//
//	if err := b.Publish(ctx, broker.Message{Topic: "orders.created", Body: body}); err != nil {
//		return err
//	}
//
//	sub, err := b.Subscribe(ctx, "orders.created", "billing", handler,
//		broker.MaxRetries(5), broker.RetryDelay(2*time.Second))
//	if err != nil {
//		return err
//	}
//	defer sub.Close()
//
// Топология:
//
//   - exchange <exchange> (durable, тип ExchangeType) — точка публикации,
//     routing key = тема сообщения;
//   - DLX <exchange>.dlx (direct, durable) — alternate-exchange основного
//     exchange и точка публикации DLQ: сообщения, которым не нашлось очереди
//     на основном exchange, попадают в него, и в него же драйвер публикует
//     DLQ-сообщение с routing key = DLQ-топик;
//   - очередь подписки <QueuePrefix><topic>.<group> (durable), binding к
//     основному exchange и к DLX по topic — поэтому DLQ-топик читается
//     обычной подпиской, а экземпляры одной группы делят очередь
//     (competing consumers), разные группы получают копию;
//   - DLQ-очередь <QueuePrefix><topic><DLQSuffix> (durable), привязанная к
//     DLX по DLQ-топику (оседают провалы) и по исходному топику (ловушка для
//     alternate-exchange).
//
// Повторы и DLQ — на стороне приложения, как в broker.Memory: ошибка
// обработчика публикует копию сообщения с заголовком flecta-attempt+1 через
// RetryDelay (time.AfterFunc) в тот же топик и подтверждает исходное
// сообщение; после MaxRetries попыток сообщение уходит в DLQ-топик
// (DLQTopic из опций или <topic><DLQSuffix>) с заголовками
// flecta-original-topic, flecta-error-code и flecta-error (тип ошибки, без
// текста; текст пишется в лог). Nack(requeue) — только если не удалась
// публикация: возвращённое в очередь сообщение не теряется.
//
// Для топиков, которые сами оканчиваются на DLQSuffix, DLQ не создаётся:
// иначе ошибка обработчика DLQ порождала бы <topic>.dlq.dlq и так далее.
// Провал обработчика DLQ-топика пишется в лог как инцидент, сообщение
// подтверждается (возврат в очередь зациклил бы его).
//
// DLQ публикуется в direct-DLX, а не в основной exchange: у fanout и headers
// routing key не участвует в маршрутизации, и DLQ-сообщение разошлось бы по
// всем очередям — включая те, чей обработчик его только что отверг.
//
// Драйвер не переподключается: при обрыве соединения подписки прекращают
// работу, а Close освобождает ресурсы. Отложенные повторы при Close
// отбрасываются — исходные сообщения к этому моменту уже подтверждены.
//
// Тип exchange берётся из ExchangeType. Для topic и direct routing key
// разводит топики; fanout и headers routing key игнорируют, поэтому
// разделение подписок в этих режимах задаётся самой топологией.
//
// Для DI вызовите Enable — он регистрирует секцию flecta.rabbitmq и
// компонент *Broker:
//
//	rabbitmq.Enable()
//	app := flecta.New()
//	if err := app.Build(ctx); err != nil { ... }
//	b, err := di.Resolve[*rabbitmq.Broker](app.Container())
//
// Enable идемпотентен: повторные вызовы ничего не регистрируют заново.
package rabbitmq

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	neturl "net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/broker"
	"github.com/baibeicha/flecta/config"

	amqp "github.com/rabbitmq/amqp091-go"
)

// Значения по умолчанию; совпадают с тегами default секции.
const (
	// DefaultExchange — exchange по умолчанию.
	DefaultExchange = "flecta"
	// DefaultExchangeType — тип exchange по умолчанию.
	DefaultExchangeType = "topic"
	// DefaultQueuePrefix — префикс имён очередей по умолчанию.
	DefaultQueuePrefix = "flecta."
	// DefaultDLQSuffix — суффикс DLQ-топика и DLQ-очереди по умолчанию.
	DefaultDLQSuffix = ".dlq"
	// DefaultRetries — число повторов до DLQ по умолчанию.
	DefaultRetries = 3
	// DefaultRetryDelay — пауза перед повтором по умолчанию.
	DefaultRetryDelay = time.Second
	// DefaultPrefetch — QoS prefetch подписки по умолчанию.
	DefaultPrefetch = 16

	// dlxInfix — часть имени dead-letter exchange: <exchange>.dlx.
	dlxInfix = ".dlx"
	// dialTimeout — таймаут установки соединения.
	dialTimeout = 10 * time.Second
	// publishTimeout — таймаут внутренних публикаций (повтор, DLQ).
	publishTimeout = 5 * time.Second
	// loopbackHost — имя localhost: единственное имя, которое считается
	// локальным помимо IP из net.IP.IsLoopback.
	loopbackHost = "localhost"
)

// brokerName — имя драйвера в событиях broker.Observer.
const brokerName = "rabbitmq"

// Section — секция конфига flecta.rabbitmq.
//
// Значения по умолчанию проставляет config.Loader по тегам default, поэтому
// в файле конфига секцию можно не указывать целиком — кроме URL: адрес
// обязателен. Секция, собранная вручную, тоже дополняется значениями по
// умолчанию — см. normalizeSection.
//
// Нулевые поля означают «значение по умолчанию» (в том числе Retries: 0 —
// три повтора); отрицательные значения драйвер отвергает. Выключить повторы
// у конкретной подписки можно опцией broker.MaxRetries(0).
type Section struct {
	// URL — адрес RabbitMQ (amqp://user:password@host:5672/vhost или
	// amqps://...). Обязателен: значения по умолчанию нет намеренно, иначе
	// приложение молча подключалось бы к localhost с guest/guest и без TLS.
	// Вне loopback требуется amqps://; amqp:// разрешён только для loopback
	// или при AllowInsecure. Поле — config.Secret: URL содержит пароль,
	// поэтому маскируется в дампах конфига, логах и %v/%+v.
	URL config.Secret `json:"url"`
	// AllowInsecure разрешает plaintext amqp:// вне loopback. Только для
	// разработки: пароль и содержимое сообщений пойдут открытым текстом.
	AllowInsecure bool          `json:"allow_insecure" default:"false"`
	Exchange      string        `json:"exchange" default:"flecta"`
	ExchangeType  string        `json:"exchange_type" default:"topic"`
	QueuePrefix   string        `json:"queue_prefix" default:"flecta."`
	DLQSuffix     string        `json:"dlq_suffix" default:".dlq"`
	Retries       int           `json:"retries" default:"3"`
	RetryDelay    time.Duration `json:"retry_delay" default:"1s"`
	Prefetch      int           `json:"prefetch" default:"16"`
}

// normalizeSection дополняет нулевые поля значениями по умолчанию.
//
// Отдельная функция, а не одни теги: Section, собранная в коде, приходит с
// нулями и без этого получила бы пустой exchange и нулевой prefetch.
// Отрицательные значения не заменяются — их отвергает validate. URL не
// дополняется: пустой адрес — ошибка конфигурации, а не повод подставить
// guest/guest@localhost.
func normalizeSection(cfg *Section) Section {
	out := *cfg
	if out.Exchange == "" {
		out.Exchange = DefaultExchange
	}
	if out.ExchangeType == "" {
		out.ExchangeType = DefaultExchangeType
	}
	if out.QueuePrefix == "" {
		out.QueuePrefix = DefaultQueuePrefix
	}
	if out.DLQSuffix == "" {
		out.DLQSuffix = DefaultDLQSuffix
	}
	if out.Retries == 0 {
		out.Retries = DefaultRetries
	}
	if out.RetryDelay == 0 {
		out.RetryDelay = DefaultRetryDelay
	}
	if out.Prefetch == 0 {
		out.Prefetch = DefaultPrefetch
	}
	return out
}

// validate проверяет секцию после normalizeSection. Ошибки конфигурации
// возвращаются до попытки соединения.
//
// Адрес обязан быть amqp(s):// и непустым. Вне loopback plaintext amqp://
// (пароль и сообщения открытым текстом) запрещён без AllowInsecure.
func (s Section) validate() error {
	raw := strings.TrimSpace(s.URL.Reveal())
	if raw == "" {
		return errors.New("broker/rabbitmq: empty url: set flecta.rabbitmq.url (amqps://user:password@host:5671/vhost)")
	}
	u, err := neturl.Parse(raw)
	if err != nil {
		// Текст ошибки net/url может содержать исходную строку с паролем.
		return fmt.Errorf("broker/rabbitmq: invalid url %s", redactURL(raw))
	}
	switch u.Scheme {
	case "amqp", "amqps":
	default:
		return fmt.Errorf("broker/rabbitmq: unsupported url scheme %q (want amqp or amqps)", u.Scheme)
	}
	if u.Scheme == "amqp" && !s.AllowInsecure && !isLoopbackHost(u.Hostname()) {
		return fmt.Errorf(
			"broker/rabbitmq: amqp:// (plaintext) is allowed only for loopback; use amqps:// or set allow_insecure for %s",
			redactURL(raw))
	}
	switch s.ExchangeType {
	case "direct", "fanout", "topic", "headers":
	default:
		return fmt.Errorf("broker/rabbitmq: unknown exchange type %q", s.ExchangeType)
	}
	if s.Retries < 0 {
		return fmt.Errorf("broker/rabbitmq: negative retries %d", s.Retries)
	}
	if s.RetryDelay < 0 {
		return fmt.Errorf("broker/rabbitmq: negative retry delay %s", s.RetryDelay)
	}
	if s.Prefetch < 0 {
		return fmt.Errorf("broker/rabbitmq: negative prefetch %d", s.Prefetch)
	}
	return nil
}

// isLoopbackHost сообщает, что адрес ведёт на локальный интерфейс: localhost,
// 127.0.0.0/8 или ::1. Пустое имя (amqp:///vhost) локальным не считается.
func isLoopbackHost(host string) bool {
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if host == "" {
		return false
	}
	if strings.EqualFold(host, loopbackHost) {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Broker — RabbitMQ-реализация broker.Broker.
//
// Безопасен для параллельного использования: публикации сериализуются одним
// каналом, у каждой подписки свой канал (так рекомендует RabbitMQ).
type Broker struct {
	cfg  Section
	conn *amqp.Connection

	// pmu защищает pch: публикующий канал общий, Close обнуляет его.
	pmu sync.Mutex
	pch *amqp.Channel

	// mu защищает подписки и запланированные повторы.
	mu     sync.Mutex
	subs   map[*Subscription]struct{}
	timers map[*time.Timer]struct{}

	closed atomic.Bool
}

// Broker реализует broker.Broker.
var _ broker.Broker = (*Broker)(nil)

// Broker обслуживает подписки.
var _ subscriptionBroker = (*Broker)(nil)

// New подключается к RabbitMQ, объявляет exchange и DLX.
//
// nil-секция — ошибка; пустой URL, не-amqp(s) схема, plaintext вне loopback
// без AllowInsecure, отрицательные числа и неизвестный тип exchange
// отвергаются до соединения. При ошибке объявления топологии соединение
// закрывается: наполовину поднятый брокер не возвращается.
func New(cfg *Section) (*Broker, error) {
	if cfg == nil {
		return nil, errors.New("broker/rabbitmq: nil config")
	}
	s := normalizeSection(cfg)
	if err := s.validate(); err != nil {
		return nil, err
	}

	conn, err := amqp.DialConfig(s.URL.Reveal(), amqp.Config{Dial: amqp.DefaultDial(dialTimeout)})
	if err != nil {
		return nil, fmt.Errorf("broker/rabbitmq: dial %s: %w", redactURL(s.URL.Reveal()), err)
	}

	b := &Broker{
		cfg:    s,
		conn:   conn,
		subs:   make(map[*Subscription]struct{}),
		timers: make(map[*time.Timer]struct{}),
	}
	ch, err := b.declare()
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	b.pch = ch
	return b, nil
}

// declare объявляет DLX и основной exchange на новом канале.
//
// DLX объявляется первым: alternate-exchange должен существовать. Если
// основной exchange уже создан раньше без alternate-exchange, сервер отвечает
// PRECONDITION_FAILED и закрывает канал — тогда exchange объявляется заново
// без аргумента. Так драйвер не падает на чужой, уже существующей топологии,
// но и не пересоздаёт её.
func (b *Broker) declare() (*amqp.Channel, error) {
	ch, err := b.conn.Channel()
	if err != nil {
		return nil, fmt.Errorf("broker/rabbitmq: open channel: %w", err)
	}
	dlx := dlxName(b.cfg.Exchange)
	if err := ch.ExchangeDeclare(dlx, "direct", true, false, false, false, nil); err != nil {
		_ = ch.Close()
		return nil, fmt.Errorf("broker/rabbitmq: declare dlx %q: %w", dlx, err)
	}

	err = ch.ExchangeDeclare(b.cfg.Exchange, b.cfg.ExchangeType, true, false, false, false, amqp.Table{
		"alternate-exchange": dlx,
	})
	if err == nil {
		return ch, nil
	}

	// Канал после ошибки declare уже закрыт сервером.
	_ = ch.Close()
	ch, reopenErr := b.conn.Channel()
	if reopenErr != nil {
		return nil, fmt.Errorf("broker/rabbitmq: reopen channel: %w", reopenErr)
	}
	if declErr := ch.ExchangeDeclare(b.cfg.Exchange, b.cfg.ExchangeType, true, false, false, false, nil); declErr != nil {
		_ = ch.Close()
		return nil, fmt.Errorf("broker/rabbitmq: declare exchange %q: %w", b.cfg.Exchange, declErr)
	}
	slog.Warn("broker/rabbitmq: exchange is declared without alternate-exchange",
		"exchange", b.cfg.Exchange, "reason", err)
	return ch, nil
}

// Publish публикует сообщения в exchange с routing key = Topic.
//
// Headers переносятся в headers AMQP, Message.Key — в flecta-key, Attempt — в
// flecta-attempt. Сообщения упорядочены: публикация следующего начинается
// после успешной отправки предыдущего. Пустой Topic — ошибка.
//
// Каждая публикация уведомляет broker.Observer событием OpPublish.
func (b *Broker) Publish(ctx context.Context, msgs ...broker.Message) error {
	if ctx == nil {
		ctx = context.Background()
	}
	start := time.Now()
	err := b.publish(ctx, b.cfg.Exchange, msgs...)
	if len(msgs) > 0 {
		elapsed := time.Since(start)
		for _, m := range msgs {
			broker.NotifyObservers(ctx, broker.Event{
				Broker:   brokerName,
				Topic:    m.Topic,
				Op:       broker.OpPublish,
				Attempt:  m.Attempt,
				Duration: elapsed,
				Err:      err,
			})
		}
	}
	return err
}

// publish отправляет сообщения в указанный exchange; Topic — routing key.
// Observer не уведомляется: служебные публикации (повтор, DLQ) шлют события
// retry/dlq сами.
func (b *Broker) publish(ctx context.Context, exchange string, msgs ...broker.Message) error {
	b.pmu.Lock()
	defer b.pmu.Unlock()
	if b.closed.Load() {
		return broker.ErrClosed
	}
	for _, m := range msgs {
		if m.Topic == "" {
			return errors.New("broker/rabbitmq: empty topic")
		}
		if err := b.pch.PublishWithContext(ctx, exchange, m.Topic, false, false, publication(m)); err != nil {
			return fmt.Errorf("broker/rabbitmq: publish %q: %w", m.Topic, err)
		}
	}
	return nil
}

// Subscribe подписывается на тему.
//
// Создаётся durable-очередь <QueuePrefix><topic>.<group>, binding к exchange
// по topic, DLQ-очередь и prefetch. Группа обязательна: durable-очередь
// должна иметь стабильное имя, иначе RabbitMQ плодил бы безымянные очереди.
// Группу, совпадающую с DLQSuffix без точки (например, "dlq" при суффиксе
// ".dlq"), лучше не использовать: её очередь получит имя DLQ-очереди.
// Пустой DLQTopic означает топик <topic><DLQSuffix>.
//
// Для топика, который сам оканчивается на DLQSuffix, DLQ-очередь не
// создаётся, а провалы обработчика пишутся в лог как инцидент и
// подтверждаются: каскад <topic>.dlq.dlq не растёт.
func (b *Broker) Subscribe(ctx context.Context, topic, group string, h broker.Handler, opts ...broker.SubOption) (broker.Subscription, error) {
	if b.closed.Load() {
		return nil, broker.ErrClosed
	}
	if h == nil {
		return nil, errors.New("broker/rabbitmq: nil handler")
	}
	if strings.TrimSpace(topic) == "" {
		return nil, errors.New("broker/rabbitmq: empty topic")
	}
	if strings.TrimSpace(group) == "" {
		return nil, errors.New("broker/rabbitmq: empty group")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	o := b.subOptions(opts)
	queue := queueName(b.cfg.QueuePrefix, topic, group)
	dlq, dlqQueue := b.deadLetter(topic, o)

	ch, err := b.conn.Channel()
	if err != nil {
		return nil, fmt.Errorf("broker/rabbitmq: subscribe %q: open channel: %w", topic, err)
	}
	// С этого момента любая ошибка обязана закрыть канал: иначе он переживёт
	// неудачную подписку.
	fail := func(err error) (broker.Subscription, error) {
		_ = ch.Close()
		return nil, err
	}

	if err := declareQueue(ch, queue, b.cfg.Exchange, topic); err != nil {
		return fail(err)
	}
	// Вторая привязка — к DLX: DLQ-топик публикуется туда, и обычная
	// подписка на <topic><DLQSuffix> должна его получать.
	if err := ch.QueueBind(queue, topic, dlxName(b.cfg.Exchange), false, nil); err != nil {
		return fail(fmt.Errorf("broker/rabbitmq: bind queue %q to dlx by %q: %w", queue, topic, err))
	}
	// DLQ-очередь оседает провалы своего DLQ-топика и ловит сообщения без
	// маршрута на основном exchange (alternate-exchange). Для DLQ-топиков она
	// не создаётся — см. deadLetter.
	if dlq != "" {
		if _, err := ch.QueueDeclare(dlqQueue, true, false, false, false, nil); err != nil {
			return fail(fmt.Errorf("broker/rabbitmq: declare queue %q: %w", dlqQueue, err))
		}
		if err := ch.QueueBind(dlqQueue, dlq, dlxName(b.cfg.Exchange), false, nil); err != nil {
			return fail(fmt.Errorf("broker/rabbitmq: bind queue %q to dlx by %q: %w", dlqQueue, dlq, err))
		}
		if err := ch.QueueBind(dlqQueue, topic, dlxName(b.cfg.Exchange), false, nil); err != nil {
			return fail(fmt.Errorf("broker/rabbitmq: bind queue %q to dlx by %q: %w", dlqQueue, topic, err))
		}
	}
	if err := ch.Qos(b.cfg.Prefetch, 0, false); err != nil {
		return fail(fmt.Errorf("broker/rabbitmq: qos %d: %w", b.cfg.Prefetch, err))
	}

	tag := queue
	deliveries, err := ch.Consume(queue, tag, false, false, false, false, nil)
	if err != nil {
		return fail(fmt.Errorf("broker/rabbitmq: consume %q: %w", queue, err))
	}

	sub := &Subscription{
		b:          b,
		queue:      queue,
		topic:      topic,
		group:      group,
		dlq:        dlq,
		ch:         ch,
		tag:        tag,
		deliveries: deliveries,
		opts:       o,
		h:          h,
		done:       make(chan struct{}),
	}
	sub.ctx, sub.cancel = context.WithCancel(ctx)

	b.mu.Lock()
	if b.closed.Load() {
		b.mu.Unlock()
		_ = ch.Close()
		return nil, broker.ErrClosed
	}
	b.subs[sub] = struct{}{}
	b.mu.Unlock()

	for i := 0; i < o.Workers; i++ {
		sub.wg.Add(1)
		go sub.work()
	}
	go sub.watch()
	return sub, nil
}

// Shutdown реализует жизненный цикл di: контейнер закрывает брокер при
// остановке приложения.
func (b *Broker) Shutdown(ctx context.Context) error { return b.Close(ctx) }

// Close останавливает подписки, снимает отложенные повторы и закрывает канал
// и соединение. Идемпотентен: повторный вызов возвращает nil.
//
// ctx не прерывает закрытие — ресурсы освобождаются синхронно, параметр
// оставлен ради интерфейса broker.Broker.
func (b *Broker) Close(_ context.Context) error {
	if !b.closed.CompareAndSwap(false, true) {
		return nil
	}

	b.mu.Lock()
	subs := make([]*Subscription, 0, len(b.subs))
	for s := range b.subs {
		subs = append(subs, s)
	}
	b.subs = nil
	b.mu.Unlock()

	var errs []error
	for _, s := range subs {
		if err := s.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	b.stopTimers()

	b.pmu.Lock()
	ch := b.pch
	b.pch = nil
	b.pmu.Unlock()
	if ch != nil {
		if err := ch.Close(); err != nil {
			errs = append(errs, fmt.Errorf("broker/rabbitmq: close channel: %w", err))
		}
	}
	if b.conn != nil {
		if err := b.conn.Close(); err != nil {
			errs = append(errs, fmt.Errorf("broker/rabbitmq: close connection: %w", err))
		}
	}
	return errors.Join(errs...)
}

// subOptions собирает политику подписки: значения секции — база, опции
// вызывающего применяются поверх и потому перекрывают её. MaxRetries(0) в
// опциях выключает повторы, даже если в секции задано больше.
func (b *Broker) subOptions(opts []broker.SubOption) broker.SubOptions {
	all := make([]broker.SubOption, 0, len(opts)+2)
	all = append(all, broker.MaxRetries(b.cfg.Retries), broker.RetryDelay(b.cfg.RetryDelay))
	all = append(all, opts...)
	return broker.NormalizeSubOptions(all)
}

// publishInternal публикует служебное сообщение (повтор) в основной exchange
// с собственным таймаутом: контекст подписки к этому моменту может быть уже
// отменён.
func (b *Broker) publishInternal(m broker.Message) error {
	return b.publishWithTimeout(b.cfg.Exchange, m)
}

// publishDeadLetter публикует DLQ-сообщение в DLX, routing key = m.Topic.
// DLX — direct, поэтому DLQ-топик доходит ровно до своих очередей, каким бы
// ни был тип основного exchange.
func (b *Broker) publishDeadLetter(m broker.Message) error {
	return b.publishWithTimeout(dlxName(b.cfg.Exchange), m)
}

func (b *Broker) publishWithTimeout(exchange string, m broker.Message) error {
	ctx, cancel := context.WithTimeout(context.Background(), publishTimeout)
	defer cancel()
	return b.publish(ctx, exchange, m)
}

// after запускает f через delay и запоминает таймер, чтобы Close снял
// запланированный повтор. Закрытый брокер возвращает broker.ErrClosed.
//
// Таймер создаётся и регистрируется под b.mu: callback сам берёт b.mu, чтобы
// вычеркнуть себя, поэтому он не может выполниться до регистрации, даже если
// delay близок к нулю.
func (b *Broker) after(delay time.Duration, f func()) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed.Load() {
		return broker.ErrClosed
	}
	if b.timers == nil {
		b.timers = make(map[*time.Timer]struct{})
	}

	var timer *time.Timer
	timer = time.AfterFunc(delay, func() {
		b.mu.Lock()
		delete(b.timers, timer)
		closed := b.closed.Load()
		b.mu.Unlock()
		if !closed {
			f()
		}
	})
	b.timers[timer] = struct{}{}
	return nil
}

// stopTimers снимает отложенные повторы. Их исходные сообщения уже
// подтверждены, поэтому отмена повтора на закрытии ничего не теряет сверх
// того, что теряется при отключении от брокера.
func (b *Broker) stopTimers() {
	b.mu.Lock()
	timers := b.timers
	b.timers = nil
	b.mu.Unlock()
	for timer := range timers {
		timer.Stop()
	}
}

// forget убирает подписку из реестра брокера.
func (b *Broker) forget(s *Subscription) {
	b.mu.Lock()
	delete(b.subs, s)
	b.mu.Unlock()
}

// declareQueue объявляет durable-очередь и привязывает её к exchange.
func declareQueue(ch *amqp.Channel, queue, exchange, key string) error {
	if _, err := ch.QueueDeclare(queue, true, false, false, false, nil); err != nil {
		return fmt.Errorf("broker/rabbitmq: declare queue %q: %w", queue, err)
	}
	if err := ch.QueueBind(queue, key, exchange, false, nil); err != nil {
		return fmt.Errorf("broker/rabbitmq: bind queue %q to %q by %q: %w", queue, exchange, key, err)
	}
	return nil
}

// queueName — имя очереди подписки: <prefix><topic>.<group>.
func queueName(prefix, topic, group string) string { return prefix + topic + "." + group }

// dlxName — имя dead-letter exchange: <exchange>.dlx.
func dlxName(exchange string) string { return exchange + dlxInfix }

// dlqTopic — routing key DLQ: DLQTopic из опций или <topic><dlqsuffix>.
func dlqTopic(topic, suffix, custom string) string {
	if custom != "" {
		return custom
	}
	return topic + suffix
}

// hasDLQSuffix сообщает, что топик уже является DLQ-топиком.
func hasDLQSuffix(topic, suffix string) bool {
	return suffix != "" && strings.HasSuffix(topic, suffix)
}

// deadLetter выбирает DLQ-топик и имя DLQ-очереди подписки.
//
// Для топика с DLQ-суффиксом возвращаются пустые строки: DLQ для DLQ не
// создаётся. Иначе провал обработчика DLQ-топика публиковал бы
// <topic>.dlq, у той подписки появилась бы <topic>.dlq.dlq и так далее —
// по очереди на каждый уровень ошибки. Явный DLQTopic не перекрывает запрет:
// безопасность важнее гибкости, а обработчик DLQ обязан разбирать ошибки сам.
func (b *Broker) deadLetter(topic string, o broker.SubOptions) (dlq, queue string) {
	if hasDLQSuffix(topic, b.cfg.DLQSuffix) {
		slog.Warn("broker/rabbitmq: dead-lettering disabled for DLQ topic (cascade prevention)",
			"topic", topic, "dlq_suffix", b.cfg.DLQSuffix)
		return "", ""
	}
	return dlqTopic(topic, b.cfg.DLQSuffix, o.DLQTopic),
		dlqQueueName(b.cfg.QueuePrefix, topic, b.cfg.DLQSuffix, o.DLQTopic)
}

// dlqQueueName — имя DLQ-очереди: <prefix><topic><dlqsuffix>, для явного
// DLQTopic — <prefix><DLQTopic><dlqsuffix>. Несколько тем могут делить один
// DLQ-топик — тогда они делят и очередь.
func dlqQueueName(prefix, topic, suffix, custom string) string {
	if custom != "" {
		return prefix + custom + suffix
	}
	return prefix + topic + suffix
}

// redactURL скрывает пароль в URL: ошибки соединения попадают в логи, а URL
// часто содержит учётные данные.
func redactURL(raw string) string {
	u, err := neturl.Parse(raw)
	if err != nil {
		return "<invalid url>"
	}
	if u.User != nil {
		if _, ok := u.User.Password(); ok {
			u.User = neturl.User(u.User.Username())
		}
	}
	return u.String()
}

type moduleKey struct{}

// Module возвращает stateless-бандл rabbitmq (секция flecta.rabbitmq и *Broker).
func Module() flecta.Component {
	return flecta.Module(
		flecta.Config[Section](flecta.Path("rabbitmq")),
		flecta.Of(New),
	)
}

// Enable регистрирует секцию flecta.rabbitmq и компонент *Broker в flecta.
// Идемпотентен до вызова flecta.ResetRegistry.
func Enable() {
	flecta.UseOnce(moduleKey{}, Module())
}
