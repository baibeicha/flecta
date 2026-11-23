package httpc

import (
	"context"
	"net/http"
	"sync"
	"time"
)

// Event — результат одной попытки HTTP-запроса. Наблюдатель получает событие
// на каждую фактическую попытку, включая ретраи.
type Event struct {
	Client   string
	Method   string
	URL      string
	Status   int
	Duration time.Duration
	Err      error
}

// Observer получает события HTTP-клиента. Вызов синхронный.
type Observer interface {
	Observe(ctx context.Context, ev Event)
}

var (
	observerMu sync.RWMutex
	observers  []Observer
)

// RegisterObserver добавляет глобального наблюдателя. nil игнорируется.
func RegisterObserver(o Observer) {
	if o == nil {
		return
	}
	observerMu.Lock()
	observers = append(observers, o)
	observerMu.Unlock()
}

// observe рассылает событие попытки наблюдателям.
func (c *Client) observe(ctx context.Context, req *http.Request, status int, d time.Duration, err error) {
	if req == nil {
		return
	}
	ev := Event{
		Client:   c.name,
		Method:   req.Method,
		URL:      req.URL.String(),
		Status:   status,
		Duration: d,
		Err:      err,
	}

	observerMu.RLock()
	if len(observers) == 0 {
		observerMu.RUnlock()
		return
	}
	list := make([]Observer, len(observers))
	copy(list, observers)
	observerMu.RUnlock()

	for _, o := range list {
		o.Observe(ctx, ev)
	}
}
