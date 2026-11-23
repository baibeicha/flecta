package grpc_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/baibeicha/flecta"
	fgrpc "github.com/baibeicha/flecta/grpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	healthv1 "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
)

// testPKI — минимальный CA для TLS-тестов: самоподписанный корень, которым
// подписываются серверные и клиентские сертификаты. crypto/x509 используется
// только в тесте, без внешних утилит и файлов в репозитории.
type testPKI struct {
	dir    string
	cert   *x509.Certificate
	key    *ecdsa.PrivateKey
	CAFile string
}

// newTestPKI создаёт CA и пишет его сертификат в ca.pem.
func newTestPKI(t *testing.T) *testPKI {
	t.Helper()

	dir := t.TempDir()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate CA key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          newSerial(t),
		Subject:               pkix.Name{CommonName: "flecta test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create CA certificate: %v", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse CA certificate: %v", err)
	}
	caFile := filepath.Join(dir, "ca.pem")
	writePEM(t, caFile, "CERTIFICATE", der)
	return &testPKI{dir: dir, cert: cert, key: key, CAFile: caFile}
}

// issue выпускает листовой сертификат, подписанный CA, и возвращает пути к
// PEM-файлам сертификата и ключа.
func (p *testPKI) issue(t *testing.T, name string, usage x509.ExtKeyUsage, ips []net.IP) (certFile, keyFile string) {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate %s key: %v", name, err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          newSerial(t),
		Subject:               pkix.Name{CommonName: name},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{usage},
		BasicConstraintsValid: true,
		DNSNames:              []string{"localhost"},
		IPAddresses:           ips,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, p.cert, &key.PublicKey, p.key)
	if err != nil {
		t.Fatalf("create %s certificate: %v", name, err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatalf("marshal %s key: %v", name, err)
	}

	certFile = filepath.Join(p.dir, name+".crt")
	keyFile = filepath.Join(p.dir, name+".key")
	writePEM(t, certFile, "CERTIFICATE", der)
	writePEM(t, keyFile, "EC PRIVATE KEY", keyDER)
	return certFile, keyFile
}

func newSerial(t *testing.T) *big.Int {
	t.Helper()
	n, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 62))
	if err != nil {
		t.Fatalf("generate serial: %v", err)
	}
	return n
}

