package grpc

import (
	"context"
	"strings"

	"github.com/baibeicha/flecta/web/metrics"
)

const (
	// metricsRequestsName — counter gRPC-вызовов.
	metricsRequestsName = "flecta_grpc_requests_total"
	metricsRequestsHelp = "Total number of gRPC calls."

	// metricsDurationName — histogram длительности gRPC-вызова.
	metricsDurationName = "flecta_grpc_request_duration_seconds"
	metricsDurationHelp = "gRPC call duration in seconds."
)

// MetricsObserver возвращает Observer, который пишет метрики gRPC-вызовов в
// реестр web/metrics:
//
//	flecta_grpc_requests_total{service,method,code}          counter
//	flecta_grpc_request_duration_seconds{service,method}     histogram
//
// service и method выделяются из Event.Method ("/package.Service/Method"),
// code — status.Code результата в виде строки ("OK", "InvalidArgument", ...).
// Длительность пишется в тех же границах histogram, что и у HTTP-метрик
// (0.005 … 5 c, +Inf).
//
// Наблюдатель получает и серверные, и клиентские события, поэтому один
// вызов, сделанный через Manager к этому же процессу, учитывается дважды —
// как исходящий и как входящий. Разделять направления метрика не умеет: если
// это важно, зарегистрируйте собственный Observer.
//
// nil-реестр даёт no-op наблюдатель, поэтому результат можно передавать в
// RegisterObserver без проверок.
func MetricsObserver(reg *metrics.Registry) Observer {
	if reg == nil {
		return ObserverFunc(func(context.Context, Event) {})
	}
	return ObserverFunc(func(_ context.Context, ev Event) {
		service, method := splitFullMethod(ev.Method)
		reg.Inc(metricsRequestsName, metricsRequestsHelp, map[string]string{
			"service": service,
			"method":  method,
			"code":    ev.Code.String(),
		})
		reg.Observe(metricsDurationName, metricsDurationHelp, map[string]string{
			"service": service,
			"method":  method,
		}, ev.Duration)
	})
}

// splitFullMethod разбирает полное имя метода gRPC "/package.Service/Method"
// на сервис и метод. Ведущий "/" отбрасывается; если второго сегмента нет,
// вся строка считается сервисом, а метод остаётся пустым.
func splitFullMethod(full string) (service, method string) {
	name := strings.TrimPrefix(full, "/")
	if i := strings.IndexByte(name, '/'); i >= 0 {
		return name[:i], name[i+1:]
	}
	return name, ""
}
