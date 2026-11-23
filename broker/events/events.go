// Package events связывает типизированную шину flecta/events с брокером
// сообщений flecta/broker.
//
// Мост двунаправленный:
//
//   - ToBroker подписывается на событие T в шине и публикует его в брокер;
//   - FromBroker подписывается на топик брокера и публикует полученное
//     значение как событие T в шину.
//
// Слои остаются независимыми: пакет не добавляет своей семантики доставки.
// Надёжность (группы потребителей, повторы, DLQ) остаётся за брокером,
// порядок и синхронные ошибки внутри процесса — за шиной. Гарантий доставки
// мост не даёт: ToBroker только репортит ошибку публикации, поэтому для
// at-least-once используйте flecta/outbox.
//
// Оба пакета называются events, поэтому корневую шину при импорте
// переименовывают:
//
//	import (
//		brokerEvents "github.com/baibeicha/flecta/broker/events"
//		flectaEvents "github.com/baibeicha/flecta/events"
//	)
//
//	bus := flectaEvents.New()
//	cancel, err := brokerEvents.ToBroker[Order](ctx, bus, pub, "orders")
//	if err != nil {
//		return err
//	}
//	defer cancel()
package events

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	jsonv2 "encoding/json/v2"

	"github.com/baibeicha/flecta/broker"
	flectaEvents "github.com/baibeicha/flecta/events"
)

// jsonContentType — content-type сообщений, которые кодирует мост.
const jsonContentType = "application/json"

// Option настраивает мост.
//
// Оба направления принимают один и тот же набор опций; неприменимые к
// направлению опции игнорируются (см. документацию каждой опции).
type Option func(*options)

// options — настройки моста.
type options struct {
	key     func(any) string
	headers func(any) map[string]string
	errors  chan error
	logger  *slog.Logger
	subOpts []broker.SubOption
	busOpts []flectaEvents.SubOption
}

// newOptions применяет опции поверх значений по умолчанию.
func newOptions(opts ...Option) *options {
	o := &options{logger: slog.Default()}
	for _, opt := range opts {
		if opt != nil {
			opt(o)
		}
	}
	return o
}

// WithKey задаёт вычисление ключа сообщения по значению события.
//
// Ключ попадает в broker.Message.Key: ключ партиционирования в Kafka,
// routing key в RabbitMQ и т. п. Действует только в ToBroker; FromBroker
// опцию игнорирует. nil игнорируется.
func WithKey(fn func(any) string) Option {
	return func(o *options) {
		if fn != nil {
			o.key = fn
		}
	}
}

// WithHeaders задаёт дополнительные заголовки сообщения по значению
// события. Они накладываются поверх content-type: application/json, поэтому
// возвращённая карта может переопределить content-type. nil-результат ничего
// не добавляет. Действует только в ToBroker; nil игнорируется.
func WithHeaders(fn func(any) map[string]string) Option {
	return func(o *options) {
		if fn != nil {
			o.headers = fn
		}
	}
}

// WithErrors задаёт канал для ошибок моста.
//
// Отправка неблокирующая: при переполнении канала ошибка отбрасывается и
// уходит в лог, чтобы не тормозить публикацию события. Канал должен быть
// буферизованным; мост его не закрывает — каналом владеет вызывающий.
// Без этой опции ошибки идут в лог (slog).
func WithErrors(ch chan error) Option {
	return func(o *options) {
		if ch != nil {
			o.errors = ch
		}
	}
}

// WithLogger задаёт логгер моста; по умолчанию slog.Default.
func WithLogger(l *slog.Logger) Option {
	return func(o *options) {
		if l != nil {
			o.logger = l
		}
	}
}

// WithSubscribeOptions передаёт подписке брокера настройки flecta/broker:
// число воркеров, повторы, DLQ, размер буфера. Действует только в FromBroker;
// ToBroker опцию игнорирует.
func WithSubscribeOptions(sub ...broker.SubOption) Option {
	passed := append([]broker.SubOption(nil), sub...)
	return func(o *options) {
		o.subOpts = append(o.subOpts, passed...)
	}
}

// WithBusOptions передаёт подписке шины настройки flecta/events: Async,
// Priority, Join и другие. Действует только в ToBroker; FromBroker опцию
// игнорирует. По умолчанию подписка синхронная.
func WithBusOptions(sub ...flectaEvents.SubOption) Option {
	passed := append([]flectaEvents.SubOption(nil), sub...)
	return func(o *options) {
		o.busOpts = append(o.busOpts, passed...)
	}
}

