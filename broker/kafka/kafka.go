// Package kafka — драйвер Apache Kafka для flecta/broker на franz-go.
//
// Драйвер реализует broker.Broker поверх kgo.Client:
//
//	kb, err := kafka.New(&kafka.Section{Brokers: []string{"localhost:9092"}, AllowPlaintext: true})
//	if err != nil {
//		return err
//	}
//	defer kb.Close(ctx)
//
//	if err := kb.Publish(ctx, broker.Message{Topic: "orders", Key: "42", Body: body}); err != nil {
//		return err
//	}
//
//	sub, err := kb.Subscribe(ctx, "orders", "billing", handler,
//		broker.MaxRetries(3), broker.RetryDelay(time.Second))
//	if err != nil {
//		return err
//	}
//	defer sub.Close()
//
// # Повторы и DLQ
//
// Ошибка хендлера не коммитит смещение: пока попытки не исчерпаны, копия
// сообщения публикуется в <topic>.retry с заголовком flecta-attempt+1, и
// только после успешной публикации коммитится исходное сообщение. Пауза
// RetryDelay выдерживается до публикации, поэтому до неё сообщение остаётся
// необработанным и вернётся из Kafka, если процесс упадёт. Подписка сама
// читает <topic>.retry в той же группе потребителей, поэтому повтор попадает
// в тот же хендлер.
//
// Когда attempt >= MaxRetries, сообщение публикуется в DLQ — DLQTopic из
// broker.WithDLQ или <topic>.dlq — с заголовками flecta-error-code,
// flecta-error (тип ошибки, без текста: текст остаётся в логе) и
// flecta-original-topic, после чего коммитится исходное сообщение.
//
// Для топика, который сам оканчивается на DLQSuffix, DLQ не создаётся:
// иначе провал обработчика DLQ-топика порождал бы <topic>.dlq.dlq и так
// далее. Такой провал пишется в лог как инцидент, сообщение коммитится.
//
// Номер попытки из заголовка flecta-attempt принимается только из
// retry-топика подписки: в основной топик издатель может положить любое
// значение, и оно не должно влиять на политику повторов.
//
// Топики <topic>.retry и <topic>.dlq должны существовать: драйвер их не
// создаёт и полагается на автосоздание топиков на кластере. Если публикация
// повтора или DLQ не удалась, исходное сообщение не коммитится и вернётся
// после перезапуска или ребаланса.
//
// # Смещения
//
// Автокоммит выключен: смещения коммитятся один раз на партию после её
// обработки. CommitRecords фиксирует максимальное смещение партии для каждой
// партиции, поэтому коммит не откатывается назад даже при Workers > 1.
// Обработка партии идёт конкурентно, но порядок вызовов хендлера внутри
// партии и между партициями не гарантируется.
//
// # DI
//
// Enable регистрирует секцию flecta.kafka и компонент *Broker:
//
//	kafka.Enable()
//	app := flecta.New()
//	if err := app.Build(ctx); err != nil {
//		return err
//	}
//	kb, err := di.Resolve[*kafka.Broker](app.Container())
//
// Enable идемпотентен: повторные вызовы ничего не регистрируют заново.
package kafka

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/broker"
	"github.com/baibeicha/flecta/config"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/sasl"
	"github.com/twmb/franz-go/pkg/sasl/plain"
	"github.com/twmb/franz-go/pkg/sasl/scram"
)

// Значения по умолчанию для Section.
const (
	// DefaultClientID — client.id Kafka по умолчанию.
	DefaultClientID = "flecta"
	// DefaultGroup — группа потребителей по умолчанию.
	DefaultGroup = "flecta"
	// DefaultDLQSuffix — суффикс dead-letter топика по умолчанию.
	DefaultDLQSuffix = ".dlq"
	// DefaultRetrySuffix — суффикс retry-топика по умолчанию.
	DefaultRetrySuffix = ".retry"
	// DefaultRetries — число повторов по умолчанию.
	DefaultRetries = 3
	// DefaultRetryDelay — пауза перед повтором по умолчанию.
	DefaultRetryDelay = time.Second
)

