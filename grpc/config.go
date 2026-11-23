package grpc

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Defaults секции flecta.grpc и клиентских подключений. Значения продублированы
// в тегах default для загрузчика конфига; ручные структуры нормализуются в
// NewServer (Addr, размеры сообщений) и NewManager/ClientConfig.UnmarshalJSON
// (клиенты).
const (
	// DefaultAddr — адрес gRPC-сервера по умолчанию.
	DefaultAddr = ":9090"

	// DefaultMaxMsgSize — лимит размера входящего/исходящего сообщения (4 МиБ).
	DefaultMaxMsgSize = 4 << 20

	// DefaultClientTimeout — таймаут одного клиентского вызова по умолчанию.
	DefaultClientTimeout = 10 * time.Second

	// DefaultShutdownTimeout — сколько Close ждёт завершения активных RPC
	// перед принудительным Stop.
	DefaultShutdownTimeout = 10 * time.Second
)

const (
	// requestIDKey — ключ metadata для идентификатора запроса.
	requestIDKey = "x-request-id"

	// authorizationKey — ключ metadata для Bearer-токена.
	authorizationKey = "authorization"
)

// Политика проверки клиентских сертификатов на сервере (TLSSection.ClientAuth).
const (
	// TLSClientAuthNone — клиентский сертификат не запрашивается.
	TLSClientAuthNone = "none"

	// TLSClientAuthRequest — сертификат запрашивается, но не проверяется
	// (tls.RequestClientCert): клиент без сертификата допускается.
	TLSClientAuthRequest = "request"

	// TLSClientAuthRequire — сертификат обязателен и проверяется по ca_file
	// (tls.RequireAndVerifyClientCert).
	TLSClientAuthRequire = "require"

	// TLSClientAuthVerify — синоним require: сертификат обязателен и
	// проверяется по ca_file.
	TLSClientAuthVerify = "verify"
)

// TLSSection — параметры TLS/mTLS для сервера (Section.TLS) и отдельного
// клиента (ClientConfig.TLS).
//
// На сервере TLS включается парой CertFile/KeyFile; CAFile добавляет проверку
// клиентских сертификатов (mTLS), а ClientAuth выбирает её политику. На
// клиенте секция используется при ClientConfig.Insecure=false: CAFile
// заменяет системные корни, ServerName задаёт проверяемое имя, а
// CertFile/KeyFile включают mTLS. Insecure=true принудительно возвращает
// plaintext на обеих сторонах.
type TLSSection struct {
	// CertFile и KeyFile — пути к PEM-файлам сертификата и ключа. На
	// сервере включают TLS, на клиенте — mTLS. Задаются только парой:
	// сертификат без ключа (и наоборот) — ошибка конфигурации.
	CertFile string `json:"cert_file"`
	KeyFile  string `json:"key_file"`

	// CAFile — путь к PEM-файлу доверенных корневых сертификатов. На
	// сервере включает проверку клиентских сертификатов, на клиенте
	// заменяет системные корни (без CAFile используются они).
	CAFile string `json:"ca_file"`

	// ClientAuth — политика клиентских сертификатов на сервере: "none",
	// "request", "require" или "verify". Если CAFile задан, а ClientAuth
	// пуст, применяется require (RequireAndVerifyClientCert). На клиенте
	// поле не используется.
	ClientAuth string `json:"client_auth"`

	// ServerName — имя, проверяемое в сертификате сервера. Пустое значение
	// означает имя из адреса подключения. На сервере не используется.
	ServerName string `json:"server_name"`

	// Insecure принудительно отключает TLS (plaintext), даже если заданы
	// cert_file/key_file/ca_file.
	Insecure bool `json:"insecure"`
}

