package redis

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/baibeicha/flecta/config"
)

// writeTestCert генерирует самоподписанный сертификат и ключ во временном
// каталоге. Сертификат годится и как CA, и как клиентская пара: он подписан
// сам собой.
func writeTestCert(t *testing.T) (certFile, keyFile string, cert *x509.Certificate) {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "flecta-redis-test"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		DNSNames:              []string{"redis.internal", "localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	cert, err = x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse certificate: %v", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}

	dir := t.TempDir()
	certFile = filepath.Join(dir, "cert.pem")
	keyFile = filepath.Join(dir, "key.pem")
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	if err := os.WriteFile(certFile, certPEM, 0o600); err != nil {
		t.Fatalf("write cert: %v", err)
	}
	if err := os.WriteFile(keyFile, keyPEM, 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	return certFile, keyFile, cert
}

func TestIsLoopbackAddr(t *testing.T) {
	tests := []struct {
		addr string
		want bool
	}{
		{addr: "localhost:6379", want: true},
		{addr: "LOCALHOST:6379", want: true},
		{addr: "localhost", want: true},
		{addr: "localhost.", want: true},
		{addr: "app.localhost:6379", want: true},
		{addr: "127.0.0.1:6379", want: true},
		{addr: "127.1.2.3:6379", want: true},
		{addr: "[::1]:6379", want: true},
		{addr: "[::1]", want: true},
		{addr: "::1", want: true},
		{addr: ":6379", want: true}, // пустой хост — локальная система
		{addr: " localhost:6379 ", want: true},
		{addr: "redis.internal:6379", want: false},
		{addr: "redis.internal", want: false},
		{addr: "10.1.2.3:6379", want: false},
		{addr: "192.0.2.10:6379", want: false},
		{addr: "0.0.0.0:6379", want: false},
		{addr: "[2001:db8::1]:6379", want: false},
		{addr: "", want: true},
	}
	for _, tc := range tests {
		if got := isLoopbackAddr(tc.addr); got != tc.want {
			t.Errorf("isLoopbackAddr(%q) = %v, want %v", tc.addr, got, tc.want)
		}
	}
}

func TestTLSConfig(t *testing.T) {
	certFile, keyFile, caCert := writeTestCert(t)

	t.Run("plaintext by default", func(t *testing.T) {
		conf, err := tlsConfig(nil)
		if err != nil || conf != nil {
			t.Fatalf("tlsConfig(nil) = %v, %v; want nil, nil", conf, err)
		}
	})

	t.Run("empty section enables tls with system roots", func(t *testing.T) {
		conf, err := tlsConfig(&TLSSection{})
		if err != nil {
			t.Fatalf("tlsConfig: %v", err)
		}
		if conf == nil || conf.RootCAs != nil || conf.InsecureSkipVerify {
			t.Fatalf("conf = %+v, want TLS with system roots", conf)
		}
		if conf.MinVersion < tls.VersionTLS12 {
			t.Fatalf("MinVersion = %x, want >= TLS 1.2", conf.MinVersion)
		}
	})

	t.Run("allow_insecure alone is not tls", func(t *testing.T) {
		conf, err := tlsConfig(&TLSSection{AllowInsecure: true})
		if err != nil || conf != nil {
			t.Fatalf("tlsConfig = %v, %v; want nil, nil", conf, err)
		}
	})

	t.Run("ca and client pair", func(t *testing.T) {
		conf, err := tlsConfig(&TLSSection{
			CAFile:     certFile,
			CertFile:   certFile,
			KeyFile:    keyFile,
			ServerName: "redis.internal",
		})
		if err != nil {
			t.Fatalf("tlsConfig: %v", err)
		}
		if conf == nil || conf.RootCAs == nil || len(conf.Certificates) != 1 {
			t.Fatalf("conf = %+v, want CA pool and client cert", conf)
		}
		if conf.ServerName != "redis.internal" {
			t.Errorf("ServerName = %q, want redis.internal", conf.ServerName)
		}
		if conf.InsecureSkipVerify {
			t.Error("InsecureSkipVerify = true, want false")
		}
		if len(conf.Certificates[0].Certificate) == 0 {
			t.Error("client certificate is empty")
		}
		// RootCAs действительно доверяет сертификату из ca_file.
		if _, err := caCert.Verify(x509.VerifyOptions{
			Roots:   conf.RootCAs,
			DNSName: "redis.internal",
		}); err != nil {
			t.Fatalf("ca_file is not trusted: %v", err)
		}
	})

	t.Run("insecure skip verify", func(t *testing.T) {
		conf, err := tlsConfig(&TLSSection{InsecureSkipVerify: true, ServerName: "redis.internal"})
		if err != nil {
			t.Fatalf("tlsConfig: %v", err)
		}
		if !conf.InsecureSkipVerify {
			t.Fatal("InsecureSkipVerify = false, want true")
		}
		if conf.RootCAs != nil || len(conf.Certificates) != 0 {
			t.Fatalf("conf = %+v, want bare TLS", conf)
		}
	})

	t.Run("server name enables tls without flag", func(t *testing.T) {
		// Параметры TLS не должны игнорироваться молча.
		conf, err := tlsConfig(&TLSSection{ServerName: "redis.internal"})
		if err != nil || conf == nil || conf.ServerName != "redis.internal" {
			t.Fatalf("tlsConfig = %+v, %v; want TLS config", conf, err)
		}
	})

	t.Run("cert without key", func(t *testing.T) {
		_, err := tlsConfig(&TLSSection{CertFile: certFile})
		if err == nil || !strings.Contains(err.Error(), "cert_file") {
			t.Fatalf("err = %v, want cert_file/key_file error", err)
		}
	})

	t.Run("key without cert", func(t *testing.T) {
		_, err := tlsConfig(&TLSSection{KeyFile: keyFile})
		if err == nil || !strings.Contains(err.Error(), "cert_file") {
			t.Fatalf("err = %v, want cert_file/key_file error", err)
		}
	})

	t.Run("invalid ca", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "ca.pem")
		if err := os.WriteFile(path, []byte("not a certificate"), 0o600); err != nil {
			t.Fatalf("write ca: %v", err)
		}
		_, err := tlsConfig(&TLSSection{CAFile: path})
		if err == nil || !strings.Contains(err.Error(), "contains no certificates") {
			t.Fatalf("err = %v, want invalid ca_file error", err)
		}
	})

	t.Run("missing ca", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "absent-ca.pem")
		_, err := tlsConfig(&TLSSection{CAFile: path})
		if err == nil || !strings.Contains(err.Error(), "read ca_file") {
			t.Fatalf("err = %v, want read ca_file error", err)
		}
	})

	t.Run("missing key pair files", func(t *testing.T) {
		dir := t.TempDir()
		_, err := tlsConfig(&TLSSection{
			CertFile: filepath.Join(dir, "absent.crt"),
			KeyFile:  filepath.Join(dir, "absent.key"),
		})
		if err == nil || !strings.Contains(err.Error(), "load key pair") {
			t.Fatalf("err = %v, want load key pair error", err)
		}
	})
}