func writePEM(t *testing.T, path, blockType string, der []byte) {
	t.Helper()
	data := pem.EncodeToMemory(&pem.Block{Type: blockType, Bytes: der})
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// checkHealth дёргает health-сервис и проверяет статус SERVING.
func checkHealth(ctx context.Context, conn *grpc.ClientConn) error {
	resp, err := healthv1.NewHealthClient(conn).Check(ctx, &healthv1.HealthCheckRequest{})
	if err != nil {
		return err
	}
	if resp.Status != healthv1.HealthCheckResponse_SERVING {
		return fmt.Errorf("health status = %v, want SERVING", resp.Status)
	}
	return nil
}

// ─── TLS ─────────────────────────────────────────────────────────────────

func TestServerTLSWithCA(t *testing.T) {
	pki := newTestPKI(t)
	certFile, keyFile := pki.issue(t, "server", x509.ExtKeyUsageServerAuth, []net.IP{net.ParseIP("127.0.0.1")})

	c := newContainer(t)
	srv := startServer(t, c, &fgrpc.Section{
		Addr:   "127.0.0.1:0",
		Health: true,
		TLS:    &fgrpc.TLSSection{CertFile: certFile, KeyFile: keyFile},
	}, discardLogger())

	// Клиент доверяет только CA из ca_file и проверяет имя из server_name.
	m := newManager(t, map[string]fgrpc.ClientConfig{
		"default": {
			Addr:    srv.Addr(),
			Timeout: 3 * time.Second,
			TLS:     &fgrpc.TLSSection{CAFile: pki.CAFile, ServerName: "localhost"},
		},
	})
	conn, err := m.Default()
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	ctx := context.Background()
	if err := checkHealth(ctx, conn); err != nil {
		t.Fatalf("health check over TLS: %v", err)
	}

	// Без ca_file клиент использует системные корни: самоподписанный CA
	// отвергается на handshake.
	untrusted := newManager(t, map[string]fgrpc.ClientConfig{
		"default": {Addr: srv.Addr(), Timeout: 3 * time.Second},
	})
	badConn, err := untrusted.Default()
	if err != nil {
		t.Fatalf("dial untrusted: %v", err)
	}
	err = checkHealth(ctx, badConn)
	if err == nil {
		t.Fatal("client without ca_file must reject self-signed server")
	}
	if code := status.Code(err); code != codes.Unavailable {
		t.Fatalf("untrusted code = %v, want Unavailable (err=%v)", code, err)
	}
	if !strings.Contains(strings.ToLower(err.Error()), "certificate") {
		t.Fatalf("untrusted error = %v, want certificate verification failure", err)
	}
}

func TestServerMutualTLS(t *testing.T) {
	pki := newTestPKI(t)
	certFile, keyFile := pki.issue(t, "server", x509.ExtKeyUsageServerAuth, []net.IP{net.ParseIP("127.0.0.1")})
	clientCert, clientKey := pki.issue(t, "client", x509.ExtKeyUsageClientAuth, nil)

	c := newContainer(t)
	ctx := context.Background()
	clientTLS := &fgrpc.TLSSection{CAFile: pki.CAFile, ServerName: "localhost"}
	clientTLSWithCert := &fgrpc.TLSSection{
		CAFile:     pki.CAFile,
		ServerName: "localhost",
		CertFile:   clientCert,
		KeyFile:    clientKey,
	}

	// require, verify и пустое значение (по умолчанию при ca_file) требуют
	// клиентский сертификат, подписанный CA из ca_file.
	for _, mode := range []struct{ name, value string }{
		{"require", fgrpc.TLSClientAuthRequire},
		{"verify", fgrpc.TLSClientAuthVerify},
		{"default", ""},
	} {
		t.Run(mode.name, func(t *testing.T) {
			srv := startServer(t, c, &fgrpc.Section{
				Addr:   "127.0.0.1:0",
				Health: true,
				TLS: &fgrpc.TLSSection{
					CertFile:   certFile,
					KeyFile:    keyFile,
					CAFile:     pki.CAFile,
					ClientAuth: mode.value,
				},
			}, discardLogger())

			// Без клиентского сертификата handshake падает.
			noCert := newManager(t, map[string]fgrpc.ClientConfig{
				"default": {Addr: srv.Addr(), Timeout: 3 * time.Second, TLS: clientTLS},
			})
			noCertConn, err := noCert.Default()
			if err != nil {
				t.Fatalf("dial without client cert: %v", err)
			}
			err = checkHealth(ctx, noCertConn)
			if err == nil {
				t.Fatal("mTLS must reject a client without certificate")
			}
			if code := status.Code(err); code != codes.Unavailable {
				t.Fatalf("no client cert code = %v, want Unavailable (err=%v)", code, err)
			}

			// С клиентским сертификатом, подписанным CA, RPC проходит.
			withCert := newManager(t, map[string]fgrpc.ClientConfig{
				"default": {Addr: srv.Addr(), Timeout: 3 * time.Second, TLS: clientTLSWithCert},
			})
			certConn, err := withCert.Default()
			if err != nil {
				t.Fatalf("dial with client cert: %v", err)
			}
			if err := checkHealth(ctx, certConn); err != nil {
				t.Fatalf("health check over mTLS: %v", err)
			}
		})
	}

	// client_auth=request: сертификат запрашивается, но не обязателен.
	requestSrv := startServer(t, c, &fgrpc.Section{
		Addr:   "127.0.0.1:0",
		Health: true,
		TLS: &fgrpc.TLSSection{
			CertFile:   certFile,
			KeyFile:    keyFile,
			CAFile:     pki.CAFile,
			ClientAuth: fgrpc.TLSClientAuthRequest,
		},
	}, discardLogger())
	requestClient := newManager(t, map[string]fgrpc.ClientConfig{
		"default": {Addr: requestSrv.Addr(), Timeout: 3 * time.Second, TLS: clientTLS},
	})
	requestConn, err := requestClient.Default()
	if err != nil {
		t.Fatalf("dial to request server: %v", err)
	}
	if err := checkHealth(ctx, requestConn); err != nil {
		t.Fatalf("health check with client_auth=request: %v", err)
	}
}

func TestServerTLSFromConfig(t *testing.T) {
	pki := newTestPKI(t)
	certFile, keyFile := pki.issue(t, "server", x509.ExtKeyUsageServerAuth, []net.IP{net.ParseIP("127.0.0.1")})

	// Секция flecta.grpc.tls загружается штатным загрузчиком конфига.
	data, err := json.Marshal(map[string]any{"flecta": map[string]any{"grpc": map[string]any{
		"addr":   "127.0.0.1:0",
		"health": true,
		"tls":    map[string]any{"cert_file": certFile, "key_file": keyFile},
	}}})
	if err != nil {
		t.Fatalf("marshal config: %v", err)
	}
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	app := flecta.New(
		flecta.WithConfig(path),
		flecta.WithLogger(discardLogger()),
		flecta.Set("flecta.auth.secret", "flecta-grpc-test-secret-0123456789abcdef"),
		flecta.Config[fgrpc.Section](flecta.Path("grpc")),
		flecta.Of(fgrpc.NewServer),
	)
	ctx := context.Background()
	if err := app.Build(ctx); err != nil {
		t.Fatalf("build: %v", err)
	}
	defer func() { _ = app.Close(ctx) }()

	srv, err := app.Container().Resolve[*fgrpc.Server]()
	if err != nil {
		t.Fatalf("resolve server: %v", err)
	}
	if srv.Addr() == "" {
		t.Fatal("server is not listening")
	}

	m := newManager(t, map[string]fgrpc.ClientConfig{
		"default": {
			Addr:    srv.Addr(),
			Timeout: 3 * time.Second,
			TLS:     &fgrpc.TLSSection{CAFile: pki.CAFile, ServerName: "localhost"},
		},
	})
	conn, err := m.Default()
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	if err := checkHealth(ctx, conn); err != nil {
		t.Fatalf("health check over TLS from config: %v", err)
	}
}

func TestServerTLSConfigErrors(t *testing.T) {
	pki := newTestPKI(t)
	certFile, keyFile := pki.issue(t, "server", x509.ExtKeyUsageServerAuth, []net.IP{net.ParseIP("127.0.0.1")})
	dir := t.TempDir()

	tests := []struct {
		name    string
		tls     *fgrpc.TLSSection
		wantErr error
	}{
		{"cert without key", &fgrpc.TLSSection{CertFile: certFile}, fgrpc.ErrInvalidConfig},
		{"key without cert", &fgrpc.TLSSection{KeyFile: keyFile}, fgrpc.ErrInvalidConfig},
		{"unknown client_auth", &fgrpc.TLSSection{
			CertFile: certFile, KeyFile: keyFile, ClientAuth: "sometimes",
		}, fgrpc.ErrInvalidConfig},
		{"client_auth without ca", &fgrpc.TLSSection{
			CertFile: certFile, KeyFile: keyFile, ClientAuth: fgrpc.TLSClientAuthRequire,
		}, fgrpc.ErrInvalidConfig},
		{"ca without cert", &fgrpc.TLSSection{CAFile: pki.CAFile}, fgrpc.ErrInvalidConfig},
		{"missing key pair files", &fgrpc.TLSSection{
			CertFile: filepath.Join(dir, "absent.crt"),
			KeyFile:  filepath.Join(dir, "absent.key"),
		}, nil},
		{"missing ca file", &fgrpc.TLSSection{
			CertFile: certFile, KeyFile: keyFile,
			CAFile: filepath.Join(dir, "absent-ca.pem"),
		}, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := fgrpc.NewServer(nil, &fgrpc.Section{Addr: "127.0.0.1:0", TLS: tc.tls}, discardLogger())
			err := srv.Init(context.Background())
			if err == nil {
				t.Fatal("Init() error = nil, want TLS config error")
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("Init() error = %v, want wrap of %v", err, tc.wantErr)
			}
			if addr := srv.Addr(); addr != "" {
				t.Fatalf("server must not listen, addr = %q", addr)
			}
			if err := srv.Close(); err != nil {
				t.Fatalf("close: %v", err)
			}
		})
	}
}