// Section — секция конфига flecta.grpc.
//
// Plaintext-сервер (без TLS) допускается только при явном Insecure=true:
// отсутствие TLS-секции — ошибка Init, а не молчаливый plaintext. Если TLS нет
// и WithVerifier не передан, дополнительно требуется AllowAnonymous=true:
// анонимная межсервисная площадка не открывается по умолчанию. Reflection
// по умолчанию выключен и включается явно (Reflection) или Debug-режимом;
// health включён, пока его не выключили.
//
// При загрузке из файла булевы поля получают значения из тегов default
// (Health включён). При ручном создании Section нулевые значения означают
// "выключено": включите нужные флаги явно. TLS=nil и Insecure=true — plaintext;
// пара TLS.CertFile/KeyFile включает TLS/mTLS (см. TLSSection).
type Section struct {
	// Addr — адрес, который слушает Server (не клиент).
	Addr       string `json:"addr" default:":9090"`
	Reflection bool   `json:"reflection"`
	Health     bool   `json:"health" default:"true"`
	// Debug включает reflection-сервис (и полезен для отладки). Явный
	// Reflection=true тоже работает; без них reflection не регистрируется.
	Debug          bool `json:"debug"`
	MaxRecvMsgSize int  `json:"max_recv_msg_size" default:"4194304"`
	MaxSendMsgSize int  `json:"max_send_msg_size" default:"4194304"`
	// Insecure разрешает plaintext-транспорт без TLS. Только явное true:
	// отсутствие TLS при Insecure=false — ошибка Init.
	Insecure bool `json:"insecure"`
	// AllowAnonymous разрешает сервер без TLS и без WithVerifier: RPC
	// принимаются анонимно. По умолчанию false — Init возвращает
	// ErrInvalidConfig, чтобы площадка не открывалась молча. При TLS или
	// WithVerifier флаг не нужен.
	AllowAnonymous bool                    `json:"allow_anonymous"`
	TLS            *TLSSection             `json:"tls"`
	Clients        map[string]ClientConfig `json:"clients"`
}

// ClientConfig — параметры именованного клиентского подключения.
//
// Insecure=false (по умолчанию) включает TLS: с TLS=nil — системные корневые
// сертификаты, с TLS.CAFile — только указанные корни, с TLS.ServerName —
// проверка имени, с TLS.CertFile/KeyFile — клиентский сертификат (mTLS).
// Plaintext (Insecure=true или TLS.Insecure=true) требует явного
// AllowPlaintext=true: иначе NewManager вернёт ErrInvalidConfig, и токены не
// уйдут открытым текстом.
type ClientConfig struct {
	Addr     string        `json:"addr" validate:"required"`
	Timeout  time.Duration `json:"timeout" default:"10s"`
	Retries  int           `json:"retries" default:"0"`
	Insecure bool          `json:"insecure"`
	// AllowPlaintext разрешает plaintext-транспорт для этого клиента.
	AllowPlaintext bool        `json:"allow_plaintext"`
	TLS            *TLSSection `json:"tls"`
}

