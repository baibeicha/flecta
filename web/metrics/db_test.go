package metrics

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/baibeicha/flecta/db"
)

func TestDBObserver(t *testing.T) {
	reg := NewRegistry()
	obs := dbObserver{reg: reg}

	obs.Observe(context.Background(), db.Event{DB: "pg", Op: "query", Duration: 2 * time.Millisecond})
	obs.Observe(context.Background(), db.Event{DB: "pg", Op: "exec", Duration: time.Millisecond, Err: errors.New("boom")})

	rec := httptest.NewRecorder()
	reg.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := rec.Body.String()

	for _, want := range []string{
		"flecta_db_queries_total",
		`db="pg"`,
		`status="ok"`,
		`status="error"`,
		"flecta_db_query_duration_seconds",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q in:\n%s", want, body)
		}
	}
}

func TestDBObserverNilRegistry(t *testing.T) {
	var obs dbObserver
	obs.Observe(context.Background(), db.Event{DB: "x", Op: "query"})
}