func TestClientTLSConfigErrors(t *testing.T) {
	pki := newTestPKI(t)
	clientCert, clientKey := pki.issue(t, "client", x509.ExtKeyUsageClientAuth, nil)

	// cert без key — ошибка NewManager (валидация клиентских секций).
	if _, err := fgrpc.NewManager(&fgrpc.Section{Clients: map[string]fgrpc.ClientConfig{
		"orders": {Addr: "127.0.0.1:1", TLS: &fgrpc.TLSSection{CertFile: clientCert}},
	}}); !errors.Is(err, fgrpc.ErrInvalidConfig) {
		t.Fatalf("client cert without key err = %v, want ErrInvalidConfig", err)
	}

	// Отсутствующий ca_file обнаруживается при Dial.
	m := newManager(t, map[string]fgrpc.ClientConfig{
		"default": {
			Addr:    "127.0.0.1:1",
			Timeout: time.Second,
			TLS:     &fgrpc.TLSSection{CAFile: filepath.Join(t.TempDir(), "absent-ca.pem")},
		},
	})
	if _, err := m.Default(); err == nil {
		t.Fatal("Dial() with missing ca_file must fail")
	}

	// TLS.Insecure=true принудительно включает plaintext и игнорирует файлы.
	plain := newManager(t, map[string]fgrpc.ClientConfig{
		"default": {
			Addr:           "127.0.0.1:1",
			Timeout:        time.Second,
			AllowPlaintext: true,
			TLS: &fgrpc.TLSSection{
				Insecure: true,
				CAFile:   filepath.Join(t.TempDir(), "absent-ca.pem"),
				CertFile: clientCert,
				KeyFile:  clientKey,
			},
		},
	})
	if _, err := plain.Default(); err != nil {
		t.Fatalf("TLS.Insecure dial: %v", err)
	}
}