// UnmarshalJSON применяет значения по умолчанию при декодировании клиента
// внутри map Section.Clients: загрузчик конфига не умеет рекурсивно
// подставлять default-теги в элементы мап.
//
// Insecure по умолчанию false: клиент ходит по TLS с системными корнями.
// Plaintext требует явной пары insecure: true + allow_plaintext: true
// (проверяется в normalizeClients). Если задана секция tls, Insecure остаётся
// false — tls-параметры не игнорируются молча.
func (c *ClientConfig) UnmarshalJSON(data []byte) error {
	var wire struct {
		Addr           string      `json:"addr"`
		Timeout        any         `json:"timeout"`
		Retries        *int        `json:"retries"`
		Insecure       *bool       `json:"insecure"`
		AllowPlaintext *bool       `json:"allow_plaintext"`
		TLS            *TLSSection `json:"tls"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}

	out := ClientConfig{
		Addr:    wire.Addr,
		Timeout: DefaultClientTimeout,
		TLS:     wire.TLS,
	}
	if wire.Retries != nil {
		out.Retries = *wire.Retries
	}
	if wire.Insecure != nil {
		out.Insecure = *wire.Insecure
	}
	if wire.AllowPlaintext != nil {
		out.AllowPlaintext = *wire.AllowPlaintext
	}
	switch v := wire.Timeout.(type) {
	case nil:
		// оставляем значение по умолчанию
	case string:
		d, err := time.ParseDuration(v)
		if err != nil {
			return fmt.Errorf("timeout: %w", err)
		}
		out.Timeout = d
	case float64:
		out.Timeout = time.Duration(v)
	case json.Number:
		n, err := v.Int64()
		if err != nil {
			return fmt.Errorf("timeout: %w", err)
		}
		out.Timeout = time.Duration(n)
	default:
		return fmt.Errorf("timeout: unsupported value %T", v)
	}
	*c = out
	return nil
}

// Ошибки конфигурации и менеджера.
var (
	// ErrNilConfig — NewManager получил nil вместо секции.
	ErrNilConfig = errors.New("grpc: nil section")

	// ErrInvalidConfig — некорректная секция (например, пустой addr клиента).
	ErrInvalidConfig = errors.New("grpc: invalid config")

	// ErrUnknownClient — в Section.Clients нет клиента с таким именем.
	ErrUnknownClient = errors.New("grpc: unknown client")

	// ErrNoDefaultClient — нельзя выбрать клиента по умолчанию: в конфиге
	// нет ни "default", ни единственного клиента.
	ErrNoDefaultClient = errors.New("grpc: no default client")

	// ErrManagerClosed — менеджер уже закрыт.
	ErrManagerClosed = errors.New("grpc: manager is closed")

	// ErrServerClosed — сервер уже закрыт и не может быть запущен снова.
	ErrServerClosed = errors.New("grpc: server is closed")
)

// normalizeSection применяет значения по умолчанию к серверной части.
// Булевы флаги ненулевой секции не меняются: false — осознанное выключение.
// Reflection по умолчанию false: отладочный сервис не должен быть открыт
// молча.
func normalizeSection(cfg *Section) Section {
	out := Section{
		Addr:           DefaultAddr,
		Health:         true,
		MaxRecvMsgSize: DefaultMaxMsgSize,
		MaxSendMsgSize: DefaultMaxMsgSize,
	}
	if cfg == nil {
		return out
	}
	out = *cfg
	if out.Addr == "" {
		out.Addr = DefaultAddr
	}
	if out.MaxRecvMsgSize <= 0 {
		out.MaxRecvMsgSize = DefaultMaxMsgSize
	}
	if out.MaxSendMsgSize <= 0 {
		out.MaxSendMsgSize = DefaultMaxMsgSize
	}
	out.TLS = normalizeTLS(out.TLS)
	return out
}

// validateServerConfig проверяет TLS-секцию и транспортную политику: TLS
// включается парой cert_file/key_file, а plaintext допустим только при явном
// insecure: true (Section.Insecure или TLS.Insecure). Отсутствие TLS без этого
// флага — ошибка конфигурации, а не молчаливый plaintext.
func validateServerConfig(cfg *Section) error {
	if err := validateServerTLS(cfg.TLS); err != nil {
		return err
	}
	if cfg == nil {
		return errors.New("tls is not configured: set tls.cert_file/key_file or insecure: true to allow plaintext")
	}
	if cfg.Insecure || (cfg.TLS != nil && cfg.TLS.Insecure) {
		return nil
	}
	if cfg.TLS != nil && cfg.TLS.CertFile != "" && cfg.TLS.KeyFile != "" {
		return nil
	}
	return errors.New("tls is not configured: set tls.cert_file/key_file or insecure: true to allow plaintext")
}

// validateServerAuth требует защиты RPC: TLS, verifier или явное согласие на
// анонимный plaintext. Сервер без TLS и без WithVerifier не поднимается, пока
// не задан allow_anonymous: true — иначе межсервисная площадка открыта
// анонимно по умолчанию.
func validateServerAuth(cfg *Section, verifier Verifier) error {
	if verifier != nil || cfg == nil || cfg.AllowAnonymous || serverHasTLS(cfg) {
		return nil
	}
	return errors.New("plaintext server has no verifier: set tls, pass WithVerifier, or allow_anonymous: true")
}

// serverHasTLS сообщает, что сервер поднимет TLS: cert_file/key_file заданы и
// TLS не отключён через insecure. Условие совпадает с validateServerConfig.
func serverHasTLS(cfg *Section) bool {
	if cfg == nil || cfg.Insecure || cfg.TLS == nil || cfg.TLS.Insecure {
		return false
	}
	return cfg.TLS.CertFile != "" && cfg.TLS.KeyFile != ""
}

// normalizeTLS копирует TLS-секцию и обрезает пробелы в путях и именах.
// Копия нужна, чтобы нормализация не меняла структуру вызывающей стороны.
func normalizeTLS(t *TLSSection) *TLSSection {
	if t == nil {
		return nil
	}
	c := *t
	c.CertFile = strings.TrimSpace(c.CertFile)
	c.KeyFile = strings.TrimSpace(c.KeyFile)
	c.CAFile = strings.TrimSpace(c.CAFile)
	c.ServerName = strings.TrimSpace(c.ServerName)
	c.ClientAuth = strings.TrimSpace(c.ClientAuth)
	return &c
}

// validateTLSPair проверяет, что cert_file и key_file заданы парой.
func validateTLSPair(t *TLSSection) error {
	if t == nil {
		return nil
	}
	if (t.CertFile == "") != (t.KeyFile == "") {
		return errors.New("tls: cert_file and key_file must be set together")
	}
	return nil
}

// normalizeClientAuth приводит client_auth к нижнему регистру и проверяет
// допустимость. Пустая строка — политика по умолчанию (require при CAFile).
func normalizeClientAuth(v string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(v))
	switch s {
	case "", TLSClientAuthNone, TLSClientAuthRequest, TLSClientAuthRequire, TLSClientAuthVerify:
		return s, nil
	}
	return "", fmt.Errorf("tls: unknown client_auth %q, want none, request, require or verify", v)
}

// validateServerTLS проверяет TLS-секцию сервера до открытия listener'а:
// cert/key только парой, client_auth из известных значений, для политик
// request/require/verify обязателен ca_file.
func validateServerTLS(t *TLSSection) error {
	if err := validateTLSPair(t); err != nil {
		return err
	}
	if t == nil {
		return nil
	}
	mode, err := normalizeClientAuth(t.ClientAuth)
	if err != nil {
		return err
	}
	if t.Insecure {
		return nil
	}
	switch mode {
	case TLSClientAuthRequest, TLSClientAuthRequire, TLSClientAuthVerify:
		if t.CAFile == "" {
			return fmt.Errorf("tls: client_auth %q requires ca_file", mode)
		}
	}
	if t.CAFile != "" && t.CertFile == "" {
		return errors.New("tls: ca_file requires cert_file and key_file")
	}
	return nil
}

// normalizeClients копирует и проверяет клиентские конфигурации.
func normalizeClients(clients map[string]ClientConfig) (map[string]ClientConfig, error) {
	if len(clients) == 0 {
		return map[string]ClientConfig{}, nil
	}
	out := make(map[string]ClientConfig, len(clients))
	for name, c := range clients {
		name = strings.TrimSpace(name)
		if name == "" {
			return nil, fmt.Errorf("%w: client name is empty", ErrInvalidConfig)
		}
		if strings.TrimSpace(c.Addr) == "" {
			return nil, fmt.Errorf("%w: client %q: addr is required", ErrInvalidConfig, name)
		}
		c.Addr = strings.TrimSpace(c.Addr)
		c.TLS = normalizeTLS(c.TLS)
		if err := validateTLSPair(c.TLS); err != nil {
			return nil, fmt.Errorf("%w: client %q: %v", ErrInvalidConfig, name, err)
		}
		if err := validateClientTransport(c); err != nil {
			return nil, fmt.Errorf("%w: client %q: %v", ErrInvalidConfig, name, err)
		}
		if c.Timeout <= 0 {
			c.Timeout = DefaultClientTimeout
		}
		if c.Retries < 0 {
			c.Retries = 0
		}
		out[name] = c
	}
	return out, nil
}

// validateClientTransport требует явного allow_plaintext для plaintext:
// Insecure=true или TLS.Insecure=true без него — ошибка конфигурации, а не
// молчаливая отправка Bearer-токенов открытым текстом.
func validateClientTransport(c ClientConfig) error {
	plaintext := c.Insecure || (c.TLS != nil && c.TLS.Insecure)
	if plaintext && !c.AllowPlaintext {
		return errors.New("plaintext transport requires allow_plaintext: true")
	}
	return nil
}
