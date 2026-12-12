// Package audit — журнал аудита: события доступа и операций приложения.
//
// Модуль намеренно не импортирует auth: кто такой актор, решает приложение
// через WithActor. Так пакет можно использовать без системы аутентификации,
// и он не создаёт модульный цикл auth ↔ audit.
//
// # Модель
//
// Event — одна запись аудита: время, актор, действие, ресурс, результат,
// идентификатор и IP запроса, произвольные метаданные. Sink — приёмник
// событий: структурный лог, брокер, БД или собственный адаптер приложения.
//
// Logger дополняет событие контекстом (Time, Actor, RequestID, IP, если они
// пусты) и передаёт его в Sink. Дополнение — единственное, что Logger меняет
// в событии; Action, Resource, Result и Metadata остаются как есть.
//
// # Middleware
//
// Middleware пишет одно событие на каждый HTTP-запрос после ответа:
//
//	Action   — "http.request" (см. WithAuditActions);
//	Resource — путь запроса;
//	Result   — success, denied (401/403) или error (остальные 4xx/5xx);
//	Metadata — method и status.
//
// В журнал не попадают тело запроса, заголовки, query и cookie: пароли,
// bearer-токены и содержимое запросов не должны оказаться в аудите.
//
// # Готовые Sink
//
//	NewSlogSink(l)        — событие в log/slog (Info/Warn/Error по Result);
//	NewBrokerSink(pub, t) — JSON-событие в broker.Message с content-type
//	                        application/json.
//
// # Подключение
//
// audit.Enable() регистрирует секцию flecta.audit, *Logger и middleware,
// который web.Server подхватывает автоматически (web.MiddlewareProvider),
// когда Section.Enabled = true. Если аудит включён, но в графе нет ни одного
// Sink и ни одного broker.Publisher, сборка завершается ошибкой: аудит не
// должен молча терять события.
//
// Приложение без DI-сборки создаёт Logger само:
//
//	logger := audit.New(audit.NewSlogSink(slog.Default()), audit.WithActor(actor))
//	router.Use(logger.Middleware(audit.WithSkipPaths("/health", "/metrics")))
//
// Enable и ручное подключение не смешивают: при Enabled = true middleware
// ставится сервером, поэтому повторный router.Use даст две записи на запрос.
package audit

import (
	"context"
	"time"
)

// Значения Event.Result.
const (
	// ResultSuccess — действие выполнено (HTTP 2xx/3xx).
	ResultSuccess = "success"
	// ResultDenied — доступ отклонён (HTTP 401/403).
	ResultDenied = "denied"
	// ResultError — ошибка выполнения (остальные 4xx и 5xx, паника).
	ResultError = "error"
)

const (
	// DefaultAction — Action события middleware, если он не переопределён.
	DefaultAction = "http.request"
	// DefaultTopic — топик брокера по умолчанию для Section.Topic и
	// NewBrokerSink с пустым топиком.
	DefaultTopic = "audit"
)

// Event — одна запись аудита.
//
// Time, Actor, RequestID и IP может заполнить Logger.Log, если они пусты:
// так вызывающему коду не нужно повторять одно и то же в каждом месте.
// Metadata — произвольные безопасные для журнала пары; тела запросов,
// заголовки и секреты сюда класть нельзя.
type Event struct {
	Time       time.Time         `json:"time"`
	Actor      string            `json:"actor"`
	TenantID   string            `json:"tenant_id,omitempty"`
	Action     string            `json:"action"`
	Resource   string            `json:"resource"`
	Result     string            `json:"result"`
	PolicyHash string            `json:"policy_hash,omitempty"`
	RuleID     string            `json:"rule_id,omitempty"`
	Verdict    string            `json:"verdict,omitempty"`
	RequestID  string            `json:"request_id"`
	IP         string            `json:"ip"`
	Metadata   map[string]string `json:"metadata,omitempty"`
}

// Sink — приёмник событий аудита.
//
// Write вызывается синхронно в контексте запроса (middleware) или
// вызывающего кода (Logger.Log). Ошибка означает, что событие не сохранено;
// Logger возвращает её вызывающему, а middleware логирует и не ломает ответ.
type Sink interface {
	Write(ctx context.Context, ev Event) error
}

// SinkFunc адаптирует функцию к Sink.
type SinkFunc func(context.Context, Event) error

// Write реализует Sink.
func (f SinkFunc) Write(ctx context.Context, ev Event) error {
	return f(ctx, ev)
}