// ─── конфиг ───────────────────────────────────────────────────────────────

func TestTLSClientDefaultsFromJSON(t *testing.T) {
	pki := newTestPKI(t)
	data, err := json.Marshal(map[string]any{
		"addr": "127.0.0.1:2",
		"tls":  map[string]string{"ca_file": pki.CAFile},
	})
	if err != nil {
		t.Fatalf("marshal client: %v", err)
	}
	var decoded fgrpc.ClientConfig
	if err := decoded.UnmarshalJSON(data); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if decoded.Insecure {
		t.Fatal("tls section without insecure must imply TLS (Insecure=false)")
	}
	if decoded.TLS == nil || decoded.TLS.CAFile != pki.CAFile {
		t.Fatalf("tls section is lost: %+v", decoded.TLS)
	}
	if decoded.Timeout != fgrpc.DefaultClientTimeout {
		t.Fatalf("timeout = %v, want %v", decoded.Timeout, fgrpc.DefaultClientTimeout)
	}

	// Без tls-секции insecure теперь тоже false: клиент по умолчанию ходит
	// по TLS с системными корнями, plaintext требует явной пары флагов.
	var plain fgrpc.ClientConfig
	if err := plain.UnmarshalJSON([]byte(`{"addr":"127.0.0.1:3"}`)); err != nil {
		t.Fatalf("unmarshal plain: %v", err)
	}
	if plain.Insecure || plain.TLS != nil {
		t.Fatalf("default client = %+v, want Insecure=false, TLS=nil", plain)
	}
	if _, err := fgrpc.NewManager(&fgrpc.Section{Clients: map[string]fgrpc.ClientConfig{
		"default": {Addr: "127.0.0.1:3", Insecure: true},
	}}); !errors.Is(err, fgrpc.ErrInvalidConfig) {
		t.Fatalf("insecure without allow_plaintext err = %v, want ErrInvalidConfig", err)
	}

	// Явный plaintext с allow_plaintext читается из JSON как есть.
	var opted fgrpc.ClientConfig
	if err := opted.UnmarshalJSON([]byte(`{"addr":"127.0.0.1:4","insecure":true,"allow_plaintext":true}`)); err != nil {
		t.Fatalf("unmarshal opted: %v", err)
	}
	if !opted.Insecure || !opted.AllowPlaintext {
		t.Fatalf("opted client = %+v, want Insecure=true, AllowPlaintext=true", opted)
	}
}