// brokerName — имя драйвера в событиях broker.Observer.
const brokerName = "kafka"

// Section — секция конфига flecta.kafka.
//
// Значения по умолчанию проставляет config.Loader по тегам default, поэтому
// в файле конфига секцию можно не указывать целиком. New дополнительно
// подставляет умолчания для незаполненных полей, поэтому секция, собранная
// вручную, не обязана повторять значения из тегов. Отключить повторы можно
// опцией broker.MaxRetries(0) в Subscribe.
type Section struct {
	// Brokers — начальные адреса брокеров (host:port).
	Brokers []string `json:"brokers" validate:"required"`
	// ClientID — client.id, который видят брокеры.
	ClientID string `json:"client_id" default:"flecta"`
	// Group — группа потребителей по умолчанию для Subscribe с пустой группой.
	Group string `json:"group" default:"flecta"`
	// DLQSuffix — суффикс dead-letter топика: <topic>+DLQSuffix.
	DLQSuffix string `json:"dlq_suffix" default:".dlq"`
	// RetrySuffix — суффикс retry-топика: <topic>+RetrySuffix.
	RetrySuffix string `json:"retry_suffix" default:".retry"`
	// Retries — число повторов до DLQ по умолчанию (перекрывается MaxRetries).
	Retries int `json:"retries" default:"3"`
	// RetryDelay — пауза перед повтором по умолчанию (перекрывается RetryDelay).
	RetryDelay time.Duration `json:"retry_delay" default:"1s"`

	// TLS — параметры TLS-подключения к брокерам (см. TLSSection). nil или
	// неактивная секция означают plaintext.
	TLS *TLSSection `json:"tls"`
	// AllowPlaintext разрешает plaintext-соединение без TLS. По умолчанию
	// false: отсутствие TLS — ошибка старта, а не молчаливый plaintext.
	AllowPlaintext bool `json:"allow_plaintext"`
	// SASL — параметры аутентификации брокеров (см. SASLSection). nil —
	// без SASL.
	SASL *SASLSection `json:"sasl"`
}

// Механизмы SASL, поддерживаемые секцией SASL.
const (
	// SASLPlain — SASL/PLAIN.
	SASLPlain = "plain"
	// SASLScramSHA256 — SCRAM-SHA-256.
	SASLScramSHA256 = "scram-sha-256"
	// SASLScramSHA512 — SCRAM-SHA-512.
	SASLScramSHA512 = "scram-sha-512"
)

// TLSSection — параметры TLS-подключения к Kafka.
//
// TLS включается флагом Enabled или любым заполненным параметром
// (CAFile/CertFile/KeyFile/ServerName/InsecureSkipVerify): параметры
// безопасности не игнорируются молча. Без CAFile используются системные
// корневые сертификаты. CertFile/KeyFile задаются только парой и включают
// mTLS.
type TLSSection struct {
	// Enabled включает TLS, даже если остальные поля пусты (системные корни).
	Enabled bool `json:"enabled"`
	// CAFile — PEM-файл доверенных корневых сертификатов; заменяет системные.
	CAFile string `json:"ca_file"`
	// CertFile и KeyFile — клиентский сертификат и ключ для mTLS.
	CertFile string `json:"cert_file"`
	KeyFile  string `json:"key_file"`
	// ServerName — имя, проверяемое в сертификате брокера; пустое — имя из
	// адреса подключения.
	ServerName string `json:"server_name"`
	// InsecureSkipVerify отключает проверку сертификата брокера (только для
	// разработки).
	InsecureSkipVerify bool `json:"insecure_skip_verify"`
}

// active сообщает, задана ли TLS-секция.
func (t *TLSSection) active() bool {
	return t != nil && (t.Enabled || t.CAFile != "" || t.CertFile != "" || t.KeyFile != "" ||
		t.ServerName != "" || t.InsecureSkipVerify)
}