// ToBroker подписывается на события T в шине и публикует их в брокер.
//
// Событие кодируется в JSON и превращается в broker.Message с топиком topic;
// ключ и заголовки вычисляют WithKey и WithHeaders. Публикация в брокер идёт
// с контекстом события.
//
// Ошибки кодирования и публикации не возвращаются в шину: они уходят в канал
// WithErrors (неблокирующе) либо в лог. Поэтому сбой брокера не ломает
// локальную доставку события: подписчики T в шине получают его как обычно.
//
// По умолчанию подписка синхронная: публикация в брокер идёт в горутине
// bus.Publish. WithBusOptions(events.Async()) переводит доставку в пул шины;
// уже поставленные в очередь задания могут доехать до брокера и после отмены —
// это семантика шины.
//
// Возвращённая функция отписывает мост и идемпотентна; подписка также
// снимается при отмене ctx. Возвращённый error означает, что подписаться не
// удалось (например, шина уже остановлена): в этом случае функция отписки не
// нужна и возвращается nil.
func ToBroker[T any](ctx context.Context, bus *flectaEvents.Bus, b broker.Publisher, topic string, opts ...Option) (func(), error) {
	if bus == nil {
		return nil, errors.New("broker/events: nil bus")
	}
	if b == nil {
		return nil, errors.New("broker/events: nil publisher")
	}
	if topic == "" {
		return nil, errors.New("broker/events: empty topic")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cfg := newOptions(opts...)

	busOpts := make([]flectaEvents.SubOption, 0, len(cfg.busOpts)+1)
	busOpts = append(busOpts, flectaEvents.Named("broker/events:"+topic))
	busOpts = append(busOpts, cfg.busOpts...)

	sub, err := bus.Subscribe(func(pubCtx context.Context, e T) error {
		if pubCtx == nil {
			pubCtx = ctx
		}
		msg, encodeErr := cfg.message(topic, e)
		if encodeErr != nil {
			cfg.report(encodeErr)
			return nil
		}
		if pubErr := b.Publish(pubCtx, msg); pubErr != nil {
			cfg.report(fmt.Errorf("broker/events: publish to %q: %w", topic, pubErr))
		}
		return nil
	}, busOpts...)
	if err != nil {
		return nil, fmt.Errorf("broker/events: subscribe %q: %w", topic, err)
	}

	var once sync.Once
	cancel := func() {
		once.Do(func() {
			if closeErr := sub.Close(); closeErr != nil {
				cfg.logger.Warn("broker/events: close bus subscription", "topic", topic, "err", closeErr)
			}
		})
	}
	if ctx.Done() != nil {
		// Регистрация живёт вместе с ctx: cancel идемпотентен, поэтому
		// останавливать хук не нужно.
		_ = context.AfterFunc(ctx, cancel)
	}
	return cancel, nil
}

// FromBroker подписывается на топик брокера и публикует доставленные
// значения в шину как события T.
//
// Тело сообщения декодирует broker.SubscribeJSON. Ошибка декодирования
// возвращается брокеру, поэтому её обрабатывает политика подписки: повторы и
// DLQ настраиваются через WithSubscribeOptions. Ошибка публикации в шину тоже
// возвращается брокеру (значит, повтор или DLQ сохраняются) и дополнительно
// уходит в канал WithErrors.
//
// Закрытие возвращённой подписки останавливает доставку; ctx ограничивает
// время жизни подписки на стороне брокера.
func FromBroker[T any](ctx context.Context, b broker.Broker, bus *flectaEvents.Bus, topic, group string, opts ...Option) (broker.Subscription, error) {
	if b == nil {
		return nil, errors.New("broker/events: nil broker")
	}
	if bus == nil {
		return nil, errors.New("broker/events: nil bus")
	}
	if topic == "" {
		return nil, errors.New("broker/events: empty topic")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cfg := newOptions(opts...)

	sub, err := broker.SubscribeJSON[T](ctx, b, topic, group, func(pubCtx context.Context, v T) error {
		if pubCtx == nil {
			pubCtx = ctx
		}
		if pubErr := bus.Publish(pubCtx, v); pubErr != nil {
			busErr := fmt.Errorf("broker/events: publish event from %q to bus: %w", topic, pubErr)
			cfg.report(busErr)
			return busErr
		}
		return nil
	}, cfg.subOpts...)
	if err != nil {
		return nil, fmt.Errorf("broker/events: subscribe %q: %w", topic, err)
	}
	return sub, nil
}

// message кодирует значение события в сообщение брокера.
func (o *options) message(topic string, v any) (broker.Message, error) {
	body, err := jsonv2.Marshal(v)
	if err != nil {
		return broker.Message{}, fmt.Errorf("broker/events: encode %T for %q: %w", v, topic, err)
	}
	headers := make(map[string]string, 1)
	headers["content-type"] = jsonContentType
	if o.headers != nil {
		for k, val := range o.headers(v) {
			headers[k] = val
		}
	}
	msg := broker.Message{
		Topic:     topic,
		Body:      body,
		Timestamp: time.Now(),
		Headers:   headers,
	}
	if o.key != nil {
		msg.Key = o.key(v)
	}
	return msg, nil
}

// report сообщает об ошибке моста: неблокирующе в канал либо в лог.
func (o *options) report(err error) {
	if err == nil {
		return
	}
	if o.errors == nil {
		o.logger.Error("broker/events: bridge error", "err", err)
		return
	}
	select {
	case o.errors <- err:
	default:
		o.logger.Warn("broker/events: error channel full, error dropped", "err", err)
	}
}
