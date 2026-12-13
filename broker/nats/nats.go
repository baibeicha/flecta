// Package nats — драйвер NATS JetStream для flecta/broker.
//
// Драйвер реализует broker.Broker поверх JetStream:
//
//	b, err := nats.New(ctx, &nats.Section{
//		URL:      "nats://localhost:4222",
//		Stream:   "FLECTA",
//		Subjects: []string{"orders.>"},
//	})
//	if err != nil {
//		return err
//	}
//	defer b.Close(ctx)
//	if err := b.Publish(ctx, broker.Message{Topic: "orders.created", Body: body}); err != nil {
//		return err
//	}
//	sub, err := b.Subscribe(ctx, "orders.created", "billing", handler,
//		broker.MaxRetries(5), broker.WithDLQ("orders.dead"))
//
// Устройство.
//
// Публикация идёт через JetStream: stream с именем Stream ловит subjects из
// Subjects (к каждому subject добавляется DLQ-двойник <subject><dlq_suffix>;
// для маски ">" двойник не нужен — она уже покрывает DLQ-топики). Если Subjects
// пуст, stream создаётся без subjects, а subjects добавляются лениво — по
// первому Publish/Subscribe для конкретного топика. Так работа с произвольными
// топиками не требует перечислять их в конфиге.
//
// Чтение — pull-консьюмер JetStream (durable name = group, AckExplicit, filter
// subject = topic). Воркеры подписки крутят poll-loop поверх Fetch. Успешная
// обработка подтверждается Ack; ошибка — NakWithDelay, после чего сервер
// доставляет сообщение заново. Когда счётчик доставок (Attempt из заголовка
// flecta-attempt или NumDelivered из метаданных JetStream) достигает
// SubOptions.MaxRetries, сообщение переопубликовывается в DLQ-топик через
// broker.DLQMessage и подтверждается. Заголовок flecta-attempt не доверяется:
// значение больше MaxRetries игнорируется (NumDelivered сервера остаётся
// источником правды).
//
// Для subject'ов, которые сами оканчиваются на DLQSuffix, DLQ не создаётся:
// иначе провал обработчика DLQ порождал бы <subject>.dlq.dlq и так далее.
// Такой провал пишется в лог как инцидент, сообщение подтверждается.
//
// Идемпотентность. Ключ сообщения (Message.Key) уезжает в заголовок
// flecta-key и одновременно становится Nats-Msg-Id (с префиксом топика).
// JetStream дедуплицирует повторы с тем же MsgId в пределах duplicate window,
// поэтому повторная публикация с тем же ключом не создаёт вторую копию.
//
// Для использования через DI вызовите Enable — он регистрирует секцию
// flecta.nats и компонент *Broker:
//
//	nats.Enable()
//	app := flecta.New()
//	if err := app.Build(ctx); err != nil { ... }
//	b, err := di.Resolve[*nats.Broker](app.Container())
//
// Enable идемпотентен: повторные вызовы ничего не регистрируют заново.
package nats

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	neturl "net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/broker"
	"github.com/baibeicha/flecta/config"
	natsc "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

const (
	// DefaultURL — адрес NATS по умолчанию.
	DefaultURL = "nats://localhost:4222"
	// DefaultStream — имя stream по умолчанию.
	DefaultStream = "FLECTA"
	// DefaultDLQSuffix — суффикс DLQ-топика по умолчанию.
	DefaultDLQSuffix = ".dlq"
	// DefaultRetries — число повторов до DLQ по умолчанию.
	DefaultRetries = 3
	// DefaultRetryDelay — пауза перед повтором по умолчанию.
	DefaultRetryDelay = time.Second
	// DefaultMaxAge — срок хранения сообщений в stream по умолчанию.
	DefaultMaxAge = 168 * time.Hour

	// connectTimeout — таймаут установки соединения и запросов JetStream API.
	connectTimeout = 5 * time.Second
	// drainTimeout — сколько клиент ждёт завершения Drain.
	drainTimeout = 5 * time.Second
	// ackWait — сколько сервер ждёт Ack, прежде чем доставить сообщение снова.
	ackWait = 30 * time.Second
	// pollWait — длительность одного Fetch-запроса в poll-loop.
	pollWait = 500 * time.Millisecond
	// pollBackoff — пауза после ошибки Fetch, чтобы не крутить цикл вхолостую.
	pollBackoff = 250 * time.Millisecond
	// dlqTimeout — таймаут публикации в DLQ.
	dlqTimeout = 5 * time.Second
	// duplicateWindow — окно дедупликации JetStream по Nats-Msg-Id.
	duplicateWindow = 2 * time.Minute
	// minAckPending — нижняя граница MaxAckPending консьюмера.
	minAckPending = 64
	// anonymousPrefix — префикс durable-имени для подписки без группы.
	anonymousPrefix = "flecta-"
	// maxNameLen — ограничение длины имени stream/консьюмера в NATS.
	maxNameLen = 255
)

