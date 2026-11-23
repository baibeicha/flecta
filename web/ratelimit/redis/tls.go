package redis

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strings"

	"github.com/redis/go-redis/v9"
)

// TLSSection — параметры TLS-подключения к Redis (Section.TLS).
//
// Секция включает TLS, если задан хотя бы один её параметр, кроме
// AllowInsecure: параметры безопасности не игнорируются молча. Пустая
// не-nil секция тоже включает TLS с системными корневыми сертификатами;
// единственное поле allow_insecure — наоборот, разрешает plaintext вне
// loopback и TLS не включает. Без CAFile используются системные корневые
// сертификаты. CertFile/KeyFile задаются только парой и включают mTLS.
type TLSSection struct {
	// CAFile — PEM-файл доверенных корневых сертификатов; заменяет системные.
	CAFile string `json:"ca_file"`
	// CertFile и KeyFile — клиентский сертификат и ключ для mTLS.
	CertFile string `json:"cert_file"`
	KeyFile  string `json:"key_file"`
	// ServerName — имя, проверяемое в сертификате сервера; пустое — имя из
	// адреса подключения.
	ServerName string `json:"server_name"`
	// InsecureSkipVerify отключает проверку сертификата сервера (только для
	// разработки).
	InsecureSkipVerify bool `json:"insecure_skip_verify"`
	// AllowInsecure разрешает plaintext-подключение к Redis вне loopback,
	// когда TLS не настроен. Loopback разрешён без TLS всегда.
	AllowInsecure bool `json:"allow_insecure"`
}

// active сообщает, включает ли секция TLS.
//
// Заполненный параметр включает TLS всегда. Пустая не-nil секция означает
// явное «TLS с системными корнями», а вот одна лишь allow_insecure — это
// разрешение plaintext, а не TLS.
func (t *TLSSection) active() bool {
	if t == nil {
		return false
	}
	if t.CAFile != "" || t.CertFile != "" || t.KeyFile != "" ||
		t.ServerName != "" || t.InsecureSkipVerify {
		return true
	}
	return !t.AllowInsecure
}

// allowInsecure сообщает, разрешён ли plaintext вне loopback.
func (t *TLSSection) allowInsecure() bool { return t != nil && t.AllowInsecure }

// optionsFromSection собирает параметры клиента Redis и проверяет политику
// транспорта: TLS, если он задан в секции, иначе loopback; plaintext вне
// loopback допускается только при явном allow_insecure.
//
// Проверка выполняется до создания клиента и до сети: неверная TLS-секция или
// plaintext-адрес вне loopback дают ошибку, а не молчаливое небезопасное
// подключение.
func optionsFromSection(cfg *Section) (*redis.Options, error) {
	if cfg == nil {
		return nil, errors.New("ratelimit/redis: nil config")
	}
	addr := cfg.Addr
	if addr == "" {
		addr = DefaultAddr
	}

	tlsConf, err := tlsConfig(cfg.TLS)
	if err != nil {
		return nil, err
	}
	if tlsConf == nil && !isLoopbackAddr(addr) && !cfg.TLS.allowInsecure() {
		return nil, fmt.Errorf("ratelimit/redis: addr %q is not loopback and tls is not configured: set tls or tls.allow_insecure", addr)
	}

	return &redis.Options{
		Addr:      addr,
		Username:  cfg.Username,
		Password:  cfg.Password.Reveal(),
		DB:        cfg.DB,
		TLSConfig: tlsConf,
	}, nil
}

// tlsConfig строит конфигурацию TLS по секции. nil-результат — TLS не задан
// (plaintext разрешён только для loopback или с allow_insecure).
func tlsConfig(t *TLSSection) (*tls.Config, error) {
	if !t.active() {
		return nil, nil
	}
	if (t.CertFile == "") != (t.KeyFile == "") {
		return nil, errors.New("ratelimit/redis: tls: cert_file and key_file must be set together")
	}

	conf := &tls.Config{
		MinVersion: tls.VersionTLS12,
		ServerName: t.ServerName,
		// Явная опция tls.insecure_skip_verify: только для разработки.
		InsecureSkipVerify: t.InsecureSkipVerify,
	}
	if t.CAFile != "" {
		pool, err := loadCertPool(t.CAFile)
		if err != nil {
			return nil, err
		}
		conf.RootCAs = pool
	}
	if t.CertFile != "" {
		cert, err := tls.LoadX509KeyPair(t.CertFile, t.KeyFile)
		if err != nil {
			return nil, fmt.Errorf("ratelimit/redis: tls: load key pair: %w", err)
		}
		conf.Certificates = []tls.Certificate{cert}
	}
	return conf, nil
}

// loadCertPool читает PEM-файл CA и возвращает пул только из этих корней:
// при явно заданном CAFile системные корни не используются.
func loadCertPool(path string) (*x509.CertPool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("ratelimit/redis: tls: read ca_file %q: %w", path, err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(data) {
		return nil, fmt.Errorf("ratelimit/redis: tls: ca_file %q contains no certificates", path)
	}
	return pool, nil
}

// isLoopbackAddr сообщает, ведёт ли адрес Redis на loopback: localhost,
// *.localhost, 127.0.0.0/8, ::1 или пустой хост (":6379" — локальная система
// по правилам net).
func isLoopbackAddr(addr string) bool {
	addr = strings.TrimSpace(addr)
	host := addr
	if h, _, err := net.SplitHostPort(addr); err == nil {
		host = h
	} else if strings.HasPrefix(addr, "[") && strings.HasSuffix(addr, "]") {
		// IPv6 без порта: "[::1]".
		host = addr[1 : len(addr)-1]
	}
	if host == "" {
		return true
	}

	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	return ip.Unmap().IsLoopback()
}