func TestOptionsFromSectionTLS(t *testing.T) {
	certFile, keyFile, _ := writeTestCert(t)

	cfg := &Section{
		Addr:     "redis.internal:6380",
		Username: "user",
		Password: config.Secret("pass"),
		DB:       3,
		TLS: &TLSSection{
			CAFile:             certFile,
			CertFile:           certFile,
			KeyFile:            keyFile,
			ServerName:         "redis.internal",
			InsecureSkipVerify: true,
		},
	}
	opts, err := optionsFromSection(cfg)
	if err != nil {
		t.Fatalf("optionsFromSection: %v", err)
	}
	if opts.Addr != "redis.internal:6380" || opts.Username != "user" ||
		opts.Password != "pass" || opts.DB != 3 {
		t.Fatalf("options = %+v, want section fields", opts)
	}
	if opts.TLSConfig == nil {
		t.Fatal("TLSConfig = nil, want TLS from section")
	}
	if opts.TLSConfig.ServerName != "redis.internal" || !opts.TLSConfig.InsecureSkipVerify {
		t.Fatalf("TLSConfig = %+v, want section values", opts.TLSConfig)
	}
	if opts.TLSConfig.RootCAs == nil || len(opts.TLSConfig.Certificates) != 1 {
		t.Fatalf("TLSConfig = %+v, want CA pool and client cert", opts.TLSConfig)
	}
}

