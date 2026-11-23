package metrics

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/baibeicha/flecta/cache"
)

func TestCacheObserver(t *testing.T) {
	reg := NewRegistry()
	obs := cacheObserver{reg: reg}

	obs.Observe(context.Background(), cache.Event{Op: "get", Namespace: "users", Result: "hit"})
	obs.Observe(context.Background(), cache.Event{Op: "get", Namespace: "users", Result: "miss"})
	obs.Observe(context.Background(), cache.Event{Op: "load", Namespace: "users", Duration: 3 * time.Millisecond})

	rec := httptest.NewRecorder()
	reg.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := rec.Body.String()

	for _, want := range []string{
		"flecta_cache_requests_total",
		`namespace="users"`,
		`result="hit"`,
		`result="miss"`,
		"flecta_cache_load_duration_seconds",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q in:\n%s", want, body)
		}
	}
}

func TestCacheObserverNilRegistry(t *testing.T) {
	var obs cacheObserver
	obs.Observe(context.Background(), cache.Event{Op: "get"})
}
