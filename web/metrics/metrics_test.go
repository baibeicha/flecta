package metrics_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/baibeicha/flecta/config"
	"github.com/baibeicha/flecta/di"
	"github.com/baibeicha/flecta/web"
	"github.com/baibeicha/flecta/web/metrics"
)

const wantContentType = "text/plain; version=0.0.4; charset=utf-8"

// scrape выполняет GET /metrics через handler реестра.
func scrape(t *testing.T, h http.Handler) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	return rec
}

// scrapeBody возвращает тело экспозиции реестра.
func scrapeBody(t *testing.T, reg *metrics.Registry) string {
	t.Helper()
	return scrape(t, reg.Handler()).Body.String()
}

func mustContain(t *testing.T, body, want string) {
	t.Helper()
	if !strings.Contains(body, want) {
		t.Fatalf("exposition does not contain %q\n--- body ---\n%s", want, body)
	}
}

// sampleLine возвращает строку сэмпла (не HELP/TYPE) для имени метрики.
func sampleLine(t *testing.T, body, name string) string {
	t.Helper()
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, name+" ") {
			return line
		}
	}
	t.Fatalf("no sample line for %q\n--- body ---\n%s", name, body)
	return ""
}

// countSamples считает строки сэмплов метрики с лейблами (не HELP/TYPE).
func countSamples(body, name string) int {
	n := 0
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, name+"{") {
			n++
		}
	}
	return n
}

// familyOrder возвращает имена метрик в порядке их вывода.
func familyOrder(body string) []string {
	var names []string
	for _, line := range strings.Split(body, "\n") {
		name, ok := strings.CutPrefix(line, "# TYPE ")
		if !ok {
			continue
		}
		if i := strings.IndexByte(name, ' '); i >= 0 {
			name = name[:i]
		}
		names = append(names, name)
	}
	return names
}

func TestRegistryIncSetObserve(t *testing.T) {
	reg := metrics.NewRegistry()
	// Лейблы передаются в разном порядке: в выводе они должны быть
	// отсортированы по имени.
	reg.Inc("flecta_test_requests_total", "Test counter.", map[string]string{"method": "GET", "code": "200"})
	reg.Inc("flecta_test_requests_total", "Test counter.", map[string]string{"code": "200", "method": "GET"})
	reg.Set("flecta_test_workers", "Test gauge.", nil, 42)
	reg.Observe("flecta_test_latency_seconds", "Test histogram.", map[string]string{"op": "load"}, 30*time.Millisecond)

	body := scrapeBody(t, reg)

	for _, want := range []string{
		"# HELP flecta_test_requests_total Test counter.\n",
		"# TYPE flecta_test_requests_total counter\n",
		`flecta_test_requests_total{code="200",method="GET"} 2`,
		"# HELP flecta_test_workers Test gauge.\n",
		"# TYPE flecta_test_workers gauge\n",
		"flecta_test_workers 42",
		"# HELP flecta_test_latency_seconds Test histogram.\n",
		"# TYPE flecta_test_latency_seconds histogram\n",
		`flecta_test_latency_seconds_bucket{op="load",le="0.005"} 0`,
		`flecta_test_latency_seconds_bucket{op="load",le="0.025"} 0`,
		`flecta_test_latency_seconds_bucket{op="load",le="0.05"} 1`,
		`flecta_test_latency_seconds_bucket{op="load",le="+Inf"} 1`,
		`flecta_test_latency_seconds_sum{op="load"} 0.03`,
		`flecta_test_latency_seconds_count{op="load"} 1`,
	} {
		mustContain(t, body, want)
	}
}

func TestHistogramBucketsCumulative(t *testing.T) {
	reg := metrics.NewRegistry()
	for _, d := range []time.Duration{
		time.Millisecond,
		10 * time.Millisecond,
		100 * time.Millisecond,
		10 * time.Second, // больше последней границы: только +Inf
	} {
		reg.Observe("flecta_test_hist_seconds", "Test histogram.", nil, d)
	}

	body := scrapeBody(t, reg)
	for _, want := range []string{
		`flecta_test_hist_seconds_bucket{le="0.005"} 1`,
		`flecta_test_hist_seconds_bucket{le="0.01"} 2`,
		`flecta_test_hist_seconds_bucket{le="0.025"} 2`,
		`flecta_test_hist_seconds_bucket{le="0.05"} 2`,
		`flecta_test_hist_seconds_bucket{le="0.1"} 3`,
		`flecta_test_hist_seconds_bucket{le="0.25"} 3`,
		`flecta_test_hist_seconds_bucket{le="0.5"} 3`,
		`flecta_test_hist_seconds_bucket{le="1"} 3`,
		`flecta_test_hist_seconds_bucket{le="2.5"} 3`,
		`flecta_test_hist_seconds_bucket{le="5"} 3`,
		`flecta_test_hist_seconds_bucket{le="+Inf"} 4`,
		`flecta_test_hist_seconds_count 4`,
	} {
		mustContain(t, body, want)
	}
}