// SASLSection — параметры SASL-аутентификации в Kafka.
//
// Username и Password обязательны. Mechanism — "plain" (по умолчанию),
// "scram-sha-256" или "scram-sha-512".
type SASLSection struct {
	Mechanism string        `json:"mechanism"`
	Username  string        `json:"username"`
	Password  config.Secret `json:"password"`
}

// withDefaults возвращает копию секции с заполненными значениями по умолчанию.
// Нулевые и отрицательные значения заменяются умолчаниями; отключить повторы
// можно опцией broker.MaxRetries(0) в Subscribe.
func (s Section) withDefaults() Section {
	if s.ClientID == "" {
		s.ClientID = DefaultClientID
	}
	if s.Group == "" {
		s.Group = DefaultGroup
	}
	if s.DLQSuffix == "" {
		s.DLQSuffix = DefaultDLQSuffix
	}
	if s.RetrySuffix == "" {
		s.RetrySuffix = DefaultRetrySuffix
	}
	if s.Retries <= 0 {
		s.Retries = DefaultRetries
	}
	if s.RetryDelay <= 0 {
		s.RetryDelay = DefaultRetryDelay
	}
	if s.SASL != nil {
		// Копируем, чтобы не мутировать секцию вызывающего кода.
		saslCfg := *s.SASL
		if saslCfg.Mechanism == "" {
			saslCfg.Mechanism = SASLPlain
		}
		s.SASL = &saslCfg
	}
	return s
}

// validate проверяет обязательные поля.
func (s Section) validate() error {
	if len(s.Brokers) == 0 {
		return errors.New("kafka: brokers is required")
	}
	for i, addr := range s.Brokers {
		if addr == "" {
			return fmt.Errorf("kafka: brokers[%d] is empty", i)
		}
	}
	if !s.TLS.active() && !s.AllowPlaintext {
		return errors.New("kafka: tls is not configured: set tls or allow_plaintext: true")
	}
	return nil
}

// Option настраивает Broker при создании.
type Option func(*Broker)

// WithTLS включает TLS для соединений с брокерами.
func WithTLS(cfg *tls.Config) Option {
	return func(b *Broker) {
		if cfg != nil {
			b.dialOpts = append(b.dialOpts, kgo.DialTLSConfig(cfg))
		}
	}
}

// WithSASL включает SASL/PLAIN с указанными учётными данными.
func WithSASL(user, pass string) Option {
	return func(b *Broker) {
		b.dialOpts = append(b.dialOpts, kgo.SASL(plain.Auth{User: user, Pass: pass}.AsMechanism()))
	}
}

// Broker — Kafka-реализация broker.Broker.
//
// Один экземпляр держит клиента-продюсера; каждая подписка создаёт
// собственного клиента-потребителя, чтобы группы и ребалансы не мешали друг
// другу. Broker безопасен для конкурентного использования.
type Broker struct {
	cfg      Section
	dialOpts []kgo.Opt
	client   *kgo.Client

	mu     sync.Mutex
	subs   map[*subscription]struct{}
	closed atomic.Bool
}

// Broker реализует broker.Broker.
var _ broker.Broker = (*Broker)(nil)

// New создаёт брокера. Клиент подключается к кластеру лениво, поэтому New не
// требует доступного брокера; ошибку соединения вернёт первая операция.
func New(cfg *Section, opts ...Option) (*Broker, error) {
	if cfg == nil {
		return nil, errors.New("kafka: nil config")
	}
	sec := cfg.withDefaults()
	if err := sec.validate(); err != nil {
		return nil, err
	}
	// TLS/SASL из секции — до пользовательских опций: WithTLS/WithSASL
	// остаются способом перекрыть конфигурацию программно.
	dialOpts, err := sec.dialOptions()
	if err != nil {
		return nil, err
	}

	b := &Broker{cfg: sec, dialOpts: dialOpts, subs: make(map[*subscription]struct{})}
	for _, opt := range opts {
		if opt != nil {
			opt(b)
		}
	}

	client, err := kgo.NewClient(b.baseOpts()...)
	if err != nil {
		return nil, fmt.Errorf("kafka: client: %w", err)
	}
	b.client = client
	return b, nil
}

