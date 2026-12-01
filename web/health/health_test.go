package health_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/baibeicha/flecta/di"
	"github.com/baibeicha/flecta/web"
	"github.com/baibeicha/flecta/web/health"
)

func setup(t *testing.T) (*health.Registry, http.Handler) {
	t.Helper()
	c := di.New()
	provide := func(p di.Provider) {
		t.Helper()
		if err := c.Provide(p); err != nil {
			t.Fatal(err)
		}
	}
	provide(di.Provider{Value: &health.Section{LivePath: "/healthz", ReadyPath: "/readyz"}})
	provide(di.Provider{Ctor: health.NewRegistry})
	provide(di.Provider{Ctor: health.NewController})

	if err := c.Build(context.Background()); err != nil {
		t.Fatal(err)
	}
	reg, err := c.Resolve[*health.Registry]()
	if err != nil {
		t.Fatal(err)
	}
	ctrl, err := c.Resolve[*health.Controller]()
	if err != nil {
		t.Fatal(err)
	}

	r := web.NewRouter()
	ctrl.Routes(r)
	if err := r.FreezeDefault(); err != nil {
		t.Fatal(err)
	}
	return reg, r
}

func get(h http.Handler, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

func TestLiveness(t *testing.T) {
	_, h := setup(t)
	rec := get(h, "/healthz")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"ok"`) {
		t.Fatalf("live: %d %s", rec.Code, rec.Body.String())
	}
}

func TestReadinessWithoutChecks(t *testing.T) {
	_, h := setup(t)
	rec := get(h, "/readyz")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"ok"`) {
		t.Fatalf("ready: %d %s", rec.Code, rec.Body.String())
	}
}

func TestReadinessWithFailingCheck(t *testing.T) {
	reg, h := setup(t)
	reg.Add("db", func(context.Context) error { return errors.New("db is down: postgres://user:pass@host/db") })

	rec := get(h, "/readyz")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("want 503, got %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"status":"unhealthy"`) || !strings.Contains(body, `"failing":["db"]`) {
		t.Fatalf("body: %s", body)
	}
	// Текст ошибки проверки (DSN, хост, пароль) наружу не уходит.
	for _, leak := range []string{"down", "postgres", "pass", "error"} {
		if strings.Contains(body, leak) {
			t.Fatalf("check error detail %q leaked: %s", leak, body)
		}
	}

	// liveness не зависит от проверок
	if live := get(h, "/healthz"); live.Code != 200 {
		t.Fatalf("live: %d", live.Code)
	}
}

func TestReadinessFailingListSorted(t *testing.T) {
	reg, h := setup(t)
	reg.Add("redis", func(context.Context) error { return errors.New("connection refused") })
	reg.Add("db", func(context.Context) error { return errors.New("timeout") })
	reg.Add("ok", func(context.Context) error { return nil })

	rec := get(h, "/readyz")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("want 503, got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"failing":["db","redis"]`) {
		t.Fatalf("body: %s", rec.Body.String())
	}
}

func TestReadinessWithPassingChecks(t *testing.T) {
	reg, h := setup(t)
	reg.Add("db", func(context.Context) error { return nil })
	reg.Add("cache", func(context.Context) error { return nil })

	if rec := get(h, "/readyz"); rec.Code != 200 {
		t.Fatalf("ready: %d %s", rec.Code, rec.Body.String())
	}
}

func TestRegistryResults(t *testing.T) {
	var nilReg *health.Registry
	if res := nilReg.Results(context.Background()); res != nil {
		t.Fatalf("nil registry Results: got %v, want nil", res)
	}

	reg := health.NewRegistry()
	errDB := errors.New("db down")
	reg.Add("zeta", func(context.Context) error { return nil })
	reg.Add("alpha", func(context.Context) error { return errDB })

	results := reg.Results(context.Background())
	if len(results) != 2 {
		t.Fatalf("got %d results, want 2", len(results))
	}
	if results[0].Name != "alpha" || !errors.Is(results[0].Err, errDB) {
		t.Fatalf("results[0] = %+v, want alpha with errDB", results[0])
	}
	if results[1].Name != "zeta" || results[1].Err != nil {
		t.Fatalf("results[1] = %+v, want zeta healthy", results[1])
	}
}
