package metrics

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/baibeicha/flecta/broker"
)

// TestBrokerObserverScrape проверяет адаптер broker.Observer: события брокера
// приходят через глобальную регистрацию и попадают в скрейп Prometheus.
func TestBrokerObserverScrape(t *testing.T) {
	reg := NewRegistry()
	broker.RegisterObserver(brokerObserver{reg: reg})

	broker.NotifyObservers(context.Background(), broker.Event{
		Broker:   "kafka",
		Topic:    "orders",
		Op:       broker.OpPublish,
		Duration: 3 * time.Millisecond,
	})
	broker.NotifyObservers(context.Background(), broker.Event{
		Broker:   "kafka",
		Topic:    "orders",
		Group:    "billing",
		Op:       broker.OpHandle,
		Attempt:  2,
		Duration: 40 * time.Millisecond,
		Err:      errors.New("boom"),
	})

	rec := httptest.NewRecorder()
	reg.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != contentType {
		t.Fatalf("content type = %q, want %q", got, contentType)
	}
	body := rec.Body.String()

	for _, want := range []string{
		"# TYPE flecta_broker_operations_total counter",
		`flecta_broker_operations_total{broker="kafka",op="publish",result="ok",topic="orders"} 1`,
		`flecta_broker_operations_total{broker="kafka",op="handle",result="error",topic="orders"} 1`,
		"# TYPE flecta_broker_operation_duration_seconds histogram",
		`flecta_broker_operation_duration_seconds_bucket{broker="kafka",op="publish",topic="orders",le="0.005"} 1`,
		`flecta_broker_operation_duration_seconds_bucket{broker="kafka",op="publish",topic="orders",le="+Inf"} 1`,
		`flecta_broker_operation_duration_seconds_sum{broker="kafka",op="publish",topic="orders"} 0.003`,
		`flecta_broker_operation_duration_seconds_count{broker="kafka",op="publish",topic="orders"} 1`,
		// 40 мс не попадает в границу 0.025.
		`flecta_broker_operation_duration_seconds_bucket{broker="kafka",op="handle",topic="orders",le="0.025"} 0`,
		`flecta_broker_operation_duration_seconds_bucket{broker="kafka",op="handle",topic="orders",le="0.05"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q in:\n%s", want, body)
		}
	}
}

// TestBrokerObserverNilRegistry проверяет, что адаптер без реестра ничего не
// делает.
func TestBrokerObserverNilRegistry(t *testing.T) {
	var obs brokerObserver
	obs.Observe(context.Background(), broker.Event{Broker: "memory", Op: broker.OpPublish})
}
