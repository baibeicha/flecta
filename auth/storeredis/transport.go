package storeredis

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strings"

	"github.com/baibeicha/flecta/auth"
	"github.com/redis/go-redis/v9"
)

// optionsFromSection собирает параметры клиента Redis и проверяет политику
// транспорта: TLS, если он задан в секции, иначе loopback; plaintext вне
// loopback допускается только при явном allow_insecure.
//
// Проверка выполняется до создания клиента и до сети: неверная TLS-секция или
// plaintext-адрес вне loopback дают ошибку, а не молчаливое небезопасное
// подключение.
func optionsFromSection(rc *auth.RedisSection) (*redis.Options, error) {
	if rc == nil {
		return nil, errors.New("auth/storeredis: nil redis section")
	}
	addr := rc.Addr
	if addr == "" {
		addr = DefaultAddr
	}

	tlsConf, err := tlsConfig(rc.TLS)
	if err != nil {
		return nil, err
	}
	if tlsConf == nil && !isLoopbackAddr(addr) && !allowInsecure(rc.TLS) {
		return nil, fmt.Errorf("auth/storeredis: redis addr %q is not loopback and tls is not configured: set tls or tls.allow_insecure", addr)
	}

	return &redis.Options{
		Addr:      addr,
		Username:  rc.Username,
		Password:  rc.Password.Reveal(),
		DB:        rc.DB,
		TLSConfig: tlsConf,
	}, nil
}

// tlsConfig строит конфигурацию TLS по секции. nil-результат — TLS не задан
// (plaintext разрешён только для loopback или с allow_insecure).
func tlsConfig(t *auth.TLSSection) (*tls.Config, error) {
	if !tlsActive(t) {
		return nil, nil
	}
	if (t.CertFile == "") != (t.KeyFile == "") {
		return nil, errors.New("auth/storeredis: tls: cert_file and key_file must be set together")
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
			return nil, fmt.Errorf("auth/storeredis: tls: load key pair: %w", err)
		}
		conf.Certificates = []tls.Certificate{cert}
	}
	return conf, nil
}

// tlsActive сообщает, включает ли секция TLS.
//
// Заполненный параметр включает TLS всегда. Пустая не-nil секция означает
// явное «TLS с системными корнями», а вот одна лишь allow_insecure — это
// разрешение plaintext, а не TLS.
func tlsActive(t *auth.TLSSection) bool {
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
func allowInsecure(t *auth.TLSSection) bool {
	return t != nil && t.AllowInsecure
}

// loadCertPool читает PEM-файл CA и возвращает пул только из этих корней:
// при явно заданном CAFile системные корни не используются.
func loadCertPool(path string) (*x509.CertPool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("auth/storeredis: tls: read ca_file %q: %w", path, err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(data) {
		return nil, fmt.Errorf("auth/storeredis: tls: ca_file %q contains no certificates", path)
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