func TestMiddlewareRecordsRequest(t *testing.T) {
	reg := metrics.NewRegistry()
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	})

	rec := httptest.NewRecorder()
	reg.Middleware()(next).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/users/42", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("middleware changed status: want 200, got %d", rec.Code)
	}
	if rec.Body.String() != "ok" {
		t.Fatalf("middleware changed body: %q", rec.Body.String())
	}

	body := scrapeBody(t, reg)
	// Вне web.Router шаблон маршрута недоступен: путь запроса лейблом не
	// становится, route фиксирован.
	mustContain(t, body, `flecta_http_requests_total{method="GET",route="unmatched",status="200"} 1`)
	mustContain(t, body, `flecta_http_request_duration_seconds_bucket{method="GET",route="unmatched",status="200",le="+Inf"} 1`)
	mustContain(t, body, `flecta_http_request_duration_seconds_count{method="GET",route="unmatched",status="200"} 1`)
}

func TestMiddlewareRecordsErrorStatus(t *testing.T) {
	reg := metrics.NewRegistry()
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	})

	rec := httptest.NewRecorder()
	reg.Middleware()(next).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/orders", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("middleware changed status: want 503, got %d", rec.Code)
	}

	body := scrapeBody(t, reg)
	mustContain(t, body, `flecta_http_requests_total{method="POST",route="unmatched",status="503"} 1`)
}

func TestMiddlewarePanicCountedAs500(t *testing.T) {
	reg := metrics.NewRegistry()
	next := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("boom")
	})

	panicked := false
	func() {
		defer func() {
			if recover() != nil {
				panicked = true
			}
		}()
		reg.Middleware()(next).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/panic", nil))
	}()
	if !panicked {
		t.Fatal("middleware swallowed panic")
	}

	body := scrapeBody(t, reg)
	mustContain(t, body, `flecta_http_requests_total{method="GET",route="unmatched",status="500"} 1`)
}