// brokerName — имя драйвера в событиях broker.Observer.
const brokerName = "nats"

// Section — секция конфига flecta.nats.
//
// Значения по умолчанию проставляет config.Loader по тегам default, поэтому в
// файле конфига секцию можно не указывать целиком. Поля, оставленные нулевыми
// в собранной вручную секции, New трактует так же, как config.Loader:
// URL, Stream, DLQSuffix, RetryDelay и MaxAge заменяются значениями по
// умолчанию, Retries=0 — тремя повторами. Чтобы отключить повторы совсем,
// задайте отрицательное значение Retries или передайте broker.MaxRetries(0)
// в Subscribe.
type Section struct {
	URL        string        `json:"url" default:"nats://localhost:4222"`
	Stream     string        `json:"stream" default:"FLECTA"`
	Subjects   []string      `json:"subjects"`
	DLQSuffix  string        `json:"dlq_suffix" default:".dlq"`
	Retries    int           `json:"retries" default:"3"`
	RetryDelay time.Duration `json:"retry_delay" default:"1s"`
	MaxAge     time.Duration `json:"max_age" default:"168h"`
	TLS        *TLSSection   `json:"tls"`
	CredsFile  string        `json:"creds_file"`
	Token      config.Secret `json:"token"`
	User       string        `json:"user"`
	Password   config.Secret `json:"password"`
}

// TLSSection — параметры TLS-подключения к NATS.
type TLSSection struct {
	Enabled            bool   `json:"enabled"`
	CAFile             string `json:"ca_file"`
	CertFile           string `json:"cert_file"`
	KeyFile            string `json:"key_file"`
	ServerName         string `json:"server_name"`
	InsecureSkipVerify bool   `json:"insecure_skip_verify"`
}

func (t *TLSSection) active() bool {
	return t != nil && (t.Enabled || t.CAFile != "" || t.CertFile != "" || t.KeyFile != "" ||
		t.ServerName != "" || t.InsecureSkipVerify)
}

