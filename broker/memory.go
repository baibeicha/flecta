package broker

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"
)

// brokerName — имя драйвера в событиях Observer.
const brokerName = "memory"

// Memory — in-process брокер для тестов и монолитов.
//
// Группы: подписчики одной группы делят сообщения (competing consumers),
// разные группы получают каждое сообщение; пустая группа означает
// уникальную группу (fan-out).
type Memory struct {
	mu     sync.Mutex
	topics map[string]*memTopic
	closed atomic.Bool
	seq    atomic.Uint64
}

type memTopic struct {
	groups map[string]*memGroup
}

type memGroup struct {
	subs []*MemorySubscription
	next int
}

// NewMemory создаёт in-memory брокер.
func NewMemory() *Memory {
	return &Memory{topics: map[string]*memTopic{}}
}

// Memory реализует Broker.
var _ Broker = (*Memory)(nil)

// MemorySubscription — подписка in-memory брокера.
type MemorySubscription struct {
	b       *Memory
	topic   string
	group   string
	ch      chan Message
	ctx     context.Context
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	opts    SubOptions
	handler Handler
	once    sync.Once
}

// Publish доставляет сообщения подписчикам и уведомляет Observer о каждой
// публикации.
func (m *Memory) Publish(ctx context.Context, msgs ...Message) error {
	start := time.Now()
	err := m.publish(ctx, msgs)
	if len(msgs) > 0 {
		elapsed := time.Since(start)
		for _, msg := range msgs {
			NotifyObservers(ctx, Event{
				Broker:   brokerName,
				Topic:    msg.Topic,
				Op:       OpPublish,
				Attempt:  msg.Attempt,
				Duration: elapsed,
				Err:      err,
			})
		}
	}
	return err
}

// publish доставляет сообщения подписчикам, не уведомляя Observer: так
// служебные публикации (retry, DLQ) не выглядят как пользовательский publish.
func (m *Memory) publish(ctx context.Context, msgs []Message) error {
	if m.closed.Load() {
		return ErrClosed
	}
	if len(msgs) == 0 {
		return nil
	}

	type delivery struct {
		sub *MemorySubscription
		msg Message
	}
	var sends []delivery

	m.mu.Lock()
	for _, msg := range msgs {
		t, ok := m.topics[msg.Topic]
		if !ok {
			continue
		}
		for _, g := range t.groups {
			if len(g.subs) == 0 {
				continue
			}
			sub := g.subs[g.next%len(g.subs)]
			g.next++
			sends = append(sends, delivery{sub: sub, msg: msg})
		}
	}
	m.mu.Unlock()

	for _, d := range sends {
		select {
		case d.sub.ch <- d.msg:
		case <-ctx.Done():
			return ctx.Err()
		case <-d.sub.ctx.Done():
		}
	}
	return nil
}

// Subscribe регистрирует обработчик.
func (m *Memory) Subscribe(ctx context.Context, topic, group string, h Handler, opts ...SubOption) (Subscription, error) {
	if m.closed.Load() {
		return nil, ErrClosed
	}
	if h == nil {
		return nil, errors.New("broker: nil handler")
	}
	if group == "" {
		group = "anon-" + itoa(int(m.seq.Add(1)))
	}

	o := NormalizeSubOptions(opts)
	subCtx, cancel := context.WithCancel(ctx)
	sub := &MemorySubscription{
		b:       m,
		topic:   topic,
		group:   group,
		ch:      make(chan Message, o.Buffer),
		ctx:     subCtx,
		cancel:  cancel,
		opts:    o,
		handler: h,
	}

	m.mu.Lock()
	if m.closed.Load() {
		m.mu.Unlock()
		cancel()
		return nil, ErrClosed
	}
	t, ok := m.topics[topic]
	if !ok {
		t = &memTopic{groups: map[string]*memGroup{}}
		m.topics[topic] = t
	}
	g, ok := t.groups[group]
	if !ok {
		g = &memGroup{}
		t.groups[group] = g
	}
	g.subs = append(g.subs, sub)
	m.mu.Unlock()

	for i := 0; i < o.Workers; i++ {
		sub.wg.Add(1)
		go sub.work()
	}
	return sub, nil
}