func TestHandlerContentType(t *testing.T) {
	rec := scrape(t, metrics.NewRegistry().Handler())
	if rec.Code != http.StatusOK {
		t.Fatalf("want 200, got %d", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != wantContentType {
		t.Fatalf("content-type: want %q, got %q", wantContentType, got)
	}
}

func TestRuntimeMetrics(t *testing.T) {
	body := scrapeBody(t, metrics.NewRegistry())
	for _, name := range []string{"go_goroutines", "go_memstats_alloc_bytes"} {
		mustContain(t, body, "# HELP "+name+" ")
		mustContain(t, body, "# TYPE "+name+" gauge\n")

		fields := strings.Fields(sampleLine(t, body, name))
		if len(fields) != 2 {
			t.Fatalf("%s: want 2 fields, got %q", name, fields)
		}
		if _, err := strconv.ParseFloat(fields[1], 64); err != nil {
			t.Fatalf("%s: value %q is not a number: %v", name, fields[1], err)
		}
	}
}

func TestExpositionOrderDeterministic(t *testing.T) {
	reg := metrics.NewRegistry()
	// Порядок добавления намеренно не совпадает с алфавитным.
	reg.Inc("flecta_zzz_total", "Z.", map[string]string{"z": "1", "a": "2"})
	reg.Inc("flecta_zzz_total", "Z.", map[string]string{"b": "1"})
	reg.Inc("flecta_aaa_total", "A.", nil)

	body := scrapeBody(t, reg)
	mustContain(t, body, `flecta_zzz_total{a="2",z="1"} 1`)

	// Метрики выводятся по возрастанию имени.
	aaa := strings.Index(body, "# TYPE flecta_aaa_total ")
	zzz := strings.Index(body, "# TYPE flecta_zzz_total ")
	if aaa < 0 || zzz < 0 || aaa > zzz {
		t.Fatalf("metric families are not sorted: aaa=%d zzz=%d", aaa, zzz)
	}

	// Серии внутри метрики — по набору лейблов.
	a := strings.Index(body, `flecta_zzz_total{a="2",z="1"}`)
	b := strings.Index(body, `flecta_zzz_total{b="1"}`)
	if a < 0 || b < 0 || a > b {
		t.Fatalf("series are not sorted by labels: a=%d b=%d", a, b)
	}

	order := familyOrder(body)
	if len(order) == 0 {
		t.Fatal("no families in exposition")
	}
	for i := 0; i < 10; i++ {
		again := familyOrder(scrapeBody(t, reg))
		if !slices.Equal(order, again) {
			t.Fatalf("family order changed on scrape %d:\nfirst: %v\nagain: %v", i+1, order, again)
		}
	}
}

func TestLabelValuesEscaped(t *testing.T) {
	reg := metrics.NewRegistry()
	reg.Inc("flecta_test_escaped_total", "Escaped label.", map[string]string{"path": "a\"b\\c\nd"})
	reg.Set("flecta_test_help_gauge", "first line\nsecond line", nil, 1)

	body := scrapeBody(t, reg)
	mustContain(t, body, `flecta_test_escaped_total{path="a\"b\\c\nd"} 1`)
	mustContain(t, body, `# HELP flecta_test_help_gauge first line\nsecond line`)
}

func TestEndpointRoutesServesMetrics(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  *metrics.Section
	}{
		{name: "empty path", cfg: &metrics.Section{Enabled: true}},
		{name: "explicit enabled", cfg: &metrics.Section{Path: "/metrics", Enabled: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg := metrics.NewRegistry()
			reg.Set("flecta_test_up", "Up.", nil, 1)

			e, err := metrics.New(reg, tc.cfg)
			if err != nil {
				t.Fatalf("New: %v", err)
			}

			r := web.NewRouter()
			e.Routes(r)
			if err := r.FreezeDefault(); err != nil {
				t.Fatalf("FreezeDefault: %v", err)
			}

			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))

			if rec.Code != http.StatusOK {
				t.Fatalf("GET /metrics: want 200, got %d", rec.Code)
			}
			if got := rec.Header().Get("Content-Type"); got != wantContentType {
				t.Fatalf("content-type: want %q, got %q", wantContentType, got)
			}
			mustContain(t, rec.Body.String(), "flecta_test_up 1")
			mustContain(t, rec.Body.String(), "go_goroutines")
		})
	}
}

func TestEndpointDisabled(t *testing.T) {
	// nil-конфиг: экспозиция выключена по умолчанию.
	for name, cfg := range map[string]*metrics.Section{
		"nil config":     nil,
		"empty section":  {},
		"explicit false": {Path: "/metrics", Enabled: false},
	} {
		e, err := metrics.New(metrics.NewRegistry(), cfg)
		if err != nil {
			t.Fatalf("%s: New: %v", name, err)
		}

		r := web.NewRouter()
		e.Routes(r)
		if err := r.FreezeDefault(); err != nil {
			t.Fatalf("%s: FreezeDefault: %v", name, err)
		}

		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s: disabled endpoint must not register a route: got %d", name, rec.Code)
		}
	}
}

func TestNewConfigErrors(t *testing.T) {
	if _, err := metrics.New(nil, nil); !errors.Is(err, metrics.ErrNilRegistry) {
		t.Fatalf("want ErrNilRegistry, got %v", err)
	}
	if _, err := metrics.New(metrics.NewRegistry(), &metrics.Section{Path: "metrics", Enabled: true}); !errors.Is(err, metrics.ErrInvalidPath) {
		t.Fatalf("want ErrInvalidPath, got %v", err)
	}
}

func TestEndpointFromContainer(t *testing.T) {
	c := di.New()
	provide := func(p di.Provider) {
		t.Helper()
		if err := c.Provide(p); err != nil {
			t.Fatalf("provide: %v", err)
		}
	}
	provide(di.Provider{Value: &metrics.Section{Enabled: true}})
	provide(di.Provider{Ctor: metrics.NewRegistry})
	provide(di.Provider{Ctor: metrics.New})

	if err := c.Build(context.Background()); err != nil {
		t.Fatalf("build: %v", err)
	}
	reg, err := c.Resolve[*metrics.Registry]()
	if err != nil {
		t.Fatalf("resolve registry: %v", err)
	}
	e, err := c.Resolve[*metrics.Endpoint]()
	if err != nil {
		t.Fatalf("resolve endpoint: %v", err)
	}

	// Endpoint и middleware должны видеть один и тот же реестр.
	reg.Inc("flecta_test_container_total", "Container.", nil)

	r := web.NewRouter()
	e.Routes(r)
	if err := r.FreezeDefault(); err != nil {
		t.Fatalf("FreezeDefault: %v", err)
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /metrics: want 200, got %d", rec.Code)
	}
	mustContain(t, rec.Body.String(), "flecta_test_container_total 1")
}

