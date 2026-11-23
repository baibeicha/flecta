package audit

import (
	"context"
	"sync"
)

// captureSink — потокобезопасный Sink для тестов: копит события и умеет
// возвращать заранее заданную ошибку.
type captureSink struct {
	mu     sync.Mutex
	events []Event
	err    error
}

// Write реализует Sink.
func (s *captureSink) Write(_ context.Context, ev Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, ev)
	return s.err
}

// got возвращает копию накопленных событий.
func (s *captureSink) got() []Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Event(nil), s.events...)
}

// len возвращает число записанных событий.
func (s *captureSink) len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.events)
}

// last возвращает последнее событие; вызывать при len > 0.
func (s *captureSink) last() Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.events[len(s.events)-1]
}
