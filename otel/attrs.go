package otel

import "go.opentelemetry.io/otel/attribute"

// Имена атрибутов.
//
// HTTP, DB и cache используют «классические» имена OTel-конвенций
// (http.method, db.statement, ...): их без настройки понимают Jaeger, Tempo,
// Grafana и большинство OTLP-бэкендов. Ресурсные атрибуты (service.name,
// service.version) берутся из semconv.
//
// db.system не заполняется: db.Event не содержит диалекта, а выдумывать его
// из имени соединения нельзя — вместо него пишется db.name.
const (
	attrHTTPMethod     = attribute.Key("http.method")
	attrHTTPRoute      = attribute.Key("http.route")
	attrHTTPTarget     = attribute.Key("http.target")
	attrHTTPURL        = attribute.Key("http.url")
	attrHTTPStatusCode = attribute.Key("http.status_code")

	attrDBName      = attribute.Key("db.name")
	attrDBOperation = attribute.Key("db.operation")
	attrDBStatement = attribute.Key("db.statement")

	attrCacheKey       = attribute.Key("cache.key")
	attrCacheNamespace = attribute.Key("cache.namespace")
	attrCacheResult    = attribute.Key("cache.result")
)

// Атрибуты лог-записей. level и message дублируют поля записи (Severity и
// Body): коллекторы и фильтры, читающие только атрибуты, видят те же данные.
// trace_id/span_id — корреляция с трейсом: у Record в otel/log v1.47 нет
// полей trace/span, поэтому она передаётся только атрибутами.
const (
	attrLogLevel   = attribute.Key("level")
	attrLogMessage = attribute.Key("message")
	attrTraceID    = attribute.Key("trace_id")
	attrSpanID     = attribute.Key("span_id")

	// Атрибуты моста web/metrics → OTel-метрики.
	attrMetricName = attribute.Key("metric.name")
	attrMetricType = attribute.Key("metric.type")
)

// Имена spans.
const (
	spanDBQuery   = "db.query"
	spanCache     = "cache"
	cacheOpPrefix = "cache."
)
