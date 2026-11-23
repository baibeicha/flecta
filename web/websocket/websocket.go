// Package websocket — WebSocket-хендлеры для flecta/web.
//
// Тонкая обёртка над github.com/coder/websocket: Handle принимает соединение
// внутри обычного web-хендлера func(context.Context) error, а Conn даёт
// минимальный набор Read/Write/Close.
package websocket

import (
	"context"
	"net/http"

	coderws "github.com/coder/websocket"

	"github.com/baibeicha/flecta/web"
)

// MessageType — тип сообщения (MessageText или MessageBinary).
type MessageType = coderws.MessageType

// StatusCode — код закрытия WebSocket.
type StatusCode = coderws.StatusCode

// Типы сообщений.
const (
	MessageText   = coderws.MessageText
	MessageBinary = coderws.MessageBinary
)

// Коды закрытия, нужные прикладному коду.
const (
	StatusNormalClosure   = coderws.StatusNormalClosure
	StatusGoingAway       = coderws.StatusGoingAway
	StatusPolicyViolation = coderws.StatusPolicyViolation
	StatusInternalError   = coderws.StatusInternalError
)

// CloseStatus возвращает код закрытия из ошибки Read/Write; -1, если ошибка
// не о закрытии соединения.
func CloseStatus(err error) StatusCode { return coderws.CloseStatus(err) }

// Handle принимает WebSocket-соединение текущего запроса и вызывает fn.
//
// Вызывается из обычного web-хендлера:
//
//	r.GET("/ws", func(ctx context.Context) error {
//		return websocket.Handle(ctx, func(ctx context.Context, c *websocket.Conn) error {
//			typ, data, err := c.Read(ctx)
//			if err != nil {
//				return err
//			}
//			return c.Write(ctx, typ, data)
//		})
//	})
//
// Соединение принимается через coder/websocket.Accept с проверкой Origin по
// умолчанию: запросы с чужого Origin отклоняются. Если fn вернула ошибку,
// соединение закрывается кодом StatusInternalError, а ошибка возвращается
// хендлеру (ответ уже занят upgrade'ом, поэтому диспетчер его не перепишет).
// Штатное закрытие клиентом (StatusNormalClosure, StatusGoingAway) ошибкой
// не считается.
func Handle(ctx context.Context, fn func(context.Context, *Conn) error) error {
	req := web.Request(ctx)
	w := web.Response(ctx)
	if req == nil || w == nil {
		return web.StatusError(http.StatusInternalServerError, "websocket: no request context")
	}

	cs, err := coderws.Accept(w, req, nil)
	if err != nil {
		// Accept уже записал HTTP-ответ.
		return err
	}
	defer func() {
		if p := recover(); p != nil {
			_ = cs.Close(StatusInternalError, "internal error")
			panic(p)
		}
	}()

	c := &Conn{ws: cs}
	if err := fn(ctx, c); err != nil {
		if isNormalClose(err) {
			_ = cs.CloseNow()
			return nil
		}
		_ = cs.Close(StatusInternalError, "internal error")
		return err
	}
	_ = cs.Close(StatusNormalClosure, "")
	return nil
}

// isNormalClose сообщает, что клиент закрыл соединение штатно.
func isNormalClose(err error) bool {
	switch coderws.CloseStatus(err) {
	case StatusNormalClosure, StatusGoingAway:
		return true
	}
	return false
}

// Conn — WebSocket-соединение внутри хендлера.
type Conn struct {
	ws *coderws.Conn
}

// Read читает одно сообщение целиком.
func (c *Conn) Read(ctx context.Context) (MessageType, []byte, error) {
	return c.ws.Read(ctx)
}

// Write отправляет одно сообщение.
func (c *Conn) Write(ctx context.Context, typ MessageType, p []byte) error {
	return c.ws.Write(ctx, typ, p)
}

// Close выполняет close-хендшейк с кодом и причиной.
func (c *Conn) Close(code StatusCode, reason string) error {
	return c.ws.Close(code, reason)
}

// Underlying отдаёт исходное соединение coder/websocket — для настроек,
// которых нет в обёртке (SetReadLimit, Ping и т.п.).
func (c *Conn) Underlying() *coderws.Conn { return c.ws }
