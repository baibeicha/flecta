// Package mongo — MongoDB-драйвер для flecta: подключение, health-check и
// типизированные коллекции Collection[T].
//
// В отличие от db/sqlite и db/postgres, модуль не использует database/sql:
// у него собственная секция конфига flecta.mongo, клиент mongo-driver и
// компонент *DB.
//
//	db, err := mongo.New(ctx, &mongo.Section{
//		URI:      "mongodb://localhost:27017",
//		Database: "app",
//	})
//	users := db.Collection[User]("users")
//	if err := users.Insert(ctx, &User{Name: "Ann"}); err != nil { ... }
package mongo

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"

	mongoDriver "go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/readpref"

	"github.com/baibeicha/flecta"
)

// defaultTimeout — таймаут ping при подключении, если в конфиге он не задан.
const defaultTimeout = 10 * time.Second

// DefaultMaxTime — таймаут операций коллекции (Find, FindOne, Update, Delete,
// Count) по умолчанию, если Section.MaxTime не задан. Драйвер v2 транслирует
// дедлайн контекста в maxTimeMS на сервере.
const DefaultMaxTime = 30 * time.Second

// Section — секция конфига flecta.mongo.
type Section struct {
	URI      string        `json:"uri" validate:"required"`
	Database string        `json:"database" validate:"required"`
	Timeout  time.Duration `json:"timeout" default:"10s"`
	// MaxTime ограничивает время операций Find/FindOne/Update/Delete/Count,
	// если у контекста вызова нет собственного дедлайна. Ноль или
	// отрицательное значение означают DefaultMaxTime (30s).
	MaxTime time.Duration `json:"max_time" default:"30s"`
	// AllowInsecure разрешает подключение к не-loopback хосту без TLS
	// (mongodb:// без tls=true). Только для разработки.
	AllowInsecure bool `json:"allow_insecure"`
}

// DB — клиент MongoDB и выбранная база.
type DB struct {
	client   *mongoDriver.Client
	database *mongoDriver.Database
	maxTime  time.Duration

	closeOnce sync.Once
	closeErr  error
}

// New подключается к MongoDB, проверяет соединение ping'ом и возвращает DB.
// Timeout из конфига ограничивает ping; нулевое или отрицательное значение
// заменяется на defaultTimeout. MaxTime задаёт таймаут операций коллекции;
// ноль или отрицательное значение — DefaultMaxTime.
//
// URI проходит проверку: для не-loopback хостов требуется TLS
// (mongodb+srv:// или tls=true/ssl=true); mongodb:// без TLS отвергается,
// если не выставлен AllowInsecure.
func New(ctx context.Context, cfg *Section) (*DB, error) {
	if cfg == nil {
		return nil, errors.New("mongo: nil config")
	}

	uri := strings.TrimSpace(cfg.URI)
	if uri == "" {
		return nil, errors.New("mongo: flecta.mongo.uri is required")
	}
	name := strings.TrimSpace(cfg.Database)
	if name == "" {
		return nil, errors.New("mongo: flecta.mongo.database is required")
	}
	if err := validateURI(uri, cfg.AllowInsecure); err != nil {
		return nil, err
	}

	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}

	client, err := mongoDriver.Connect(options.Client().ApplyURI(uri))
	if err != nil {
		return nil, fmt.Errorf("mongo: connect: %w", err)
	}

	pingCtx, cancel := context.WithTimeout(ctxOrBackground(ctx), timeout)
	defer cancel()
	if err := client.Ping(pingCtx, readpref.Primary()); err != nil {
		closeCtx, closeCancel := context.WithTimeout(context.WithoutCancel(ctxOrBackground(ctx)), timeout)
		defer closeCancel()
		_ = client.Disconnect(closeCtx)
		return nil, fmt.Errorf("mongo: ping %q: %w", name, err)
	}

	return &DB{
		client:   client,
		database: client.Database(name),
		maxTime:  maxTimeOrDefault(cfg.MaxTime),
	}, nil
}

// Client возвращает базовый клиент mongo-driver.
func (d *DB) Client() *mongoDriver.Client {
	if d == nil {
		return nil
	}
	return d.client
}

// Database возвращает выбранную базу mongo-driver.
func (d *DB) Database() *mongoDriver.Database {
	if d == nil {
		return nil
	}
	return d.database
}

// Collection возвращает типизированную коллекцию с указанным именем.
func (d *DB) Collection[T any](name string) *Collection[T] {
	return &Collection[T]{
		coll:    d.database.Collection(name),
		name:    name,
		maxTime: maxTimeOrDefault(d.maxTime),
	}
}

