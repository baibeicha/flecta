package audit

import (
	"errors"
	"net/http"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/broker"
	"github.com/baibeicha/flecta/web"
)

// Section — секция конфига flecta.audit.
type Section struct {
	// Enabled включает автоматический аудит HTTP-запросов: web.Server
	// подхватывает middleware Logger, а события пишутся в выбранный Sink.
	// По умолчанию выключено: аудит — осознанное решение приложения.
	Enabled bool `json:"enabled" default:"false"`

	// Topic — тема брокера, в которую пишет автоматический BrokerSink,
	// когда в графе есть broker.Publisher, а явный Sink не зарегистрирован.
	// Пустое значение означает DefaultTopic ("audit").
	Topic string `json:"topic" default:"audit"`

	// SkipPaths — точные пути, которые не аудируются (health, metrics).
	SkipPaths []string `json:"skip_paths"`
}

type moduleKey struct{}

// Module возвращает stateless-бандл модуля аудита (секция flecta.audit, *Logger и
// middlewareProvider) для передачи в flecta.New без глобального состояния.
func Module() flecta.Component {
	return flecta.Module(
		flecta.Config[Section](flecta.Path("audit")),
		flecta.Of(newLogger),
		flecta.Of(newMiddlewareProvider),
	)
}

// Enable регистрирует модуль в приложении: секцию конфига flecta.audit,
// *Logger и middleware, который web.Server подхватывает автоматически
// (web.MiddlewareProvider). Идемпотентен до вызова flecta.ResetRegistry.
//
// Sink берётся из графа: приложение регистрирует свой приёмник как компонент
// (например, flecta.Value[Sink](audit.NewSlogSink(logger))). Если явных Sink
// нет, но есть broker.Publisher, автоматически создаётся BrokerSink с
// Section.Topic. Если Section.Enabled = true, а сохранять события некуда,
// сборка завершается ошибкой: включённый аудит не должен молча терять
// записи.
//
// Logger, созданный Enable, не знает актора: WithActor — опция New. Если
// актор нужен (principal, subject JWT), создайте Logger сами и поставьте его
// middleware после auth вручную, оставив Section.Enabled = false — иначе
// запросы будут записаны дважды.
//
// Пакет не импортирует auth: приложение само решает, откуда брать актора.
func Enable() {
	flecta.UseOnce(moduleKey{}, Module())
}

// newLogger собирает Logger из приёмников графа.
//
// Приоритет: явные Sink приложения, затем брокерские приёмники по числу
// зарегистрированных publisher'ов. Явные Sink перекрывают брокер, чтобы
// приложение могло выбрать хранилище аудита, не отключая брокер.
func newLogger(cfg *Section, sinks []Sink, publishers []broker.Publisher) (*Logger, error) {
	if cfg == nil {
		cfg = &Section{}
	}

	selected := make([]Sink, 0, len(sinks)+len(publishers))
	selected = append(selected, sinks...)
	if len(selected) == 0 {
		for _, pub := range publishers {
			selected = append(selected, NewBrokerSink(pub, cfg.Topic))
		}
	}
	if len(selected) == 0 && cfg.Enabled {
		return nil, errors.New("audit: enabled, but no Sink or broker.Publisher is registered")
	}
	return New(joinSinks(selected)), nil
}

// middlewareProvider ставит middleware аудита в цепочку web.Server.
type middlewareProvider struct {
	logger *Logger
	cfg    *Section
}

// newMiddlewareProvider создаёт провайдер middleware из графа.
func newMiddlewareProvider(l *Logger, cfg *Section) *middlewareProvider {
	if cfg == nil {
		cfg = &Section{}
	}
	return &middlewareProvider{logger: l, cfg: cfg}
}

// Middleware реализует web.MiddlewareProvider. При Enabled = false (или без
// Logger) возвращает пропускающее middleware: сервер ставит его в цепочку,
// но запросы оно не трогает.
func (p *middlewareProvider) Middleware() web.Middleware {
	if p == nil || p.logger == nil || p.cfg == nil || !p.cfg.Enabled {
		return passThrough
	}
	return p.logger.Middleware(WithSkipPaths(p.cfg.SkipPaths...))
}

// MiddlewarePriority ставит аудит после трассировки (15) и rate limit (20),
// но до auth: иначе ответы 401/403, которые формирует auth, не попадут в
// журнал. Провайдеры без MiddlewareAfterAuth сервер вставляет перед MWAuth.
func (p *middlewareProvider) MiddlewarePriority() int { return 25 }

// passThrough — middleware, не меняющее запрос.
func passThrough(next http.Handler) http.Handler { return next }

var _ web.MiddlewareProvider = (*middlewareProvider)(nil)
