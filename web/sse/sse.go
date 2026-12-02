// Package sse — Server-Sent Events для flecta/web.
package sse

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	jsonv1 "encoding/json"
	jsonv2 "encoding/json/v2"

	"github.com/baibeicha/flecta/web"
)

// Пределы длины полей события: защищают поток от раздувания и позволяют
// приложению отклонять слишком большие значения до записи.
const (
	// MaxEventIDLen — максимальная длина Event.ID в байтах.
	MaxEventIDLen = 256
	// MaxEventNameLen — максимальная длина Event.Name в байтах.
	MaxEventNameLen = 256
	// MaxEventDataLen — максимальный размер Event.Data в байтах.
	MaxEventDataLen = 1 << 20
)

// ErrInvalidEvent — событие не может быть записано в поток: CR/LF в ID/Name
// или превышена длина поля.
var ErrInvalidEvent = errors.New("sse: invalid event")

// Event — одно SSE-событие.
type Event struct {
	ID    string
	Name  string
	Data  []byte
	Retry time.Duration
}

// validate проверяет поля события перед записью.
//
// ID и Name не могут содержать CR/LF: перевод строки завершает поле SSE и
// позволяет инжектировать произвольные поля (event:, retry:, data:).
// Ограничения длины защищают поток от неограниченных кадров.
func (e Event) validate() error {
	if strings.ContainsAny(e.ID, "\r\n") {
		return fmt.Errorf("%w: id contains CR or LF", ErrInvalidEvent)
	}
	if len(e.ID) > MaxEventIDLen {
		return fmt.Errorf("%w: id is longer than %d bytes", ErrInvalidEvent, MaxEventIDLen)
	}
	if strings.ContainsAny(e.Name, "\r\n") {
		return fmt.Errorf("%w: name contains CR or LF", ErrInvalidEvent)
	}
	if len(e.Name) > MaxEventNameLen {
		return fmt.Errorf("%w: name is longer than %d bytes", ErrInvalidEvent, MaxEventNameLen)
	}
	if len(e.Data) > MaxEventDataLen {
		return fmt.Errorf("%w: data is larger than %d bytes", ErrInvalidEvent, MaxEventDataLen)
	}
	return nil
}

// normalizeData приводит переводы строк к LF: CRLF и одиночный CR из входных
// данных иначе ломают кадрирование SSE (поле data: заканчивается только LF).
func normalizeData(data []byte) []byte {
	if !bytes.ContainsRune(data, '\r') {
		return data
	}
	return []byte(strings.ReplaceAll(strings.ReplaceAll(string(data), "\r\n", "\n"), "\r", "\n"))
}

// Option настраивает поток.
type Option func(*config)

type config struct {
	heartbeat time.Duration
}

// WithHeartbeat включает комментарий-пingu каждые d.
func WithHeartbeat(d time.Duration) Option {
	return func(c *config) { c.heartbeat = d }
}

// Writer пишет события в поток.
type Writer struct {
	mu sync.Mutex
	w  http.ResponseWriter
}

// Stream переводит ответ в text/event-stream и вызывает fn.
func Stream(ctx context.Context, fn func(context.Context, *Writer) error, opts ...Option) error {
	w := web.Response(ctx)
	if w == nil {
		return web.StatusError(http.StatusInternalServerError, "sse: no response writer")
	}

	cfg := config{}
	for _, o := range opts {
		o(&cfg)
	}

	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}

	sw := &Writer{w: w}

	stop := make(chan struct{})
	var hb sync.WaitGroup
	if cfg.heartbeat > 0 {
		hb.Add(1)
		go func() {
			defer hb.Done()
			t := time.NewTicker(cfg.heartbeat)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-stop:
					return
				case <-t.C:
					_ = sw.Comment("ping")
				}
			}
		}()
	}

	err := fn(ctx, sw)
	close(stop)
	hb.Wait()
	return err
}

// Send пишет событие и сбрасывает буфер.
//
// Событие сначала проверяется: CR/LF в ID/Name и превышение пределов длины
// возвращают ErrInvalidEvent, ничего не записывая в поток. Data
// нормализуется (CRLF/CR → LF) и разбивается на строки data:.
func (w *Writer) Send(e Event) error {
	if err := e.validate(); err != nil {
		return err
	}

	w.mu.Lock()
	defer w.mu.Unlock()

	var b strings.Builder
	if e.ID != "" {
		b.WriteString("id: ")
		b.WriteString(e.ID)
		b.WriteByte('\n')
	}
	if e.Name != "" {
		b.WriteString("event: ")
		b.WriteString(e.Name)
		b.WriteByte('\n')
	}
	if e.Retry > 0 {
		fmt.Fprintf(&b, "retry: %d\n", e.Retry.Milliseconds())
	}
	for _, line := range strings.Split(string(normalizeData(e.Data)), "\n") {
		b.WriteString("data: ")
		b.WriteString(line)
		b.WriteByte('\n')
	}
	b.WriteByte('\n')

	if _, err := io.WriteString(w.w, b.String()); err != nil {
		return err
	}
	if f, ok := w.w.(http.Flusher); ok {
		f.Flush()
	}
	return nil
}

// SendJSON отправляет значение как JSON-событие.
func (w *Writer) SendJSON(name string, v any) error {
	data, err := jsonv2.Marshal(v, jsonv1.FormatDurationAsNano(true))
	if err != nil {
		return err
	}
	return w.Send(Event{Name: name, Data: data})
}

// Comment пишет комментарий (heartbeat, служебные пометки).
func (w *Writer) Comment(text string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, err := io.WriteString(w.w, ": "+text+"\n\n"); err != nil {
		return err
	}
	if f, ok := w.w.(http.Flusher); ok {
		f.Flush()
	}
	return nil
}