// Health проверяет соединение (для readiness).
func (d *DB) Health(ctx context.Context) error {
	if d == nil || d.client == nil {
		return errors.New("mongo: database is not initialized")
	}
	if err := d.client.Ping(ctxOrBackground(ctx), readpref.Primary()); err != nil {
		return fmt.Errorf("mongo: health: %w", err)
	}
	return nil
}

// Shutdown отключает клиент при остановке DI-контейнера.
func (d *DB) Shutdown(ctx context.Context) error { return d.Close(ctx) }

// Close отключает клиент. Идемпотентен: повторные вызовы возвращают тот же
// результат, что и первый.
func (d *DB) Close(ctx context.Context) error {
	if d == nil {
		return nil
	}
	d.closeOnce.Do(func() {
		if d.client == nil {
			return
		}
		if err := d.client.Disconnect(ctxOrBackground(ctx)); err != nil {
			d.closeErr = fmt.Errorf("mongo: disconnect: %w", err)
		}
	})
	return d.closeErr
}

type moduleKey struct{}

// Module возвращает stateless-бандл mongo (секция flecta.mongo и *DB).
func Module() flecta.Component {
	return flecta.Module(
		flecta.Config[Section](flecta.Path("mongo")),
		flecta.Of(New),
	)
}

// Enable регистрирует секцию flecta.mongo и компонент *DB в flecta.
// Идемпотентен до вызова flecta.ResetRegistry.
func Enable() {
	flecta.UseOnce(moduleKey{}, Module())
}

// ctxOrBackground подставляет context.Background для nil-контекста: методы
// mongo-driver в этом случае тоже его подставляют, но ping/disconnect должны
// вести себя предсказуемо и в наших обёртках.
func ctxOrBackground(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

// maxTimeOrDefault возвращает MaxTime или DefaultMaxTime для нулевого и
// отрицательного значения.
func maxTimeOrDefault(d time.Duration) time.Duration {
	if d <= 0 {
		return DefaultMaxTime
	}
	return d
}

// validateURI требует TLS для не-loopback URI. mongodb+srv:// включает TLS по
// умолчанию; для mongodb:// нужен tls=true (или ssl=true). allowInsecure
// снимает требование, loopback-хосты разрешены всегда.
func validateURI(raw string, allowInsecure bool) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("mongo: invalid uri: %w", err)
	}
	switch u.Scheme {
	case "mongodb", "mongodb+srv":
	default:
		return fmt.Errorf("mongo: unsupported uri scheme %q (want mongodb:// or mongodb+srv://)", u.Scheme)
	}
	if allowInsecure {
		return nil
	}

	q := u.Query()
	tlsValue := strings.ToLower(strings.TrimSpace(q.Get("tls")))
	if tlsValue == "" {
		tlsValue = strings.ToLower(strings.TrimSpace(q.Get("ssl")))
	}
	if tlsValue == "true" || tlsValue == "1" {
		return nil
	}
	if strings.TrimSpace(u.Host) == "" {
		return errors.New("mongo: invalid uri: empty host")
	}
	if loopbackHosts(u.Host) {
		return nil
	}
	// SRV-URI включает TLS по умолчанию, если tls явно не выключен.
	if u.Scheme == "mongodb+srv" && tlsValue == "" {
		return nil
	}
	return errors.New("mongo: insecure uri: non-loopback host requires TLS " +
		"(mongodb+srv:// or tls=true) — set allow_insecure: true for development")
}

// loopbackHosts сообщает, что все хосты URI — loopback (localhost, 127.0.0.0/8,
// ::1). Порт отбрасывается.
func loopbackHosts(hosts string) bool {
	for _, host := range strings.Split(hosts, ",") {
		if !isLoopbackHost(host) {
			return false
		}
	}
	return true
}

func isLoopbackHost(hostport string) bool {
	host := hostOnly(hostport)
	if strings.EqualFold(host, "localhost") || strings.HasSuffix(strings.ToLower(host), ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func hostOnly(hostport string) string {
	if strings.HasPrefix(hostport, "[") {
		if end := strings.IndexByte(hostport, ']'); end > 0 {
			return hostport[1:end]
		}
		return hostport
	}
	if idx := strings.LastIndexByte(hostport, ':'); idx >= 0 && strings.Count(hostport, ":") == 1 {
		return hostport[:idx]
	}
	return hostport
}