func (s Section) tlsConfig() (*tls.Config, error) {
	t := s.TLS
	if !t.active() {
		return nil, nil
	}
	conf := &tls.Config{
		MinVersion: tls.VersionTLS12,
		ServerName: t.ServerName,
	}
	if t.InsecureSkipVerify {
		conf.InsecureSkipVerify = true
	}
	if t.CAFile != "" {
		pem, err := os.ReadFile(t.CAFile)
		if err != nil {
			return nil, fmt.Errorf("broker/nats: tls: read ca_file: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, errors.New("broker/nats: tls: invalid ca_file PEM")
		}
		conf.RootCAs = pool
	}
	if (t.CertFile == "") != (t.KeyFile == "") {
		return nil, errors.New("broker/nats: tls: cert_file and key_file must be set together")
	}
	if t.CertFile != "" {
		cert, err := tls.LoadX509KeyPair(t.CertFile, t.KeyFile)
		if err != nil {
			return nil, fmt.Errorf("broker/nats: tls: load key pair: %w", err)
		}
		conf.Certificates = []tls.Certificate{cert}
	}
	return conf, nil
}

func connectOptions(sec *Section) ([]natsc.Option, error) {
	opts := []natsc.Option{
		natsc.Name("flecta-broker/nats"),
		natsc.Timeout(connectTimeout),
		natsc.DrainTimeout(drainTimeout),
		// Переподключение к NATS — штатная ситуация (рестарт сервера), а
		// бесконечные попытки не дают брокеру «умереть» из-за одного разрыва.
		natsc.MaxReconnects(-1),
	}
	if tlsCfg, err := sec.tlsConfig(); err != nil {
		return nil, err
	} else if tlsCfg != nil {
		opts = append(opts, natsc.Secure(tlsCfg))
	}
	if sec.CredsFile != "" {
		opts = append(opts, natsc.UserCredentials(sec.CredsFile))
	}
	if tok := sec.Token.Reveal(); tok != "" {
		opts = append(opts, natsc.Token(tok))
	}
	if sec.User != "" || sec.Password.Reveal() != "" {
		opts = append(opts, natsc.UserInfo(sec.User, sec.Password.Reveal()))
	}
	return opts, nil
}

// Broker — драйвер NATS JetStream.
//
// Broker безопасен для конкурентного использования: Publish, Subscribe и Close
// можно вызывать из нескольких горутин. Close идемпотентен.
type Broker struct {
	nc         *natsc.Conn
	js         jetstream.JetStream
	streamName string
	dlqSuffix  string
	maxAge     time.Duration
	retries    int
	retryDelay time.Duration

	// subjMu защищает список subjects, которые, как известно брокеру, уже
	// включены в stream. Один и тот же мьютекс сериализует UpdateStream.
	subjMu   sync.Mutex
	subjects []string

	subsMu sync.Mutex
	subs   map[*Subscription]struct{}

	closed    atomic.Bool
	closeOnce sync.Once
	closeErr  error
}

var (
	_ broker.Broker       = (*Broker)(nil)
	_ broker.Subscription = (*Subscription)(nil)
)

// New подключается к NATS и создаёт (или дополняет) JetStream stream.
//
// Если stream уже существует, New не перезаписывает его настройки: к списку
// subjects существующего stream добавляются только недостающие subjects из
// Section.Subjects и их DLQ-двойники. Остальные параметры (MaxAge, storage)
// применяются лишь при создании stream.
func New(ctx context.Context, cfg *Section) (*Broker, error) {
	if cfg == nil {
		return nil, errors.New("broker/nats: nil section")
	}
	sec, err := normalizeSection(cfg)
	if err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validateName(sec.Stream); err != nil {
		return nil, fmt.Errorf("broker/nats: stream name %q: %w", sec.Stream, err)
	}

	connOpts, err := connectOptions(sec)
	if err != nil {
		return nil, err
	}
	nc, err := natsc.Connect(sec.URL, connOpts...)
	if err != nil {
		// URL может содержать пароль (nats://user:password@host:4222), а
		// ошибки подключения логируются. Не показываем его ни в своём
		// сообщении, ни в тексте ошибки клиента NATS.
		return nil, &connectError{url: sec.URL, err: err}
	}

	js, err := jetstream.New(nc, jetstream.WithDefaultTimeout(connectTimeout))
	if err != nil {
		nc.Close()
		return nil, fmt.Errorf("broker/nats: jetstream: %w", err)
	}

	b := &Broker{
		nc:         nc,
		js:         js,
		streamName: sec.Stream,
		dlqSuffix:  sec.DLQSuffix,
		maxAge:     sec.MaxAge,
		retries:    sec.Retries,
		retryDelay: sec.RetryDelay,
		subs:       make(map[*Subscription]struct{}),
	}
	if err := b.ensureStream(ctx, sec.Subjects); err != nil {
		nc.Close()
		return nil, err
	}
	return b, nil
}

// normalizeSection проверяет секцию и подставляет значения по умолчанию.
func normalizeSection(cfg *Section) (*Section, error) {
	out := *cfg
	if strings.TrimSpace(out.URL) == "" {
		out.URL = DefaultURL
	}
	out.URL = strings.TrimSpace(out.URL)
	out.CredsFile = strings.TrimSpace(out.CredsFile)
	out.User = strings.TrimSpace(out.User)
	if strings.TrimSpace(out.Stream) == "" {
		out.Stream = DefaultStream
	}
	out.Stream = strings.TrimSpace(out.Stream)

	subjects := make([]string, 0, len(out.Subjects))
	seen := make(map[string]struct{}, len(out.Subjects))
	for _, subject := range out.Subjects {
		subject = strings.TrimSpace(subject)
		if subject == "" {
			continue
		}
		if !validSubject(subject, true) {
			return nil, fmt.Errorf("broker/nats: invalid subject %q in subjects", subject)
		}
		if _, ok := seen[subject]; ok {
			continue
		}
		seen[subject] = struct{}{}
		subjects = append(subjects, subject)
	}
	out.Subjects = subjects

	suffix := strings.TrimSpace(out.DLQSuffix)
	if suffix == "" {
		suffix = DefaultDLQSuffix
	}
	if !strings.HasPrefix(suffix, ".") {
		suffix = "." + suffix
	}
	if !validSubject("x"+suffix, false) {
		return nil, fmt.Errorf("broker/nats: invalid dlq_suffix %q", out.DLQSuffix)
	}
	out.DLQSuffix = suffix

	switch {
	case out.Retries < 0:
		out.Retries = 0
	case out.Retries == 0:
		out.Retries = DefaultRetries
	}
	if out.RetryDelay <= 0 {
		out.RetryDelay = DefaultRetryDelay
	}
	if out.MaxAge <= 0 {
		out.MaxAge = DefaultMaxAge
	}
	return &out, nil
}

// connectError — ошибка подключения к NATS, в тексте которой URL показан без
// пароля. Unwrap сохраняет исходную ошибку для errors.Is/errors.As.
type connectError struct {
	url string
	err error
}

// Error реализует error, редактируя URL и текст исходной ошибки.
func (e *connectError) Error() string {
	msg := ""
	if e.err != nil {
		// Некоторые ошибки nats.go повторяют исходный URL вместе с паролем.
		msg = e.err.Error()
		if e.url != "" && strings.Contains(msg, e.url) {
			// Сначала вырезаем raw-URL целиком: если он невалиден, regexp
			// ниже не всегда сможет надёжно найти границы пароля.
			msg = strings.ReplaceAll(msg, e.url, redactURL(e.url))
		}
		msg = redactErrorMessage(msg)
	}
	return fmt.Sprintf("broker/nats: connect %s: %s", redactURL(e.url), msg)
}

// Unwrap возвращает исходную ошибку подключения.
func (e *connectError) Unwrap() error { return e.err }

// userInfoPasswordRe находит в тексте userinfo с паролем:
// scheme://user:password@host → scheme://user:***@host.
var userInfoPasswordRe = regexp.MustCompile(`(://[^@\s/:]+:)[^@\s/]*(@)`)

// redactURL скрывает пароль в URL: nats://user:password@host → nats://user:***@host.
// Некорректный URL заменяется на <invalid url>, чтобы raw-строка не попала в лог.
func redactURL(raw string) string {
	u, err := neturl.Parse(raw)
	if err != nil {
		return "<invalid url>"
	}
	if u.User == nil {
		return raw
	}
	if _, ok := u.User.Password(); !ok {
		return raw
	}

	// Пароль заменяем в исходной строке, а не через url.UserPassword: тот
	// экранирует "*" в %2A%2A%2A, а в логе нужен читаемый маркер ***.
	idx := strings.Index(raw, "://")
	if idx < 0 {
		return "<invalid url>"
	}
	rest := raw[idx+3:]
	at := strings.IndexByte(rest, '@')
	if at < 0 {
		return "<invalid url>"
	}
	userinfo := rest[:at]
	colon := strings.IndexByte(userinfo, ':')
	if colon < 0 {
		return "<invalid url>"
	}
	return raw[:idx+3] + userinfo[:colon+1] + "***" + rest[at:]
}

// redactErrorMessage вычищает пароли из произвольного текста ошибки: nats.go
// может вернуть исходный URL целиком, например при разборе невалидного адреса.
func redactErrorMessage(msg string) string {
	return userInfoPasswordRe.ReplaceAllString(msg, "${1}***${2}")
}

// ensureStream создаёт stream или дополняет subjects существующего.
func (b *Broker) ensureStream(ctx context.Context, base []string) error {
	want := expandSubjects(base, b.dlqSuffix)
	for attempt := 0; attempt < 3; attempt++ {
		stream, err := b.js.Stream(ctx, b.streamName)
		switch {
		case err == nil:
			info, ierr := stream.Info(ctx)
			if ierr != nil {
				return fmt.Errorf("broker/nats: stream %q: %w", b.streamName, ierr)
			}
			cfg := info.Config
			merged, changed := mergeSubjects(cfg.Subjects, want)
			if changed {
				cfg.Subjects = merged
				if _, uerr := b.js.UpdateStream(ctx, cfg); uerr != nil {
					return fmt.Errorf("broker/nats: update stream %q: %w", b.streamName, uerr)
				}
			}
			b.setSubjects(merged)
			return nil
		case errors.Is(err, jetstream.ErrStreamNotFound):
			if _, cerr := b.js.CreateStream(ctx, b.streamConfig(want)); cerr != nil {
				if errors.Is(cerr, jetstream.ErrStreamNameAlreadyInUse) {
					continue // stream создали параллельно — прочитаем и смержим
				}
				return fmt.Errorf("broker/nats: create stream %q: %w", b.streamName, cerr)
			}
			b.setSubjects(want)
			return nil
		default:
			return fmt.Errorf("broker/nats: stream %q: %w", b.streamName, err)
		}
	}
	return fmt.Errorf("broker/nats: create stream %q: concurrent create conflict", b.streamName)
}

func (b *Broker) streamConfig(subjects []string) jetstream.StreamConfig {
	return jetstream.StreamConfig{
		Name:       b.streamName,
		Subjects:   subjects,
		Retention:  jetstream.LimitsPolicy,
		MaxAge:     b.maxAge,
		Storage:    jetstream.FileStorage,
		Discard:    jetstream.DiscardOld,
		Duplicates: duplicateWindow,
	}
}

func (b *Broker) setSubjects(subjects []string) {
	b.subjMu.Lock()
	b.subjects = append([]string(nil), subjects...)
	b.subjMu.Unlock()
}

// ensureSubjects добавляет в stream недостающие subjects и их DLQ-двойники.
// Вызывается из Publish и Subscribe, поэтому топики не нужно перечислять ни в
// конфиге, ни в коде заранее.
//
// Маски в stream не добавляются: wildcard — это фильтр чтения, а не топик
// публикации. Кроме того, маска могла бы пересечься с subjects другого stream
// в том же аккаунте. Маски из Section.Subjects попадают в stream при создании.
func (b *Broker) ensureSubjects(ctx context.Context, subjects ...string) error {
	if len(subjects) == 0 {
		return nil
	}

	b.subjMu.Lock()
	defer b.subjMu.Unlock()

	want := make([]string, 0, len(subjects)*2)
	for _, subject := range subjects {
		if subject == "" || hasWildcard(subject) {
			continue
		}
		want = append(want, subject)
		if !strings.HasSuffix(subject, b.dlqSuffix) {
			want = append(want, subject+b.dlqSuffix)
		}
	}
	if len(want) == 0 {
		return nil
	}

	missing := make([]string, 0, len(want))
	for _, subject := range want {
		if !coveredBy(subject, b.subjects) {
			missing = append(missing, subject)
		}
	}
	if len(missing) == 0 {
		return nil
	}

	stream, err := b.js.Stream(ctx, b.streamName)
	if err != nil {
		return fmt.Errorf("broker/nats: stream %q: %w", b.streamName, err)
	}
	info, err := stream.Info(ctx)
	if err != nil {
		return fmt.Errorf("broker/nats: stream %q: %w", b.streamName, err)
	}
	cfg := info.Config
	merged, changed := mergeSubjects(cfg.Subjects, missing)
	if !changed {
		b.subjects = merged
		return nil
	}
	cfg.Subjects = merged
	if _, err := b.js.UpdateStream(ctx, cfg); err != nil {
		return fmt.Errorf("broker/nats: update stream %q: %w", b.streamName, err)
	}
	b.subjects = merged
	return nil
}

// Publish публикует сообщения в JetStream. Сообщения публикуются по очереди;
// ошибка одного не отменяет остальные (все ошибки объединены через errors.Join).
//
// Если у сообщения задан Key, он попадает в заголовок flecta-key и становится
// Nats-Msg-Id (вместе с топиком), поэтому повторная публикация с тем же ключом
// в пределах duplicate window не создаёт вторую копию.
//
// Каждая публикация уведомляет broker.Observer событием OpPublish.
func (b *Broker) Publish(ctx context.Context, msgs ...broker.Message) error {
	if ctx == nil {
		ctx = context.Background()
	}
	start := time.Now()
	msgErrs, err := b.publishBatch(ctx, msgs)
	if len(msgs) > 0 {
		elapsed := time.Since(start)
		for i, msg := range msgs {
			broker.NotifyObservers(ctx, broker.Event{
				Broker:   brokerName,
				Topic:    msg.Topic,
				Op:       broker.OpPublish,
				Attempt:  msg.Attempt,
				Duration: elapsed,
				Err:      msgErrs[i],
			})
		}
	}
	return err
}

// publish публикует сообщения, не уведомляя Observer: DLQ-переопубликация
// шлёт событие dlq сама. ctx должен быть непустым.
func (b *Broker) publish(ctx context.Context, msgs []broker.Message) error {
	_, err := b.publishBatch(ctx, msgs)
	return err
}

func (b *Broker) publishBatch(ctx context.Context, msgs []broker.Message) ([]error, error) {
	msgErrs := make([]error, len(msgs))
	if b.closed.Load() {
		for i := range msgErrs {
			msgErrs[i] = broker.ErrClosed
		}
		return msgErrs, broker.ErrClosed
	}
	if len(msgs) == 0 {
		return msgErrs, nil
	}

	errs := make([]error, 0, len(msgs))
	validIdx := make([]int, 0, len(msgs))
	for i, msg := range msgs {
		if err := validateMessage(msg); err != nil {
			msgErrs[i] = err
			errs = append(errs, err)
			continue
		}
		validIdx = append(validIdx, i)
	}
	if len(validIdx) == 0 {
		return msgErrs, errors.Join(errs...)
	}

	topics := make([]string, 0, len(validIdx))
	for _, idx := range validIdx {
		topics = append(topics, msgs[idx].Topic)
	}
	if err := b.ensureSubjects(ctx, topics...); err != nil {
		for _, idx := range validIdx {
			msgErrs[idx] = err
		}
		errs = append(errs, err)
		return msgErrs, errors.Join(errs...)
	}

	for _, idx := range validIdx {
		if err := b.publishOne(ctx, msgs[idx]); err != nil {
			msgErrs[idx] = err
			errs = append(errs, err)
		}
	}
	return msgErrs, errors.Join(errs...)
}

func (b *Broker) publishOne(ctx context.Context, msg broker.Message) error {
	nm := natsc.NewMsg(msg.Topic)
	nm.Data = msg.Body
	if len(msg.Headers) > 0 || msg.Key != "" || msg.Attempt > 0 || !msg.Timestamp.IsZero() {
		header := make(natsc.Header, len(msg.Headers)+3)
		for key, value := range msg.Headers {
			header[key] = []string{value}
		}
		if msg.Key != "" {
			header.Set(broker.HeaderKey, msg.Key)
		}
		if msg.Attempt > 0 {
			header.Set(broker.HeaderAttempt, strconv.Itoa(msg.Attempt))
		}
		if !msg.Timestamp.IsZero() {
			header.Set(broker.HeaderCreated, msg.Timestamp.UTC().Format(time.RFC3339Nano))
		}
		nm.Header = header
	}

	var opts []jetstream.PublishOpt
	if msg.Key != "" {
		// MsgId — ключ идемпотентности: сервер отбросит дубль с тем же
		// значением в пределах duplicate window. Топик в составе MsgId нужен,
		// чтобы DLQ-копия (другой subject) не считалась дублем оригинала.
		opts = append(opts, jetstream.WithMsgID(msg.Topic+":"+msg.Key))
	}
	if _, err := b.js.PublishMsg(ctx, nm, opts...); err != nil {
		return fmt.Errorf("broker/nats: publish %q: %w", msg.Topic, err)
	}
	return nil
}

// Subscribe создаёт подписку на topic.
//
// group задаёт durable-имя консьюмера: подписчики с одной группой делят
// сообщения, с разными — получают каждое сообщение (fan-out). Пустая группа
// означает уникальный консьюмер, который будет получать все сообщения топика.
// Durable-консьюмер не удаляется при Close: после рестарта подписка продолжит
// с неподтверждённых сообщений.
//
// Политика повторов по умолчанию берётся из Section (Retries, RetryDelay);
// opts перекрывают её, а broker.WithDLQ заменяет топик <topic><dlq_suffix>.
func (b *Broker) Subscribe(ctx context.Context, topic, group string, h broker.Handler, opts ...broker.SubOption) (broker.Subscription, error) {
	if b.closed.Load() {
		return nil, broker.ErrClosed
	}
	if h == nil {
		return nil, errors.New("broker/nats: nil handler")
	}
	if !validSubject(topic, true) {
		return nil, fmt.Errorf("broker/nats: invalid topic %q", topic)
	}
	if ctx == nil {
		ctx = context.Background()
	}

	subOpts := b.subOptions(opts)
	dlqTopic := b.dlqTopic(topic, subOpts.DLQTopic)
	if err := b.ensureSubjects(ctx, topic, dlqTopic); err != nil {
		return nil, err
	}

	durable := consumerName(topic, group)
	workerLimit := subOpts.Workers
	if workerLimit < 1 {
		workerLimit = 1
	}
	consumerCfg := jetstream.ConsumerConfig{
		Durable:       durable,
		AckPolicy:     jetstream.AckExplicitPolicy,
		FilterSubject: topic,
		AckWait:       ackWait,
		// MaxDeliver не ограничиваем: решение о DLQ принимает драйвер, а не
		// сервер, иначе сообщение «потерялось» бы без записи в DLQ.
		MaxDeliver:    -1,
		MaxAckPending: max(minAckPending, workerLimit*4),
		DeliverPolicy: jetstream.DeliverAllPolicy,
	}
	cons, err := b.js.CreateOrUpdateConsumer(ctx, b.streamName, consumerCfg)
	if err != nil {
		return nil, fmt.Errorf("broker/nats: consumer %q: %w", durable, err)
	}

	subCtx, cancel := context.WithCancel(ctx)
	s := &Subscription{
		b:        b,
		group:    group,
		dlqTopic: dlqTopic,
		opts:     subOpts,
		handler:  h,
		cons:     cons,
		ctx:      subCtx,
		cancel:   cancel,
	}

	// Воркеры стартуют под subsMu: Close не увидит подписку раньше, чем у неё
	// появятся обработчики, и WaitGroup не окажется «пустым» во время Wait.
	b.subsMu.Lock()
	if b.closed.Load() {
		b.subsMu.Unlock()
		cancel()
		return nil, broker.ErrClosed
	}
	b.subs[s] = struct{}{}
	for i := 0; i < workerLimit; i++ {
		s.wg.Add(1)
		go s.work()
	}
	b.subsMu.Unlock()
	return s, nil
}

// subOptions собирает политику обработки: значения секции — база, opts
// перекрывают их (в том числе broker.MaxRetries(0)).
func (b *Broker) subOptions(opts []broker.SubOption) broker.SubOptions {
	base := make([]broker.SubOption, 0, len(opts)+4)
	base = append(base,
		broker.Workers(1),
		broker.MaxRetries(b.retries),
		broker.RetryDelay(b.retryDelay),
	)
	base = append(base, opts...)
	return broker.NormalizeSubOptions(base)
}

// dlqTopic возвращает топик dead-letter очереди: DLQTopic из опций, иначе
// <topic><dlq_suffix>. Для маски без явного DLQ топика DLQ отключается: из
// wildcard-топика нельзя построить корректный subject для публикации. Для
// subject'а с DLQ-суффиксом DLQ тоже отключается (каскад <subject>.dlq.dlq).
func (b *Broker) dlqTopic(topic, fromOpts string) string {
	if hasDLQSuffix(topic, b.dlqSuffix) {
		slog.Warn("broker/nats: dead-lettering disabled for DLQ subject (cascade prevention)",
			"subject", topic, "dlq_suffix", b.dlqSuffix)
		return ""
	}
	if fromOpts != "" {
		return fromOpts
	}
	if hasWildcard(topic) {
		return ""
	}
	return topic + b.dlqSuffix
}

// hasDLQSuffix сообщает, что subject уже является DLQ-топиком.
func hasDLQSuffix(subject, suffix string) bool {
	return suffix != "" && strings.HasSuffix(subject, suffix)
}

func (b *Broker) removeSub(s *Subscription) {
	b.subsMu.Lock()
	delete(b.subs, s)
	b.subsMu.Unlock()
}

// Close останавливает подписки, дожидается обработчиков и закрывает
// соединение через Drain. Идемпотентен: повторный вызов возвращает результат
// первого.
func (b *Broker) Close(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	b.closeOnce.Do(func() {
		// Новые Publish/Subscribe после этой точки отклоняются: обработчики,
		// которые ещё выполняются, не должны публиковать в закрываемый
		// брокер, а их сообщения останутся неподтверждёнными и будут выданы
		// заново при следующем запуске.
		b.closed.Store(true)

		b.subsMu.Lock()
		subs := make([]*Subscription, 0, len(b.subs))
		for s := range b.subs {
			subs = append(subs, s)
		}
		b.subsMu.Unlock()
		for _, s := range subs {
			_ = s.Close()
		}

		if b.nc.IsClosed() {
			return
		}
		done := make(chan error, 1)
		go func() { done <- b.nc.Drain() }()
		select {
		case err := <-done:
			if err != nil && !errors.Is(err, natsc.ErrConnectionClosed) {
				b.closeErr = fmt.Errorf("broker/nats: drain: %w", err)
			}
		case <-ctx.Done():
			b.nc.Close()
			b.closeErr = fmt.Errorf("broker/nats: drain: %w", ctx.Err())
		}
		if !b.nc.IsClosed() {
			b.nc.Close()
		}
	})
	return b.closeErr
}

// Shutdown закрывает брокер; удовлетворяет соглашению di.Container о
// компонентах, которые нужно останавливать при app.Close.
func (b *Broker) Shutdown(ctx context.Context) error { return b.Close(ctx) }

// HealthCheck проверяет, что соединение с NATS активно.
func (b *Broker) HealthCheck(context.Context) error {
	if b.closed.Load() {
		return broker.ErrClosed
	}
	if !b.nc.IsConnected() {
		return errors.New("broker/nats: connection is not active")
	}
	return nil
}

type moduleKey struct{}

// Module возвращает stateless-бандл nats (секция flecta.nats и *Broker).
func Module() flecta.Component {
	return flecta.Module(
		flecta.Config[Section](flecta.Path("nats")),
		flecta.Of(func(ctx context.Context, cfg *Section) (*Broker, error) {
			return New(ctx, cfg)
		}),
	)
}

// Enable регистрирует секцию flecta.nats и компонент *Broker в flecta.
// Идемпотентен до вызова flecta.ResetRegistry.
func Enable() {
	flecta.UseOnce(moduleKey{}, Module())
}

// validateMessage проверяет сообщение перед публикацией: subject, ключ и
// заголовки должны быть представимы в протоколе NATS.
func validateMessage(msg broker.Message) error {
	if msg.Topic == "" {
		return errors.New("broker/nats: message without topic")
	}
	if !validSubject(msg.Topic, false) {
		return fmt.Errorf("broker/nats: invalid topic %q", msg.Topic)
	}
	if !validHeaderValue(msg.Key) {
		return fmt.Errorf("broker/nats: invalid key %q", msg.Key)
	}
	for key, value := range msg.Headers {
		if !validHeaderName(key) {
			return fmt.Errorf("broker/nats: invalid header name %q", key)
		}
		if !validHeaderValue(value) {
			return fmt.Errorf("broker/nats: invalid value of header %q", key)
		}
	}
	return nil
}
