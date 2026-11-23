package metrics

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/baibeicha/flecta/httpc"
)

func TestHTTPCObserver(t *testing.T) {
	reg := NewRegistry()
	obs := httpcObserver{reg: reg}

	obs.Observe(context.Background(), httpc.Event{
		Client: "users", Method: http.MethodGet, URL: "http://x/users", Status: 200,
		Duration: 2 * time.Millisecond,
	})
	obs.Observe(context.Background(), httpc.Event{
		Client: "users", Method: http.MethodPost, URL: "http://x/users", Status: 500,
		Duration: time.Millisecond, Err: errors.New("boom"),
	})

	rec := httptest.NewRecorder()
	reg.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := rec.Body.String()

	for _, want := range []string{
		"flecta_http_client_requests_total",
		`client="users"`,
		`status="ok"`,
		`status="error"`,
		"flecta_http_client_request_duration_seconds",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q in:\n%s", want, body)
		}
	}
}
