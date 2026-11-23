package nats

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/baibeicha/flecta/broker"
	"github.com/nats-io/nats.go/jetstream"
)

// Subscription — активная подписка JetStream-консьюмера.
//
// Close останавливает poll-loop и дожидается обработчиков. Сам durable
// консьюмер при этом не удаляется: неподтверждённые сообщения останутся в
// stream и будут выданы при следующем Subscribe с той же группой.
type Subscription struct {
	b        *Broker
	group    string
	dlqTopic string
	opts     broker.SubOptions
	handler  broker.Handler
	cons     jetstream.Consumer

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	closeOnce sync.Once
}

// work — poll-loop одного воркера: один Fetch за итерацию, поэтому воркеры
// подписки независимо тянут сообщения из pull-консьюмера.
func (s *Subscription) work() {
	defer s.wg.Done()
	for {
		if s.ctx.Err() != nil {
			return
		}

		// FetchContext и FetchMaxWait взаимоисключающи, поэтому «таймаут»
		// задаётся контекстом. Отмена родительского контекста (Close) рвёт
		// текущий Fetch сразу, а не через pollWait.
		fetchCtx, cancel := context.WithTimeout(s.ctx, pollWait)
		batch, err := s.cons.Fetch(1, jetstream.FetchContext(fetchCtx))
		if err != nil {
			cancel()
			if s.ctx.Err() != nil {
				return
			}
			if !sleepContext(s.ctx, pollBackoff) {
				return
			}
			continue
		}
		for msg := range batch.Messages() {
			if s.ctx.Err() != nil {
				// Не обрабатываем то, что уже вытянули: Nak вернёт сообщение
				// в очередь, и его получит следующий запуск.
				_ = msg.Nak()
				cancel()
				return
			}
			s.process(msg)
		}
		_ = batch.Error()
		cancel()
	}
}

// process вызывает обработчик и применяет политику повторов/DLQ.
//
// На каждую операцию (handle, retry, dlq) отправляется событие
// broker.Observer; у события retry/dlq Err — результат операции.
func (s *Subscription) process(msg jetstream.Msg) {
	meta, _ := msg.Metadata()
	attempt := attemptOf(msg, meta, s.opts.MaxRetries)
	message := messageFrom(msg, meta, attempt)

	start := time.Now()
	err := s.handler(s.ctx, message)
	broker.NotifyObservers(s.ctx, broker.Event{
		Broker:   brokerName,
		Topic:    message.Topic,
		Group:    s.group,
		Op:       broker.OpHandle,
		Attempt:  attempt,
		Duration: time.Since(start),
		Err:      err,
	})
	if err == nil {
		_ = msg.Ack()
		return
	}
	if s.ctx.Err() != nil {
		// Обработчик не успел (или не смог) до остановки подписки: отдаём
		// сообщение обратно, чтобы не потерять его при закрытии.
		_ = msg.Nak()
		return
	}

	if attempt >= s.opts.MaxRetries {
		if s.dlqTopic == "" {
			// DLQ для DLQ-топика не создаётся (см. Broker.dlqTopic): повтор
			// зациклил бы сообщение, поэтому провал — инцидент в логе.
			slog.Error("broker/nats: DLQ handler failed; dead-lettering is disabled for DLQ subjects (incident)",
				"subject", message.Topic, "group", s.group, "attempt", attempt, "error", err)
			_ = msg.Ack()
			return
		}
		if dlqErr := s.toDLQ(message, err); dlqErr != nil {
			// DLQ недоступен: не подтверждаем сообщение, чтобы попробовать
			// переопубликовать его после повторной доставки.
			_ = msg.NakWithDelay(s.nakDelay())
			return
		}
		_ = msg.Ack()
		return
	}
	delay := s.nakDelay()
	_ = msg.NakWithDelay(delay)
	// Повтор откладывает сервер, поэтому длительность — запрошенная пауза до
	// повторной доставки.
	broker.NotifyObservers(s.ctx, broker.Event{
		Broker:   brokerName,
		Topic:    message.Topic,
		Group:    s.group,
		Op:       broker.OpRetry,
		Attempt:  attempt + 1,
		Duration: delay,
		Err:      err,
	})
}

// toDLQ переопубликовывает сообщение в dead-letter топик. Если DLQ отключён
// (wildcard-подписка или DLQ-топик без явного WithDLQ), toDLQ возвращает nil,
// и вызывающий подтверждает сообщение: переопубликовать его некуда.
//
// Полный текст ошибки остаётся в логе: в DLQ уходят только код
// (flecta-error-code) и тип (flecta-error) — см. broker.DLQMessage.
func (s *Subscription) toDLQ(message broker.Message, cause error) error {
	if s.dlqTopic == "" {
		return nil
	}
	slog.Warn("broker/nats: message moved to DLQ",
		"subject", message.Topic, "dlq", s.dlqTopic, "attempt", message.Attempt, "error", cause)

	dlq := broker.DLQMessage(message, cause)
	dlq.Topic = s.dlqTopic

	// Публикация в DLQ должна пройти даже при отмене контекста подписки:
	// это последний шанс сохранить сообщение.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(s.ctx), dlqTimeout)
	defer cancel()

	start := time.Now()
	err := s.b.publish(ctx, []broker.Message{dlq})
	broker.NotifyObservers(ctx, broker.Event{
		Broker:   brokerName,
		Topic:    s.dlqTopic,
		Group:    s.group,
		Op:       broker.OpDLQ,
		Attempt:  message.Attempt,
		Duration: time.Since(start),
		Err:      err,
	})
	return err
}

// nakDelay возвращает паузу перед повторной доставкой.
func (s *Subscription) nakDelay() time.Duration {
	if s.opts.RetryDelay > 0 {
		return s.opts.RetryDelay
	}
	return time.Millisecond
}

// Close останавливает подписку и ждёт завершения обработчиков. Идемпотентен.
func (s *Subscription) Close() error {
	s.closeOnce.Do(func() {
		s.cancel()
		s.wg.Wait()
		s.b.removeSub(s)
	})
	return nil
}

// sleepContext спит d или до отмены ctx; возвращает false, если ctx отменён.
func sleepContext(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
