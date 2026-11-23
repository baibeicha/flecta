package grpc

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
)

// minTLSVersion — минимальная версия TLS для сервера и клиента (как в
// credentials.NewTLS по умолчанию у Manager до появления TLS-секции).
const minTLSVersion = tls.VersionTLS12

// serverTLSConfig собирает конфигурацию TLS/mTLS сервера.
//
// nil-результат означает plaintext: TLS-секция не задана, пуста или помечена
// Insecure. Если задан CAFile, включается проверка клиентских сертификатов:
// client_auth=request запрашивает сертификат без проверки
// (tls.RequestClientCert), verify/require (и пустое значение по умолчанию)
// требуют валидный сертификат, подписанный одним из CA из CAFile
// (tls.RequireAndVerifyClientCert), none отключает запрос.
//
// Файлы читаются здесь, а не в NewServer: ошибки в путях должны быть видны
// из Init, до запуска Serve (как в web-модуле).
func serverTLSConfig(t *TLSSection) (*tls.Config, error) {
	if t == nil || t.Insecure {
		return nil, nil
	}
	if t.CertFile == "" && t.KeyFile == "" && t.CAFile == "" && t.ClientAuth == "" {
		return nil, nil
	}
	if t.CertFile == "" || t.KeyFile == "" {
		// Сюда же попадает ca_file без сертификата: серверу нечего
		// предъявить клиенту.
		return nil, errors.New("grpc: tls: cert_file and key_file are required to serve TLS")
	}

	cert, err := tls.LoadX509KeyPair(t.CertFile, t.KeyFile)
	if err != nil {
		return nil, fmt.Errorf("grpc: tls: load key pair: %w", err)
	}

	conf := &tls.Config{
		MinVersion:   minTLSVersion,
		Certificates: []tls.Certificate{cert},
	}

	mode, err := normalizeClientAuth(t.ClientAuth)
	if err != nil {
		return nil, fmt.Errorf("grpc: %w", err)
	}
	if t.CAFile == "" {
		if mode != "" && mode != TLSClientAuthNone {
			return nil, fmt.Errorf("grpc: tls: ca_file is required for client_auth %q", mode)
		}
		return conf, nil
	}

	pool, err := loadCertPool(t.CAFile)
	if err != nil {
		return nil, err
	}
	conf.ClientCAs = pool
	switch mode {
	case TLSClientAuthRequest:
		conf.ClientAuth = tls.RequestClientCert
	case TLSClientAuthNone:
		conf.ClientAuth = tls.NoClientCert
	default: // "", verify, require
		conf.ClientAuth = tls.RequireAndVerifyClientCert
	}
	return conf, nil
}

// clientTLSConfig собирает конфигурацию TLS-подключения клиента.
//
// t == nil означает TLS с системными корневыми сертификатами (поведение
// ClientConfig.Insecure=false без TLS-секции). CAFile заменяет системные
// корни, ServerName задаёт проверяемое имя (иначе берётся из адреса), пара
// CertFile/KeyFile включает mTLS.
func clientTLSConfig(t *TLSSection) (*tls.Config, error) {
	conf := &tls.Config{MinVersion: minTLSVersion}
	if t == nil {
		return conf, nil
	}
	if err := validateTLSPair(t); err != nil {
		return nil, fmt.Errorf("grpc: %w", err)
	}

	conf.ServerName = t.ServerName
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
			return nil, fmt.Errorf("grpc: tls: load client key pair: %w", err)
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
		return nil, fmt.Errorf("grpc: tls: read ca_file %q: %w", path, err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(data) {
		return nil, fmt.Errorf("grpc: tls: ca_file %q contains no certificates", path)
	}
	return pool, nil
}
