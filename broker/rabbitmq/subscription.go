package rabbitmq

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/baibeicha/flecta/broker"

	amqp "github.com/rabbitmq/amqp091-go"
)

// subscriptionBroker — часть брокера, которая нужна подписке: публикация
// повторов и DLQ, отложенный запуск и снятие с учёта. Интерфейс позволяет
// проверять обработку доставок без соединения с RabbitMQ.
type subscriptionBroker interface {
	publishInternal(broker.Message) error
	publishDeadLetter(broker.Message) error
	after(time.Duration, func()) error
	forget(*Subscription)
}

// Subscription — активная подписка RabbitMQ.
//
// Потребители (Workers штук) читают один канал доставки; Ack/Nack делает сам
// драйвер по результату обработчика, поэтому Handler не должен подтверждать
// сообщения вручную.
type Subscription struct {
	b          subscriptionBroker
	queue      string
	topic      string
	group      string
	dlq        string
	ch         *amqp.Channel
	tag        string
	deliveries <-chan amqp.Delivery
	opts       broker.SubOptions
	h          broker.Handler

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}

	wg   sync.WaitGroup
	once sync.Once
	err  error
}

// Subscription реализует broker.Subscription.
var _ broker.Subscription = (*Subscription)(nil)

// work читает доставки, пока не закроется канал или подписка.
func (s *Subscription) work() {
	defer s.wg.Done()
	for {
		select {
		case <-s.ctx.Done():
			return
		case d, ok := <-s.deliveries:
			if !ok {
				return
			}
			s.handle(d)
		}
	}
}

// watch закрывает подписку при отмене контекста, переданного в Subscribe.
func (s *Subscription) watch() {
	select {
	case <-s.ctx.Done():
		_ = s.Close()
	case <-s.done:
	}
}

// handle прогоняет доставку через обработчик и подтверждает её.
//
// Ошибка обработчика не отменяет исходное сообщение сразу: пока попыток
// меньше MaxRetries, публикуется копия с flecta-attempt+1, а исходное
// подтверждается (повтор считает сам брокер). После исчерпания попыток
// сообщение уходит в DLQ. Nack — только когда публикация не удалась: тогда
// сообщение возвращается в очередь и не теряется.
//
// Номер попытки из заголовка не принимается на веру: значение больше
// MaxRetries игнорируется (см. trustedAttempt), иначе издатель отправлял бы
// сообщение в DLQ с первой ошибки.
//
// На каждую операцию (handle, retry, dlq) отправляется событие
// broker.Observer; у события retry/dlq Err — результат переопубликации.
func (s *Subscription) handle(d amqp.Delivery) {
	msg := messageFromDelivery(d)
	msg.Attempt = trustedAttempt(msg.Attempt, s.opts.MaxRetries, s.topic)

	start := time.Now()
	err := s.h(s.ctx, msg)
	broker.NotifyObservers(s.ctx, broker.Event{
		Broker:   brokerName,
		Topic:    msg.Topic,
		Group:    s.group,
		Op:       broker.OpHandle,
		Attempt:  msg.Attempt,
		Duration: time.Since(start),
		Err:      err,
	})
	switch {
	case err == nil:
		s.ack(d)
	case msg.Attempt < s.opts.MaxRetries:
		s.retry(d, msg)
	default:
		s.deadLetter(d, msg, err)
	}
}

// retry публикует копию сообщения с увеличенным счётчиком попытки и
// подтверждает исходное. Публикация откладывается на RetryDelay; при нулевой
// задержке выполняется сразу, чтобы ошибку можно было вернуть в очередь.
func (s *Subscription) retry(d amqp.Delivery, msg broker.Message) {
	next := broker.RetryMessage(msg)

	if s.opts.RetryDelay <= 0 {
		start := time.Now()
		err := s.b.publishInternal(next)
		s.notifyRetry(next, time.Since(start), err)
		if err != nil {
			slog.Error("broker/rabbitmq: republish failed", "topic", s.topic, "error", err)
			s.nack(d)
			return
		}
		s.ack(d)
		return
	}

	err := s.b.after(s.opts.RetryDelay, func() {
		start := time.Now()
		pubErr := s.b.publishInternal(next)
		s.notifyRetry(next, time.Since(start), pubErr)
		if pubErr != nil {
			// Исходное сообщение уже подтверждено: вернуть его в очередь
			// нельзя, остаётся запись в логе.
			slog.Error("broker/rabbitmq: delayed republish failed", "topic", s.topic, "error", pubErr)
		}
	})
	if err != nil {
		// Брокер закрывается — повтор не будет, возвращаем сообщение в
		// очередь, чтобы его забрал другой потребитель или следующий запуск.
		s.notifyRetry(next, 0, err)
		s.nack(d)
		return
	}
	s.ack(d)
}