// Shutdown закрывает брокер при остановке DI-контейнера.
func (m *Memory) Shutdown(ctx context.Context) error { return m.Close(ctx) }

// Close закрывает брокер и все подписки.
func (m *Memory) Close(context.Context) error {
	if !m.closed.CompareAndSwap(false, true) {
		return nil
	}
	m.mu.Lock()
	subs := make([]*MemorySubscription, 0, 4)
	for _, t := range m.topics {
		for _, g := range t.groups {
			subs = append(subs, g.subs...)
		}
	}
	m.topics = map[string]*memTopic{}
	m.mu.Unlock()

	for _, s := range subs {
		_ = s.Close()
	}
	return nil
}

// Close закрывает подписку.
func (s *MemorySubscription) Close() error {
	s.once.Do(func() {
		s.cancel()
		s.b.mu.Lock()
		if t, ok := s.b.topics[s.topic]; ok {
			if g, ok := t.groups[s.group]; ok {
				kept := g.subs[:0]
				for _, sub := range g.subs {
					if sub != s {
						kept = append(kept, sub)
					}
				}
				g.subs = kept
				if len(g.subs) == 0 {
					delete(t.groups, s.group)
				}
				if len(t.groups) == 0 {
					delete(s.b.topics, s.topic)
				}
			}
		}
		s.b.mu.Unlock()
	})
	s.wg.Wait()
	return nil
}

func (s *MemorySubscription) work() {
	defer s.wg.Done()
	for {
		select {
		case <-s.ctx.Done():
			return
		case msg := <-s.ch:
			s.process(msg)
		}
	}
}

// process вызывает обработчик, применяет политику повторов и DLQ и шлёт
// события Observer на каждую операцию.
func (s *MemorySubscription) process(msg Message) {
	ctx := s.ctx
	err := s.handle(ctx, msg)

	for err != nil && msg.Attempt < s.opts.MaxRetries {
		waited, ok := s.waitRetry()
		if !ok {
			return
		}
		msg = msg.WithHeader(HeaderAttempt, itoa(msg.Attempt+1))
		msg.Attempt++
		NotifyObservers(ctx, Event{
			Broker:   brokerName,
			Topic:    msg.Topic,
			Group:    s.group,
			Op:       OpRetry,
			Attempt:  msg.Attempt,
			Duration: waited,
			Err:      err,
		})
		err = s.handle(ctx, msg)
	}

	if err != nil && s.opts.DLQTopic != "" {
		dlq := DLQMessage(msg, err)
		dlq.Topic = s.opts.DLQTopic

		start := time.Now()
		pubErr := s.b.publish(context.Background(), []Message{dlq})
		NotifyObservers(ctx, Event{
			Broker:   brokerName,
			Topic:    dlq.Topic,
			Group:    s.group,
			Op:       OpDLQ,
			Attempt:  msg.Attempt,
			Duration: time.Since(start),
			Err:      pubErr,
		})
	}
}

// handle вызывает обработчик и уведомляет Observer о результате.
func (s *MemorySubscription) handle(ctx context.Context, msg Message) error {
	start := time.Now()
	err := s.handler(ctx, msg)
	NotifyObservers(ctx, Event{
		Broker:   brokerName,
		Topic:    msg.Topic,
		Group:    s.group,
		Op:       OpHandle,
		Attempt:  msg.Attempt,
		Duration: time.Since(start),
		Err:      err,
	})
	return err
}

// waitRetry выдерживает паузу перед повтором и возвращает фактически
// выжданое время. Второй результат — false, если подписка закрылась.
func (s *MemorySubscription) waitRetry() (time.Duration, bool) {
	if s.opts.RetryDelay <= 0 {
		return 0, true
	}
	start := time.Now()
	timer := time.NewTimer(s.opts.RetryDelay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return time.Since(start), true
	case <-s.ctx.Done():
		return 0, false
	}
}