// dialOptions собирает TLS/SASL-опции соединения из секции flecta.kafka.
//
// Вынесено из New, чтобы конфигурацию можно было проверить юнит-тестами без
// подключения к Kafka: ошибки путей TLS-файлов и неполных SASL-креденшелов
// возвращаются из New до создания клиента.
func (s Section) dialOptions() ([]kgo.Opt, error) {
	opts := make([]kgo.Opt, 0, 2)

	tlsCfg, err := s.tlsConfig()
	if err != nil {
		return nil, err
	}
	if tlsCfg != nil {
		opts = append(opts, kgo.DialTLSConfig(tlsCfg))
	}

	mech, err := s.saslMechanism()
	if err != nil {
		return nil, err
	}
	if mech != nil {
		opts = append(opts, kgo.SASL(mech))
	}
	return opts, nil
}

// tlsConfig строит конфигурацию TLS по секции. nil-результат — plaintext.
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
		pool, err := loadCertPool(t.CAFile)
		if err != nil {
			return nil, err
		}
		conf.RootCAs = pool
	}
	if (t.CertFile == "") != (t.KeyFile == "") {
		return nil, errors.New("kafka: tls: cert_file and key_file must be set together")
	}
	if t.CertFile != "" {
		cert, err := tls.LoadX509KeyPair(t.CertFile, t.KeyFile)
		if err != nil {
			return nil, fmt.Errorf("kafka: tls: load key pair: %w", err)
		}
		conf.Certificates = []tls.Certificate{cert}
	}
	return conf, nil
}

// saslMechanism строит механизм SASL по секции. nil-результат — без SASL.
func (s Section) saslMechanism() (sasl.Mechanism, error) {
	a := s.SASL
	if a == nil {
		return nil, nil
	}

	user, pass := a.Username, a.Password.Reveal()
	switch {
	case user == "" && pass == "":
		return nil, errors.New("kafka: sasl: username and password are required")
	case user == "":
		return nil, errors.New("kafka: sasl: username is required")
	case pass == "":
		return nil, errors.New("kafka: sasl: password is required")
	}

	switch strings.ToLower(a.Mechanism) {
	case "", SASLPlain:
		return plain.Auth{User: user, Pass: pass}.AsMechanism(), nil
	case SASLScramSHA256:
		return scram.Auth{User: user, Pass: pass}.AsSha256Mechanism(), nil
	case SASLScramSHA512:
		return scram.Auth{User: user, Pass: pass}.AsSha512Mechanism(), nil
	default:
		return nil, fmt.Errorf("kafka: sasl: unsupported mechanism %q (want %s, %s or %s)",
			a.Mechanism, SASLPlain, SASLScramSHA256, SASLScramSHA512)
	}
}