func TestNilRegistrySafe(t *testing.T) {
	var reg *metrics.Registry

	// Экспозиция без реестра содержит хотя бы runtime-метрики.
	mustContain(t, scrape(t, reg.Handler()).Body.String(), "go_goroutines")

	// Методы реестра на nil-получателе не паникуют.
	reg.Inc("flecta_test_total", "Test.", nil)
	reg.Set("flecta_test_gauge", "Test.", nil, 1)
	reg.Observe("flecta_test_seconds", "Test.", nil, time.Second)

	rec := httptest.NewRecorder()
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	reg.Middleware()(next).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("nil registry middleware changed status: %d", rec.Code)
	}
}
func TestMiddlewareUsesRoutePattern(t *testing.T) {
	reg := metrics.NewRegistry()

	r := web.NewRouter()
	r.RegisterMiddleware("metrics", reg.Middleware())
	r.GET("/users/{id}", func(context.Context) (map[string]string, error) {
		return map[string]string{"id": "1"}, nil
	})
	if err := r.FreezeDefault(); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/users/42", nil))

	scrape := httptest.NewRecorder()
	reg.Handler().ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := scrape.Body.String()

	if !strings.Contains(body, `route="/users/{id}"`) {
		t.Fatalf("template route missing:\n%s", body)
	}
	if strings.Contains(body, `route="/users/42"`) {
		t.Fatalf("raw path must not be used when pattern is available:\n%s", body)
	}
}

func TestMiddlewareUnmatchedRoute(t *testing.T) {
	reg := metrics.NewRegistry()

	r := web.NewRouter()
	r.RegisterMiddleware("metrics", reg.Middleware())
	r.GET("/users/{id}", func(context.Context) (map[string]string, error) {
		return map[string]string{"id": "1"}, nil
	})
	if err := r.FreezeDefault(); err != nil {
		t.Fatal(err)
	}

	// 404: шаблона нет, путь запроса не должен стать лейблом. 1001 разный
	// путь не создаёт 1001 серию.
	for i := 0; i < 1001; i++ {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/no/such/secret-path-%d", i), nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("404 request: want 404, got %d", rec.Code)
		}
	}

	// 405: метод не разрешён, шаблон в контекст не кладётся.
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/users/42", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("405 request: want 405, got %d", rec.Code)
	}

	body := scrapeBody(t, reg)
	mustContain(t, body, `flecta_http_requests_total{method="GET",route="unmatched",status="404"} 1001`)
	mustContain(t, body, `flecta_http_requests_total{method="POST",route="unmatched",status="405"} 1`)
	if got := countSamples(body, "flecta_http_requests_total"); got != 2 {
		t.Fatalf("unmatched requests created %d series, want 2 (404 + 405)", got)
	}
	for _, leaked := range []string{"/no/such/secret-path-1000", "/users/42"} {
		if strings.Contains(body, leaked) {
			t.Fatalf("raw path %q leaked into route label", leaked)
		}
	}
}

func TestSeriesCardinalityLimit(t *testing.T) {
	const (
		name = "flecta_http_requests_total"
		help = "Test counter."
	)
	reg := metrics.NewRegistry()

	incRoute := func(route string) {
		reg.Inc(name, help, map[string]string{
			"method": "GET",
			"route":  route,
			"status": "200",
		})
	}

	// 1000 уникальных route — ещё отдельные серии, 1001-й уходит в "other".
	for i := 0; i < 1000; i++ {
		incRoute(fmt.Sprintf("/route-%d", i))
	}
	incRoute("/route-1000")

	body := scrapeBody(t, reg)
	if got := countSamples(body, name); got != 1001 {
		t.Fatalf("series after 1001 routes = %d, want 1001 (1000 real + other)", got)
	}
	mustContain(t, body, `flecta_http_requests_total{method="GET",route="other",status="200"} 1`)

	// Остальные уникальные пути не создают новых серий: память не растёт.
	for i := 1001; i < 6000; i++ {
		incRoute(fmt.Sprintf("/route-%d", i))
	}

	body = scrapeBody(t, reg)
	if got := countSamples(body, name); got != 1001 {
		t.Fatalf("series after 6000 routes = %d, want 1001 (cap must hold)", got)
	}
	mustContain(t, body, `flecta_http_requests_total{method="GET",route="other",status="200"} 5000`)
}

