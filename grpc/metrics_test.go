package grpc_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	fgrpc "github.com/baibeicha/flecta/grpc"
	"github.com/baibeicha/flecta/web/metrics"
	"google.golang.org/grpc/codes"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// scrape снимает экспозицию реестра тем же Handler, что отдаётся по /metrics.
func scrape(t *testing.T, reg *metrics.Registry) string {
	t.Helper()
	rec := httptest.NewRecorder()
	reg.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("scrape status = %d", rec.Code)
	}
	return rec.Body.String()
}

func TestMetricsObserver(t *testing.T) {
	fgrpc.ResetObservers()
	t.Cleanup(fgrpc.ResetObservers)

	reg := metrics.NewRegistry()
	fgrpc.RegisterObserver(fgrpc.MetricsObserver(reg))
	// nil-реестр даёт no-op наблюдатель: регистрация не должна паниковать.
	fgrpc.RegisterObserver(fgrpc.MetricsObserver(nil))

	desc := echoDesc(echoMethod("Fail", func(context.Context, *emptypb.Empty) (*wrapperspb.StringValue, error) {
		return nil, status.Error(codes.InvalidArgument, "bad")
	}))
	c := newContainer(t, descRoutable{desc: desc, impl: struct{}{}})
	srv := startServer(t, c, &fgrpc.Section{Addr: "127.0.0.1:0", Insecure: true, Health: true}, discardLogger())

	m := newManager(t, map[string]fgrpc.ClientConfig{
		"default": plainClient(srv.Addr(), 2*time.Second),
	})
	conn, err := m.Default()
	if err != nil {
		t.Fatalf("dial: %v", err)
	}

	ctx := context.Background()
	if _, err := healthpb.NewHealthClient(conn).Check(ctx, &healthpb.HealthCheckRequest{}); err != nil {
		t.Fatalf("health check: %v", err)
	}
	if _, err := invoke(ctx, t, conn, "/test.Echo/Fail"); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("fail code = %v, want InvalidArgument (err=%v)", status.Code(err), err)
	}

	body := scrape(t, reg)
	wants := []string{
		"# TYPE flecta_grpc_requests_total counter",
		"# TYPE flecta_grpc_request_duration_seconds histogram",
		// OK-вызов: серверное и клиентское события одного Check.
		`flecta_grpc_requests_total{code="OK",method="Check",service="grpc.health.v1.Health"} 2`,
		// Код ошибки из status.Code.
		`flecta_grpc_requests_total{code="InvalidArgument",method="Fail",service="test.Echo"} 2`,
		`flecta_grpc_request_duration_seconds_count{method="Check",service="grpc.health.v1.Health"} 2`,
	}
	for _, want := range wants {
		if !strings.Contains(body, want) {
			t.Fatalf("metrics exposition has no %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, `service=""`) {
		t.Fatalf("empty service label in exposition:\n%s", body)
	}
}
