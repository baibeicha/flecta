package kafka

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/config"
)

// writeTestCert генерирует самоподписанный сертификат и ключ во временном
// каталоге. Сертификат годится и как клиентская пара, и как CA: он подписан
// сам собой.
func writeTestCert(t *testing.T) (certFile, keyFile string) {
	t.Helper()

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "flecta-test"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		DNSNames:              []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}

	dir := t.TempDir()
	certFile = filepath.Join(dir, "cert.pem")
	keyFile = filepath.Join(dir, "key.pem")
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	if err := os.WriteFile(certFile, certPEM, 0o600); err != nil {
		t.Fatalf("write cert: %v", err)
	}
	if err := os.WriteFile(keyFile, keyPEM, 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	return certFile, keyFile
}

func TestTLSConfig(t *testing.T) {
	certFile, keyFile := writeTestCert(t)

	t.Run("plaintext by default", func(t *testing.T) {
		conf, err := (Section{}).tlsConfig()
		if err != nil || conf != nil {
			t.Fatalf("conf=%v err=%v, want nil/nil", conf, err)
		}
	})

	t.Run("enabled with system roots", func(t *testing.T) {
		conf, err := (Section{TLS: &TLSSection{Enabled: true, ServerName: "broker"}}).tlsConfig()
		if err != nil {
			t.Fatalf("tlsConfig: %v", err)
		}
		if conf == nil || conf.RootCAs != nil {
			t.Fatalf("conf = %+v, want system roots", conf)
		}
		if conf.ServerName != "broker" || conf.MinVersion < tls.VersionTLS12 {
			t.Fatalf("conf = %+v", conf)
		}
	})

	t.Run("ca and client pair", func(t *testing.T) {
		conf, err := (Section{TLS: &TLSSection{
			Enabled:    true,
			CAFile:     certFile, // самоподписанный сертификат — собственный CA
			CertFile:   certFile,
			KeyFile:    keyFile,
			ServerName: "localhost",
		}}).tlsConfig()
		if err != nil {
			t.Fatalf("tlsConfig: %v", err)
		}
		if conf.RootCAs == nil || len(conf.Certificates) != 1 {
			t.Fatalf("conf = %+v, want CA pool and client cert", conf)
		}
	})

	t.Run("insecure skip verify", func(t *testing.T) {
		conf, err := (Section{TLS: &TLSSection{Enabled: true, InsecureSkipVerify: true}}).tlsConfig()
		if err != nil {
			t.Fatalf("tlsConfig: %v", err)
		}
		if !conf.InsecureSkipVerify {
			t.Fatalf("InsecureSkipVerify = false, want true")
		}
	})

	t.Run("options enable tls without flag", func(t *testing.T) {
		// Параметры TLS не должны игнорироваться молча.
		conf, err := (Section{TLS: &TLSSection{CAFile: certFile}}).tlsConfig()
		if err != nil {
			t.Fatalf("tlsConfig: %v", err)
		}
		if conf == nil || conf.RootCAs == nil {
			t.Fatalf("conf = %+v, want CA pool", conf)
		}
	})

	t.Run("missing ca file", func(t *testing.T) {
		_, err := (Section{TLS: &TLSSection{
			Enabled: true,
			CAFile:  filepath.Join(t.TempDir(), "absent-ca.pem"),
		}}).tlsConfig()
		if err == nil || !strings.Contains(err.Error(), "ca_file") {
			t.Fatalf("err = %v, want ca_file error", err)
		}
	})

	t.Run("cert without key", func(t *testing.T) {
		if _, err := (Section{TLS: &TLSSection{Enabled: true, CertFile: certFile}}).tlsConfig(); err == nil {
			t.Fatal("cert without key must fail")
		}
	})

	t.Run("key without cert", func(t *testing.T) {
		if _, err := (Section{TLS: &TLSSection{Enabled: true, KeyFile: keyFile}}).tlsConfig(); err == nil {
			t.Fatal("key without cert must fail")
		}
	})

	t.Run("missing cert pair files", func(t *testing.T) {
		dir := t.TempDir()
		_, err := (Section{TLS: &TLSSection{
			Enabled:  true,
			CertFile: filepath.Join(dir, "absent.crt"),
			KeyFile:  filepath.Join(dir, "absent.key"),
		}}).tlsConfig()
		if err == nil {
			t.Fatal("missing cert pair must fail")
		}
	})
}

func TestSASLMechanism(t *testing.T) {
	cases := []struct {
		name      string
		mechanism string
		want      string
	}{
		{name: "default plain", mechanism: "", want: "PLAIN"},
		{name: "plain", mechanism: SASLPlain, want: "PLAIN"},
		{name: "scram sha 256", mechanism: SASLScramSHA256, want: "SCRAM-SHA-256"},
		{name: "scram sha 512", mechanism: SASLScramSHA512, want: "SCRAM-SHA-512"},
		{name: "case insensitive", mechanism: "SCRAM-SHA-512", want: "SCRAM-SHA-512"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mech, err := (Section{SASL: &SASLSection{
				Mechanism: tc.mechanism,
				Username:  "user",
				Password:  config.Secret("pass"),
			}}).saslMechanism()
			if err != nil {
				t.Fatalf("saslMechanism: %v", err)
			}
			if mech == nil || mech.Name() != tc.want {
				t.Fatalf("mechanism = %v, want %s", mech, tc.want)
			}
		})
	}
}