// loadCertPool читает PEM-файл CA и возвращает пул только из этих корней.
func loadCertPool(path string) (*x509.CertPool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("kafka: tls: read ca_file %q: %w", path, err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(data) {
		return nil, fmt.Errorf("kafka: tls: ca_file %q contains no certificates", path)
	}
	return pool, nil
}

// baseOpts собирает опции клиента: адреса, client.id и настройки соединения.
func (b *Broker) baseOpts() []kgo.Opt {
	opts := make([]kgo.Opt, 0, len(b.dialOpts)+2)
	opts = append(opts, kgo.SeedBrokers(b.cfg.Brokers...), kgo.ClientID(b.cfg.ClientID))
	return append(opts, b.dialOpts...)
}

// Publish пишет сообщения в Kafka синхронно: ProduceSync возвращается, когда
// все записи подтверждены (или получена ошибка). Ключ берётся из Message.Key,
// заголовки — из Message.Headers, тело — из Message.Body. Если Message.Attempt
// больше нуля и заголовка flecta-attempt нет, он проставляется автоматически.
//
// Каждая публикация уведомляет broker.Observer событием OpPublish.
func (b *Broker) Publish(ctx context.Context, msgs ...broker.Message) error {
	if ctx == nil {
		ctx = context.Background()
	}
	start := time.Now()
	err := b.publish(ctx, msgs)
	if len(msgs) > 0 {
		elapsed := time.Since(start)
		for _, m := range msgs {
			broker.NotifyObservers(ctx, broker.Event{
				Broker:   brokerName,
				Topic:    m.Topic,
				Op:       broker.OpPublish,
				Attempt:  m.Attempt,
				Duration: elapsed,
				Err:      err,
			})
		}
	}
	return err
}

// publish отправляет сообщения, не уведомляя Observer: служебные
// переопубликации (повтор, DLQ) шлют события retry/dlq сами.
// ctx должен быть непустым.
func (b *Broker) publish(ctx context.Context, msgs []broker.Message) error {
	if b.closed.Load() {
		return broker.ErrClosed
	}
	if len(msgs) == 0 {
		return nil
	}

	records := make([]*kgo.Record, len(msgs))
	for i, m := range msgs {
		if m.Topic == "" {
			return fmt.Errorf("kafka: publish: message %d: empty topic", i)
		}
		records[i] = toRecord(m)
	}

	var errs []error
	for _, res := range b.client.ProduceSync(ctx, records...) {
		if res.Err != nil {
			errs = append(errs, fmt.Errorf("topic %q: %w", res.Record.Topic, res.Err))
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("kafka: publish: %w", errors.Join(errs...))
	}
	return nil
}

// Subscribe создаёт подписку на topic в группе group. Пустая группа заменяется
// на Section.Group. Помимо topic подписка читает <topic>.retry, чтобы повторы
// возвращались в тот же хендлер; при MaxRetries 0 retry-топик не читается.
//
// Обработка идёт в SubOptions.Workers горутин, смещения коммитятся после
// каждой партии. SubOptions.Buffer не используется: franz-go буферизует
// фетчи сам. Возвращённую подписку нужно закрыть (Close) — она останавливает
// потребителя и закрывает его клиента.
func (b *Broker) Subscribe(ctx context.Context, topic, group string, h broker.Handler, opts ...broker.SubOption) (broker.Subscription, error) {
	if h == nil {
		return nil, errors.New("kafka: nil handler")
	}
	if topic == "" {
		return nil, errors.New("kafka: empty topic")
	}
	if b.closed.Load() {
		return nil, broker.ErrClosed
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if group == "" {
		group = b.cfg.Group
	}

	o := b.subOptions(opts)
	p := b.policy(topic, o)

	topics := []string{topic}
	if o.MaxRetries > 0 {
		topics = append(topics, p.retryTopic)
	}

	optList := b.baseOpts()
	optList = append(optList,
		kgo.ConsumerGroup(group),
		kgo.ConsumeTopics(topics...),
		kgo.DisableAutoCommit(),
		kgo.BlockRebalanceOnPoll(),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()),
	)
	client, err := kgo.NewClient(optList...)
	if err != nil {
		return nil, fmt.Errorf("kafka: consumer: %w", err)
	}

	subCtx, cancel := context.WithCancel(ctx)
	s := &subscription{
		b:       b,
		client:  client,
		group:   group,
		policy:  p,
		handler: h,
		opts:    o,
		ctx:     subCtx,
		cancel:  cancel,
		done:    make(chan struct{}),
	}
	// Регистрация под mutex: Close либо увидит подписку и закроет её, либо
	// Subscribe увидит closed и не начнёт работу.
	b.mu.Lock()
	if b.closed.Load() {
		b.mu.Unlock()
		cancel()
		client.CloseAllowingRebalance()
		return nil, broker.ErrClosed
	}
	b.subs[s] = struct{}{}
	b.mu.Unlock()

	go s.run()
	return s, nil
}

// Close останавливает подписки и закрывает клиента. Повторные вызовы
// возвращают nil.
func (b *Broker) Close(context.Context) error {
	b.mu.Lock()
	if b.closed.Load() {
		b.mu.Unlock()
		return nil
	}
	b.closed.Store(true)
	subs := make([]*subscription, 0, len(b.subs))
	for s := range b.subs {
		subs = append(subs, s)
	}
	b.mu.Unlock()

	for _, s := range subs {
		_ = s.Close()
	}
	b.client.Close()
	return nil
}

// Shutdown реализует lifecycle-контракт flecta/di: контейнер закрывает брокер
// сам.
func (b *Broker) Shutdown(ctx context.Context) error { return b.Close(ctx) }

// subOptions собирает политику подписки: явно заданные опции core перекрывают
// значения Section, незаданные — берутся из секции. NormalizeSubOptions
// подставляет свои умолчания (3 повтора, 1s), поэтому явность MaxRetries и
// RetryDelay определяется отдельным прогоном опций поверх стража -1: опции
// core игнорируют неположительные значения и страж переживает любой вызов без
// явного значения.
func (b *Broker) subOptions(opts []broker.SubOption) broker.SubOptions {
	o := broker.NormalizeSubOptions(opts)

	probe := broker.SubOptions{MaxRetries: -1, RetryDelay: -1}
	for _, opt := range opts {
		if opt != nil {
			opt(&probe)
		}
	}
	if probe.MaxRetries < 0 {
		o.MaxRetries = b.cfg.Retries
	}
	if probe.RetryDelay < 0 {
		o.RetryDelay = b.cfg.RetryDelay
	}
	if o.Workers < 1 {
		o.Workers = 1
	}
	return o
}

// policy строит политику повторов/DLQ для топика подписки.
//
// Для топика, который сам оканчивается на DLQSuffix, DLQ отключается: иначе
// провал обработчика DLQ-топика публиковал бы <topic>.dlq, у той подписки
// появился бы <topic>.dlq.dlq и так далее. Явный WithDLQ запрет не
// перекрывает — обработчик DLQ обязан разбирать ошибки сам.
func (b *Broker) policy(topic string, o broker.SubOptions) policy {
	p := policy{
		topic:      topic,
		retryTopic: topic + b.cfg.RetrySuffix,
		dlqTopic:   o.DLQTopic,
		retries:    o.MaxRetries,
		delay:      o.RetryDelay,
	}
	if p.dlqTopic == "" {
		p.dlqTopic = topic + b.cfg.DLQSuffix
	}
	if hasDLQSuffix(topic, b.cfg.DLQSuffix) {
		slog.Warn("kafka: dead-lettering disabled for DLQ topic (cascade prevention)",
			"topic", topic, "dlq_suffix", b.cfg.DLQSuffix)
		p.dlqTopic = ""
	}
	return p
}

// hasDLQSuffix сообщает, что топик уже является DLQ-топиком.
func hasDLQSuffix(topic, suffix string) bool {
	return suffix != "" && strings.HasSuffix(topic, suffix)
}

// removeSubscription убирает подписку из реестра.
func (b *Broker) removeSubscription(s *subscription) {
	b.mu.Lock()
	delete(b.subs, s)
	b.mu.Unlock()
}

// subscription — активная подписка.
type subscription struct {
	b       *Broker
	client  *kgo.Client
	group   string
	policy  policy
	handler broker.Handler
	opts    broker.SubOptions
	ctx     context.Context
	cancel  context.CancelFunc
	done    chan struct{}
	once    sync.Once
}

// subscription реализует broker.Subscription.
var _ broker.Subscription = (*subscription)(nil)

// Close останавливает потребителя и закрывает его клиента. Идемпотентна.
func (s *subscription) Close() error {
	s.cancel()
	<-s.done
	s.finish()
	return nil
}

// finish закрывает клиента и снимает подписку с учёта ровно один раз: и из
// цикла опроса (в том числе при отмене родительского контекста), и из Close.
func (s *subscription) finish() {
	s.once.Do(func() {
		s.client.CloseAllowingRebalance()
		s.b.removeSubscription(s)
	})
}

// run — цикл опроса: получить партию, обработать, закоммитить, разрешить
// ребаланс. Пока BlockRebalanceOnPoll не разрешён, партиции остаются за
// потребителем, поэтому коммит после обработки соответствует обработанным
// записям.
func (s *subscription) run() {
	defer close(s.done)
	defer s.finish()

	sem := make(chan struct{}, s.opts.Workers)
	for {
		// Ошибки фетчей (например, UnknownTopicOrPartition, пока не
		// обновились метаданные) franz-go повторяет сам; драйверу остаётся
		// обработать пришедшие записи.
		fetches := s.client.PollFetches(s.ctx)
		if s.ctx.Err() != nil || fetches.IsClientClosed() {
			return
		}

		var batch []*kgo.Record
		fetches.EachRecord(func(r *kgo.Record) { batch = append(batch, r) })
		if len(batch) > 0 {
			handled := s.process(sem, batch)
			if len(handled) > 0 && s.ctx.Err() == nil {
				// Ошибка коммита не фатальна: незакоммиченные записи
				// вернутся после рестарта или ребаланса.
				_ = s.client.CommitRecords(s.ctx, handled...)
			}
		}

		if s.ctx.Err() != nil {
			return
		}
		s.client.AllowRebalance()
	}
}

// process вызывает хендлер для каждой записи партии, но не более len(sem)
// одновременно, и возвращает записи, которые можно коммитить: успешные и
// переизданные в retry/DLQ.
func (s *subscription) process(sem chan struct{}, batch []*kgo.Record) []*kgo.Record {
	var (
		mu       sync.Mutex
		wg       sync.WaitGroup
		commited = make([]*kgo.Record, 0, len(batch))
	)

	for _, rec := range batch {
		select {
		case sem <- struct{}{}:
		case <-s.ctx.Done():
			wg.Wait()
			return commited
		}
		wg.Add(1)
		go func(rec *kgo.Record) {
			defer wg.Done()
			defer func() { <-sem }()
			if s.handle(s.recordMessage(rec)) {
				mu.Lock()
				commited = append(commited, rec)
				mu.Unlock()
			}
		}(rec)
	}
	wg.Wait()
	return commited
}

// handle обрабатывает одно сообщение и сообщает, можно ли коммитить исходную
// запись. false означает «не коммитить»: обработка прервана отменой контекста
// или не удалось переиздать сообщение в retry/DLQ.
//
// На каждую операцию (handle, retry, dlq) отправляется событие
// broker.Observer; у события retry/dlq Err — результат переопубликации.
func (s *subscription) handle(m broker.Message) bool {
	start := time.Now()
	err := s.handler(s.ctx, m)
	broker.NotifyObservers(s.ctx, broker.Event{
		Broker:   brokerName,
		Topic:    m.Topic,
		Group:    s.group,
		Op:       broker.OpHandle,
		Attempt:  m.Attempt,
		Duration: time.Since(start),
		Err:      err,
	})
	if err == nil {
		return true
	}

	out := s.policy.fail(m, err)
	if out.drop {
		// DLQ для DLQ-топика запрещён: переопубликовать некуда, повтор
		// зациклил бы сообщение. Это инцидент, а не штатный retry.
		slog.Error("kafka: DLQ handler failed; dead-lettering is disabled for DLQ topics (incident)",
			"topic", m.Topic, "group", s.group, "attempt", m.Attempt, "error", err)
		return true
	}
	if out.delay > 0 {
		timer := time.NewTimer(out.delay)
		select {
		case <-timer.C:
		case <-s.ctx.Done():
			timer.Stop()
			return false
		}
	}

	op := broker.OpRetry
	if out.dlq {
		op = broker.OpDLQ
		// Полный текст ошибки — в лог: в DLQ уходят код и тип (C-06).
		slog.Warn("kafka: message moved to DLQ",
			"topic", m.Topic, "dlq", out.msg.Topic, "group", s.group, "attempt", m.Attempt, "error", err)
	}
	start = time.Now()
	pubErr := s.b.publish(s.ctx, []broker.Message{out.msg})
	broker.NotifyObservers(s.ctx, broker.Event{
		Broker:   brokerName,
		Topic:    out.msg.Topic,
		Group:    s.group,
		Op:       op,
		Attempt:  out.msg.Attempt,
		Duration: time.Since(start),
		Err:      pubErr,
	})
	if pubErr != nil {
		return false
	}
	return true
}

// recordMessage конвертирует запись в сообщение core с учётом её топика:
// flecta-attempt принимается только из retry-топика этой подписки.
func (s *subscription) recordMessage(r *kgo.Record) broker.Message {
	return fromRecord(r, s.policy.retryTopic, s.policy.retries)
}

// toRecord превращает сообщение core в запись Kafka. Заголовки сортируются,
// чтобы порядок записей был воспроизводимым.
func toRecord(m broker.Message) *kgo.Record {
	r := &kgo.Record{Topic: m.Topic, Value: m.Body, Timestamp: m.Timestamp}
	if m.Key != "" {
		r.Key = []byte(m.Key)
	}

	headers := m.Headers
	if _, ok := headers[broker.HeaderAttempt]; !ok && m.Attempt > 0 {
		headers = make(map[string]string, len(m.Headers)+1)
		maps.Copy(headers, m.Headers)
		headers[broker.HeaderAttempt] = strconv.Itoa(m.Attempt)
	}
	if len(headers) > 0 {
		r.Headers = make([]kgo.RecordHeader, 0, len(headers))
		for _, key := range slices.Sorted(maps.Keys(headers)) {
			r.Headers = append(r.Headers, kgo.RecordHeader{Key: key, Value: []byte(headers[key])})
		}
	}
	return r
}

// fromRecord превращает запись Kafka в сообщение core.
//
// Номер попытки принимается только из retry-топика подписки: заголовок
// flecta-attempt выставляет издатель, и в основном топике значение больше
// MaxRetries — подделка (сообщение ушло бы в DLQ с первой ошибки, а не после
// повторов). Недоверенный заголовок политикой не учитывается: в сообщении он
// остаётся видимым потребителю и оператору (например, у DLQ-копии), а
// Message.Attempt всегда содержит проверенное значение.
func fromRecord(r *kgo.Record, retryTopic string, maxRetries int) broker.Message {
	m := broker.Message{Topic: r.Topic, Body: r.Value, Timestamp: r.Timestamp}
	if len(r.Key) > 0 {
		m.Key = string(r.Key)
	}
	if len(r.Headers) > 0 {
		m.Headers = make(map[string]string, len(r.Headers))
		for _, h := range r.Headers {
			m.Headers[h.Key] = string(h.Value)
		}
	}

	attempt := 0
	if retryTopic != "" && r.Topic == retryTopic && m.Headers != nil {
		attempt = trustedAttempt(m.Headers[broker.HeaderAttempt], maxRetries, r.Topic)
	}
	m.Attempt = attempt
	return m
}

// trustedAttempt проверяет flecta-attempt из доверенного (retry) топика:
// мусор и отрицательные значения — 0, значение больше maxRetries считается
// подделкой и игнорируется с предупреждением в лог.
func trustedAttempt(raw string, maxRetries int, topic string) int {
	if raw == "" {
		return 0
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return 0
	}
	if maxRetries < 0 {
		maxRetries = 0
	}
	if n > maxRetries {
		slog.Warn("kafka: ignoring flecta-attempt above MaxRetries (possible header forgery)",
			"topic", topic, "attempt", n, "max_retries", maxRetries)
		return 0
	}
	return n
}

type moduleKey struct{}

// Module возвращает stateless-бандл kafka (секция flecta.kafka и *Broker).
func Module() flecta.Component {
	return flecta.Module(
		flecta.Config[Section](flecta.Path("kafka")),
		flecta.Of(newFromSection),
	)
}

// Enable регистрирует секцию flecta.kafka и компонент *Broker в flecta.
// Идемпотентен до вызова flecta.ResetRegistry.
func Enable() {
	flecta.UseOnce(moduleKey{}, Module())
}

// newFromSection создаёт брокера по секции flecta.kafka. Нужен, потому что
// New вариативен, а DI не поддерживает вариативные конструкторы.
func newFromSection(_ context.Context, cfg *Section) (*Broker, error) {
	return New(cfg)
}