func TestOptionsFromSectionLoopbackWithoutTLS(t *testing.T) {
	for _, addr := range []string{
		"", // значение по умолчанию — localhost
		"localhost:6379",
		"127.0.0.1:6379",
		"127.0.0.53:6379",
		"[::1]:6379",
		":6379",
	} {
		cfg := &Section{Addr: addr}
		opts, err := optionsFromSection(cfg)
		if err != nil {
			t.Errorf("optionsFromSection(addr=%q): %v", addr, err)
			continue
		}
		want := addr
		if want == "" {
			want = DefaultAddr
		}
		if opts.Addr != want {
			t.Errorf("optionsFromSection(addr=%q).Addr = %q, want %q", addr, opts.Addr, want)
		}
		if opts.TLSConfig != nil {
			t.Errorf("optionsFromSection(addr=%q).TLSConfig = %+v, want nil", addr, opts.TLSConfig)
		}
	}
}

func TestOptionsFromSectionNonLoopbackRequiresTLS(t *testing.T) {
	for _, addr := range []string{
		"redis.internal:6379",
		"redis.internal",
		"10.1.2.3:6379",
		"192.0.2.10:6379",
		"0.0.0.0:6379",
		"[2001:db8::1]:6379",
	} {
		opts, err := optionsFromSection(&Section{Addr: addr})
		if err == nil {
			t.Errorf("optionsFromSection(addr=%q) = %+v, nil; want plaintext policy error", addr, opts)
			continue
		}
		if !strings.Contains(err.Error(), "not loopback") {
			t.Errorf("optionsFromSection(addr=%q) error = %v, want not loopback", addr, err)
		}
	}
}

func TestOptionsFromSectionTLSOutsideLoopback(t *testing.T) {
	// TLS-секция снимает требование loopback; сеть не нужна.
	opts, err := optionsFromSection(&Section{
		Addr: "redis.internal:6379",
		TLS:  &TLSSection{ServerName: "redis.internal"},
	})
	if err != nil {
		t.Fatalf("optionsFromSection: %v", err)
	}
	if opts.TLSConfig == nil || opts.TLSConfig.ServerName != "redis.internal" {
		t.Fatalf("TLSConfig = %+v, want TLS from section", opts.TLSConfig)
	}
}

func TestOptionsFromSectionAllowInsecure(t *testing.T) {
	for _, addr := range []string{"redis.internal:6379", "192.0.2.10:6379"} {
		opts, err := optionsFromSection(&Section{
			Addr: addr,
			TLS:  &TLSSection{AllowInsecure: true},
		})
		if err != nil {
			t.Fatalf("optionsFromSection(addr=%q): %v", addr, err)
		}
		if opts.TLSConfig != nil {
			t.Fatalf("optionsFromSection(addr=%q).TLSConfig = %+v, want plaintext", addr, opts.TLSConfig)
		}
	}
}

func TestOptionsFromSectionErrors(t *testing.T) {
	if _, err := optionsFromSection(nil); err == nil || !strings.Contains(err.Error(), "nil config") {
		t.Fatalf("optionsFromSection(nil) error = %v, want nil config", err)
	}

	// Ошибка TLS-секции важнее loopback: конфиг проверяется целиком.
	_, err := optionsFromSection(&Section{
		Addr: "localhost:6379",
		TLS:  &TLSSection{CAFile: filepath.Join(t.TempDir(), "absent-ca.pem")},
	})
	if err == nil || !strings.Contains(err.Error(), "ca_file") {
		t.Fatalf("optionsFromSection with broken tls error = %v, want ca_file", err)
	}
}