// notifyRetry уведомляет Observer о переопубликации повтора.
func (s *Subscription) notifyRetry(next broker.Message, d time.Duration, err error) {
	broker.NotifyObservers(s.ctx, broker.Event{
		Broker:   brokerName,
		Topic:    next.Topic,
		Group:    s.group,
		Op:       broker.OpRetry,
		Attempt:  next.Attempt,
		Duration: d,
		Err:      err,
	})
}

// trustedAttempt ограничивает номер попытки, пришедший в заголовке
// flecta-attempt.
//
// RabbitMQ не позволяет отличить служебный повтор драйвера от сообщения
// обычного издателя: повтор публикуется в тот же топик. Легитимный повтор не
// может превысить MaxRetries, поэтому большее значение считается подделкой:
// оно игнорируется (попытка 0), а факт пишется в лог. Так издатель не может
// отправить сообщение в DLQ с первой же ошибкой.
func trustedAttempt(attempt, maxRetries int, topic string) int {
	if attempt <= 0 {
		return 0
	}
	if maxRetries < 0 {
		maxRetries = 0
	}
	if attempt > maxRetries {
		slog.Warn("broker/rabbitmq: ignoring flecta-attempt above MaxRetries (possible header forgery)",
			"topic", topic, "attempt", attempt, "max_retries", maxRetries)
		return 0
	}
	return attempt
}

// deadLetter публикует сообщение в DLQ-топик (через DLX) и подтверждает
// исходное.
//
// Пустой DLQ-топик означает, что подписка обслуживает сам DLQ-топик (см.
// Broker.deadLetter): повторять сообщение нельзя, иначе оно зациклится,
// поэтому провал обработчика пишется в лог как инцидент и подтверждается.
//
// Полный текст ошибки остаётся в логе по топику и номеру попытки: в DLQ
// уходят только код (flecta-error-code) и тип (flecta-error) — см.
// broker.DLQMessage.
func (s *Subscription) deadLetter(d amqp.Delivery, msg broker.Message, cause error) {
	if s.dlq == "" {
		slog.Error("broker/rabbitmq: DLQ handler failed; dead-lettering is disabled for DLQ topics (incident)",
			"topic", s.topic, "queue", s.queue, "attempt", msg.Attempt, "error", cause)
		s.ack(d)
		return
	}
	slog.Warn("broker/rabbitmq: message moved to DLQ",
		"topic", s.topic, "dlq", s.dlq, "attempt", msg.Attempt, "error", cause)

	dlq := broker.DLQMessage(msg, cause)
	dlq.Topic = s.dlq

	start := time.Now()
	err := s.b.publishDeadLetter(dlq)
	broker.NotifyObservers(s.ctx, broker.Event{
		Broker:   brokerName,
		Topic:    dlq.Topic,
		Group:    s.group,
		Op:       broker.OpDLQ,
		Attempt:  msg.Attempt,
		Duration: time.Since(start),
		Err:      err,
	})
	if err != nil {
		slog.Error("broker/rabbitmq: dlq publish failed", "topic", s.dlq, "error", err)
		s.nack(d)
		return
	}
	s.ack(d)
}

// ack подтверждает доставку.
func (s *Subscription) ack(d amqp.Delivery) {
	if err := d.Ack(false); err != nil {
		slog.Error("broker/rabbitmq: ack failed", "queue", s.queue, "error", err)
	}
}

// nack возвращает доставку в очередь: вызывается только после неудачной
// публикации, чтобы не потерять сообщение.
func (s *Subscription) nack(d amqp.Delivery) {
	if err := d.Nack(false, true); err != nil {
		slog.Error("broker/rabbitmq: nack failed", "queue", s.queue, "error", err)
	}
}

// Close отменяет потребителя, дожидается обработчиков и закрывает канал.
// Идемпотентен; повторный вызов возвращает тот же результат.
//
// Close ждёт завершения обработчиков, поэтому вызывать его изнутри Handler
// нельзя — это взаимная блокировка.
func (s *Subscription) Close() error {
	s.once.Do(func() { s.err = s.shutdown() })
	return s.err
}

func (s *Subscription) shutdown() error {
	close(s.done)
	s.cancel()
	// Канал мог закрыться вместе с соединением — отмена потребителя
	// в этом случае уже не нужна.
	_ = s.ch.Cancel(s.tag, false)
	s.wg.Wait()
	err := s.ch.Close()
	s.b.forget(s)
	if err != nil && !errors.Is(err, amqp.ErrClosed) {
		return fmt.Errorf("broker/rabbitmq: close subscription %q: %w", s.queue, err)
	}
	return nil
}