func TestSectionMaxSeries(t *testing.T) {
	reg := metrics.NewRegistry()
	if _, err := metrics.New(reg, &metrics.Section{Enabled: true, MaxSeries: 2}); err != nil {
		t.Fatalf("New: %v", err)
	}

	r := web.NewRouter()
	r.RegisterMiddleware("metrics", reg.Middleware())
	for _, route := range []string{"/a", "/b", "/c"} {
		r.GET(route, func(context.Context) (map[string]string, error) {
			return map[string]string{"ok": "1"}, nil
		})
	}
	if err := r.FreezeDefault(); err != nil {
		t.Fatal(err)
	}
	for _, route := range []string{"/a", "/b", "/c"} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, route, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: want 200, got %d", route, rec.Code)
		}
	}

	body := scrapeBody(t, reg)
	const name = "flecta_http_requests_total"
	if got := countSamples(body, name); got != 3 {
		t.Fatalf("series with max_series=2 = %d, want 3 (2 real + other)", got)
	}
	mustContain(t, body, `flecta_http_requests_total{method="GET",route="other",status="200"} 1`)
}

func TestSectionConfigDefaultDisabled(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte(`{"flecta":{"metrics":{}}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	l := config.New(config.WithFile(path))
	if err := l.Register(config.Section{Path: "flecta.metrics", Type: reflect.TypeFor[metrics.Section]()}); err != nil {
		t.Fatalf("register: %v", err)
	}
	if err := l.Load(context.Background()); err != nil {
		t.Fatalf("load: %v", err)
	}
	v, ok := l.Value(reflect.TypeFor[metrics.Section]())
	if !ok {
		t.Fatal("section not decoded")
	}
	cfg := v.(*metrics.Section)
	if cfg.Enabled {
		t.Fatal("metrics.enabled must default to false")
	}
	if cfg.Path != "/metrics" {
		t.Fatalf("path = %q, want /metrics", cfg.Path)
	}
	if cfg.MaxSeries != 1000 {
		t.Fatalf("max_series = %d, want 1000", cfg.MaxSeries)
	}
}

func TestEndpointGuard(t *testing.T) {
	newEndpoint := func(t *testing.T, sec *metrics.Section) http.Handler {
		t.Helper()
		ep, err := metrics.New(metrics.NewRegistry(), sec)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		r := web.NewRouter()
		ep.Routes(r)
		if err := r.FreezeDefault(); err != nil {
			t.Fatalf("freeze: %v", err)
		}
		return r
	}

	t.Run("token", func(t *testing.T) {
		h := newEndpoint(t, &metrics.Section{Enabled: true, Token: config.Secret("secret-token")})
		for _, tc := range []struct {
			name   string
			header map[string]string
			want   int
		}{
			{"missing", nil, http.StatusForbidden},
			{"wrong", map[string]string{"X-Metrics-Token": "nope"}, http.StatusForbidden},
			{"header", map[string]string{"X-Metrics-Token": "secret-token"}, http.StatusOK},
			{"bearer", map[string]string{"Authorization": "Bearer secret-token"}, http.StatusOK},
		} {
			req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
			req.RemoteAddr = "198.51.100.10:1234"
			for k, v := range tc.header {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("%s: status %d, want %d", tc.name, rec.Code, tc.want)
			}
		}
	})

	t.Run("cidr", func(t *testing.T) {
		h := newEndpoint(t, &metrics.Section{Enabled: true, AllowCIDR: []string{"192.0.2.0/24"}})
		for _, tc := range []struct {
			remote string
			want   int
		}{
			{"192.0.2.7:1", http.StatusOK},
			{"198.51.100.7:1", http.StatusForbidden},
		} {
			req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
			req.RemoteAddr = tc.remote
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("%s: status %d, want %d", tc.remote, rec.Code, tc.want)
			}
		}
	})
}