func TestSASLValidation(t *testing.T) {
	cases := []struct {
		name string
		sasl *SASLSection
	}{
		{name: "no username and password", sasl: &SASLSection{Mechanism: SASLPlain}},
		{name: "no username", sasl: &SASLSection{Mechanism: SASLPlain, Password: config.Secret("pass")}},
		{name: "no password", sasl: &SASLSection{Mechanism: SASLPlain, Username: "user"}},
		{name: "unknown mechanism", sasl: &SASLSection{
			Mechanism: "gssapi",
			Username:  "user",
			Password:  config.Secret("pass"),
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := (Section{SASL: tc.sasl}).saslMechanism(); err == nil {
				t.Fatal("expected validation error")
			}
			if _, err := New(&Section{AllowPlaintext: true, Brokers: []string{noBroker}, SASL: tc.sasl}); err == nil {
				t.Fatal("New must reject invalid SASL section")
			}
		})
	}
}

// TestConfigApplied проверяет, что TLS/SASL из Section попадают в опции
// клиента: New не требует живого брокера, поэтому достаточно проверить
// количество собранных опций и ошибки валидации.
func TestConfigApplied(t *testing.T) {
	section := Section{
		Brokers: []string{noBroker},
		TLS:     &TLSSection{Enabled: true, InsecureSkipVerify: true},
		SASL:    &SASLSection{Mechanism: SASLScramSHA256, Username: "user", Password: config.Secret("pass")},
	}
	opts, err := section.dialOptions()
	if err != nil {
		t.Fatalf("dialOptions: %v", err)
	}
	if len(opts) != 2 {
		t.Fatalf("dialOptions = %d, want 2 (TLS+SASL)", len(opts))
	}

	b, err := New(&section)
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	defer func() { _ = b.Close(context.Background()) }()
	if len(b.dialOpts) != 2 {
		t.Fatalf("dialOpts = %d, want 2", len(b.dialOpts))
	}

	plain := Section{AllowPlaintext: true, Brokers: []string{noBroker}}
	if opts, err := plain.dialOptions(); err != nil || len(opts) != 0 {
		t.Fatalf("plaintext dialOptions = %d, err = %v", len(opts), err)
	}
}

// TestSASLDefaults проверяет, что пустой mechanism нормализуется в plain, а
// исходная секция не мутируется.
func TestSASLDefaults(t *testing.T) {
	cfg := &Section{
		Brokers: []string{noBroker},
		SASL:    &SASLSection{Username: "user", Password: config.Secret("pass")},
	}
	got := cfg.withDefaults()
	if got.SASL == nil || got.SASL.Mechanism != SASLPlain {
		t.Fatalf("mechanism = %+v, want %q", got.SASL, SASLPlain)
	}
	if cfg.SASL.Mechanism != "" {
		t.Fatalf("исходная секция мутирована: %q", cfg.SASL.Mechanism)
	}
}

// TestConfigTLSAndSASL проверяет, что поля tls/sasl доезжают из файла конфига
// через DI до секции брокера и превращаются в опции соединения. Живой Kafka не
// нужен: клиент подключается лениво.
func TestConfigTLSAndSASL(t *testing.T) {
	reset := func() {
		flecta.ResetRegistry()
		enableOnce = sync.Once{}
	}
	reset()
	t.Cleanup(reset)
	Enable()

	path := filepath.Join(t.TempDir(), "config.json")
	cfg := `{"flecta":{"kafka":{
		"brokers":["` + noBroker + `"],
		"tls":{"enabled":true,"insecure_skip_verify":true},
		"sasl":{"mechanism":"scram-sha-512","username":"user","password":"secret"}
	}}}`
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	app := flecta.New(flecta.WithConfig(path))
	ctx := context.Background()
	if err := app.Build(ctx); err != nil {
		t.Fatalf("build: %v", err)
	}
	t.Cleanup(func() { _ = app.Close(context.WithoutCancel(ctx)) })

	kb, err := app.Container().Resolve[*Broker]()
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if kb.cfg.TLS == nil || !kb.cfg.TLS.Enabled || !kb.cfg.TLS.InsecureSkipVerify {
		t.Fatalf("tls section not applied: %+v", kb.cfg.TLS)
	}
	if kb.cfg.SASL == nil || kb.cfg.SASL.Mechanism != SASLScramSHA512 ||
		kb.cfg.SASL.Username != "user" || kb.cfg.SASL.Password.Reveal() != "secret" {
		t.Fatalf("sasl section not applied: %+v", kb.cfg.SASL)
	}
	if len(kb.dialOpts) != 2 {
		t.Fatalf("dialOpts = %d, want 2 (TLS+SASL)", len(kb.dialOpts))
	}
}

// TestPlaintextRequiresExplicitAllow: без TLS Kafka не стартует, пока явно не
// разрешён plaintext (C-01/WP3).
func TestPlaintextRequiresExplicitAllow(t *testing.T) {
	if _, err := New(&Section{Brokers: []string{noBroker}}); err == nil || !strings.Contains(err.Error(), "allow_plaintext") {
		t.Fatalf("plaintext without opt-in: %v", err)
	}
	b, err := New(&Section{Brokers: []string{noBroker}, AllowPlaintext: true})
	if err != nil {
		t.Fatalf("explicit allow_plaintext: %v", err)
	}
	_ = b.Close(context.Background())
}
