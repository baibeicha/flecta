package sse_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/baibeicha/flecta/web"
	"github.com/baibeicha/flecta/web/sse"
)

func TestSendJSONWithDuration(t *testing.T) {
	type payload struct {
		Latency time.Duration `json:"latency"`
	}
	r := web.NewRouter()
	r.GET("/duration", func(ctx context.Context) error {
		return sse.Stream(ctx, func(_ context.Context, w *sse.Writer) error {
			return w.SendJSON("tick", payload{Latency: 12 * time.Millisecond})
		})
	})
	if err := r.FreezeDefault(); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/duration", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"latency":12000000`) {
		t.Fatalf("expected serialized nanosecond latency in SSE output, got:\n%s", rec.Body.String())
	}
}
