// Package db — доступ к SQL-базам для flecta: пул, generics-запросы,
// маппинг строк, именованные параметры, ленивые итераторы, пакетная
// вставка, таймауты запросов, транзакции со savepoint'ами, несколько
// соединений и метрики через Observer.
package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/config"
)

// DefaultQueryTimeout — таймаут запросов по умолчанию (Section.QueryTimeout).
const DefaultQueryTimeout = 30 * time.Second

// Connection — параметры одного соединения.
type Connection struct {
	Driver string `json:"driver" validate:"required"`
	// DSN — строка подключения. config.Secret маскирует её в логах, дампах
	// конфига и fmt-выводе; исходное значение доступно через Reveal().
	DSN             config.Secret `json:"dsn" validate:"required"`
	MaxOpen         int           `json:"max_open" default:"20"`
	MaxIdle         int           `json:"max_idle" default:"10"`
	ConnMaxLifetime time.Duration `json:"conn_max_lifetime" default:"30m"`
	// AllowInsecureDSN разрешает DSN без обязательного TLS: sslmode=disable/
	// prefer/allow для PostgreSQL и tls=false/skip-verify/preferred для
	// MySQL. Предназначено только для разработки и локальных баз.
	AllowInsecureDSN bool `json:"allow_insecure_dsn"`
}

// Section — секция конфига flecta.db.
//
// Одиночный режим: driver/dsn на верхнем уровне.
// Мульти-режим: connections: {default: {...}, analytics: {...}}.
type Section struct {
	Driver          string        `json:"driver"`
	DSN             config.Secret `json:"dsn"`
	MaxOpen         int           `json:"max_open" default:"20"`
	MaxIdle         int           `json:"max_idle" default:"10"`
	ConnMaxLifetime time.Duration `json:"conn_max_lifetime" default:"30m"`
	SlowQuery       time.Duration `json:"slow_query" default:"0"`
	// QueryTimeout ограничивает время выполнения запросов, у контекста
	// которых нет собственного дедлайна. Ноль и незаданное значение означают
	// DefaultQueryTimeout (30s); отрицательное значение отключает ограничение
	// совсем (аварийный вариант для осознанно долгих запросов).
	QueryTimeout time.Duration `json:"query_timeout" default:"30s"`
	// AllowInsecureDSN — см. Connection.AllowInsecureDSN.
	AllowInsecureDSN bool                   `json:"allow_insecure_dsn"`
	Connections      map[string]*Connection `json:"connections"`
}

// Dialect описывает различия SQL-диалектов.
type Dialect interface {
	Name() string
	// Placeholder возвращает плейсхолдер для n-го аргумента (1-based).
	Placeholder(n int) string
	SupportsSavepoints() bool
	SupportsReturning() bool
	SupportsLastInsertID() bool
}

// BaseDialect — готовая база для драйверов.
type BaseDialect struct {
	DialectName   string
	PlaceholderFn func(n int) string
	Savepoints    bool
	Returning     bool
	LastInsert    bool
}

func (d BaseDialect) Name() string               { return d.DialectName }
func (d BaseDialect) Placeholder(n int) string   { return d.PlaceholderFn(n) }
func (d BaseDialect) SupportsSavepoints() bool   { return d.Savepoints }
func (d BaseDialect) SupportsReturning() bool    { return d.Returning }
func (d BaseDialect) SupportsLastInsertID() bool { return d.LastInsert }

// QuestionDialect — диалект с `?`-плейсхолдерами (SQLite, MySQL).
func QuestionDialect(name string, returning, lastInsert bool) BaseDialect {
	return BaseDialect{
		DialectName:   name,
		PlaceholderFn: func(int) string { return "?" },
		Savepoints:    true,
		Returning:     returning,
		LastInsert:    lastInsert,
	}
}

// DollarDialect — диалект с `$n`-плейсхолдерами (Postgres).
func DollarDialect(name string) BaseDialect {
	return BaseDialect{
		DialectName:   name,
		PlaceholderFn: func(n int) string { return fmt.Sprintf("$%d", n) },
		Savepoints:    true,
		Returning:     true,
		LastInsert:    false,
	}
}

// Opener открывает пул и возвращает диалект. Регистрируется драйвером.
type Opener func(ctx context.Context, cfg *Connection) (*sql.DB, Dialect, error)

var (
	openersMu sync.RWMutex
	openers   = map[string]Opener{}
)

// Register регистрирует драйвер (вызывается пакетами db/sqlite, db/postgres, db/mysql).
func Register(name string, opener Opener) {
	openersMu.Lock()
	defer openersMu.Unlock()
	openers[name] = opener
}

// Option настраивает модуль.
type Option func(*options)

type options struct {
	strict bool

	queryTimeout    time.Duration
	queryTimeoutSet bool
}

// StrictColumns включает ошибку на неизвестные колонки при авто-маппинге.
func StrictColumns() Option {
	return func(o *options) { o.strict = true }
}

// WithQueryTimeout ограничивает время выполнения запросов (Exec, Query,
// QueryUsing, QueryIter и методов Tx) указанной длительностью, если у
// переданного контекста нет собственного дедлайна. Значение <= 0 отключает
// ограничение и перекрывает Section.QueryTimeout; по умолчанию действует
// DefaultQueryTimeout (30s).
func WithQueryTimeout(d time.Duration) Option {
	return func(o *options) {
		o.queryTimeout = d
		o.queryTimeoutSet = true
	}
}

func buildOptions(opts []Option) options {
	o := options{}
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	return o
}

type moduleKey struct{}

// Module возвращает stateless-бандл db (секция flecta.db, *db.Manager и *db.DB).
func Module(opts ...Option) flecta.Component { return module(true, opts...) }

// ModuleMulti возвращает stateless-бандл db только с *db.Manager (без *db.DB по умолчанию).
func ModuleMulti(opts ...Option) flecta.Component { return module(false, opts...) }

func module(withDefault bool, opts ...Option) flecta.Component {
	o := buildOptions(opts)
	items := []any{
		flecta.Config[Section](flecta.Path("db")),
		flecta.Of(func(ctx context.Context, cfg *Section, log *slog.Logger) (*Manager, error) {
			return newManager(ctx, cfg, log, o)
		}),
	}
	if withDefault {
		items = append(items, flecta.Of(func(m *Manager) (*DB, error) { return m.Default() }))
	}
	return flecta.Module(items...)
}

// Enable регистрирует одиночное соединение: секцию flecta.db, *db.Manager
// и *db.DB (соединение "default"). Идемпотентен до вызова flecta.ResetRegistry.
func Enable(opts ...Option) { enable(true, opts...) }

// EnableMulti регистрирует только *db.Manager (несколько соединений).
func EnableMulti(opts ...Option) { enable(false, opts...) }

func enable(withDefault bool, opts ...Option) {
	flecta.UseOnce(moduleKey{}, module(withDefault, opts...))
}

// DB — пул соединений с дополнительными generics-методами.
type DB struct {
	*sql.DB

	name         string
	dialect      Dialect
	log          *slog.Logger
	slow         time.Duration
	queryTimeout time.Duration
	strict       bool

	closeOnce sync.Once
	closeErr  error
}

// Name возвращает имя соединения.
func (d *DB) Name() string { return d.name }

// Dialect возвращает диалект открытой базы.
func (d *DB) Dialect() Dialect { return d.dialect }

// ErrNoRows — строк не найдено (errors.Is с db.ErrNoRows и sql.ErrNoRows).
var ErrNoRows = fmt.Errorf("db: %w", sql.ErrNoRows)

// Open открывает одно соединение напрямую (без DI).
func Open(ctx context.Context, cfg *Section, log *slog.Logger, opts ...Option) (*DB, error) {
	o := buildOptions(opts)
	conn, err := defaultConnection(cfg)
	if err != nil {
		return nil, err
	}
	return openConnection(ctx, "default", conn, cfg.SlowQuery, queryTimeoutOf(cfg, o), log, o)
}

// queryTimeoutOf выбирает таймаут запросов: Option перекрывает Section.
//
// Семантика Section.QueryTimeout: >0 — явный таймаут, 0 (и nil-секция) —
// DefaultQueryTimeout, <0 — ограничение отключено.
func queryTimeoutOf(cfg *Section, o options) time.Duration {
	if o.queryTimeoutSet {
		return o.queryTimeout
	}
	if cfg == nil {
		return DefaultQueryTimeout
	}
	switch {
	case cfg.QueryTimeout > 0:
		return cfg.QueryTimeout
	case cfg.QueryTimeout < 0:
		return 0
	default:
		return DefaultQueryTimeout
	}
}

func defaultConnection(cfg *Section) (*Connection, error) {
	if cfg == nil {
		return nil, errors.New("db: nil config")
	}
	if len(cfg.Connections) > 0 {
		if c, ok := cfg.Connections["default"]; ok && c != nil {
			return normalizeConnection(c), nil
		}
		return nil, errors.New(`db: flecta.db.connections["default"] is required`)
	}
	if cfg.Driver == "" || cfg.DSN == "" {
		return nil, errors.New("db: flecta.db.driver and flecta.db.dsn are required")
	}
	return normalizeConnection(&Connection{
		Driver:           cfg.Driver,
		DSN:              cfg.DSN,
		MaxOpen:          cfg.MaxOpen,
		MaxIdle:          cfg.MaxIdle,
		ConnMaxLifetime:  cfg.ConnMaxLifetime,
		AllowInsecureDSN: cfg.AllowInsecureDSN,
	}), nil
}

func normalizeConnection(c *Connection) *Connection {
	if c.MaxOpen <= 0 {
		c.MaxOpen = 20
	}
	if c.MaxIdle <= 0 {
		c.MaxIdle = 10
	}
	if c.ConnMaxLifetime <= 0 {
		c.ConnMaxLifetime = 30 * time.Minute
	}
	return c
}

func openConnection(ctx context.Context, name string, cfg *Connection, slow time.Duration, queryTimeout time.Duration, log *slog.Logger, o options) (*DB, error) {
	if cfg.Driver == "" || cfg.DSN == "" {
		return nil, fmt.Errorf("db: connection %q: driver and dsn are required", name)
	}

	openersMu.RLock()
	opener, ok := openers[cfg.Driver]
	openersMu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("db: driver %q is not registered (import github.com/baibeicha/flecta/db/%s)", cfg.Driver, cfg.Driver)
	}

	sqlDB, dialect, err := opener(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("db: open %s (%s): %w", name, cfg.Driver, err)
	}

	sqlDB.SetMaxOpenConns(cfg.MaxOpen)
	sqlDB.SetMaxIdleConns(cfg.MaxIdle)
	sqlDB.SetConnMaxLifetime(cfg.ConnMaxLifetime)

	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := sqlDB.PingContext(pingCtx); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("db: ping %s (%s): %w", name, cfg.Driver, err)
	}

	return &DB{
		DB:           sqlDB,
		name:         name,
		dialect:      dialect,
		log:          log,
		slow:         slow,
		queryTimeout: queryTimeout,
		strict:       o.strict,
	}, nil
}

// Health проверяет соединение (для readiness).
func (d *DB) Health(ctx context.Context) error { return d.PingContext(ctx) }

// Close закрывает пул (идемпотентно).
func (d *DB) Close() error {
	if d == nil {
		return nil
	}
	d.closeOnce.Do(func() {
		if d.DB != nil {
			d.closeErr = d.DB.Close()
		}
	})
	return d.closeErr
}

// Shutdown закрывает пул при остановке DI-контейнера.
func (d *DB) Shutdown(context.Context) error { return d.Close() }

func (d *DB) prepare(query string, args []any) (string, []any, error) {
	if len(args) == 1 {
		if named, ok := args[0].(Named); ok {
			return rewriteNamed(d.dialect, query, named)
		}
	}
	return query, args, nil
}

// applyQueryTimeout добавляет дедлайн запроса, если у контекста его нет.
// Возвращённый cancel безопасно вызывать всегда.
func (d *DB) applyQueryTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	if d == nil || d.queryTimeout <= 0 {
		return ctx, func() {}
	}
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, d.queryTimeout)
}

// Exec выполняет запрос.
func (d *DB) Exec(ctx context.Context, query string, args ...any) (sql.Result, error) {
	q, a, err := d.prepare(query, args)
	if err != nil {
		return nil, err
	}
	return d.exec(ctx, q, a)
}

// exec выполняет уже подготовленный запрос (Named переписан) и уведомляет
// Observer.
func (d *DB) exec(ctx context.Context, query string, args []any) (sql.Result, error) {
	ctx, cancel := d.applyQueryTimeout(ctx)
	defer cancel()

	start := time.Now()
	res, err := d.ExecContext(ctx, query, args...)
	d.record(ctx, "exec", query, time.Since(start), err)
	return res, err
}

// QueryUsing выполняет запрос и маппит строки указанным маппером.
func (d *DB) QueryUsing[T any](ctx context.Context, mapper RowMapper[T], query string, args ...any) ([]T, error) {
	if mapper == nil {
		return nil, errors.New("db: nil row mapper")
	}
	q, a, err := d.prepare(query, args)
	if err != nil {
		return nil, err
	}

	ctx, cancel := d.applyQueryTimeout(ctx)
	defer cancel()

	start := time.Now()
	rows, err := d.QueryContext(ctx, q, a...)
	if err != nil {
		d.record(ctx, "query", q, time.Since(start), err)
		return nil, err
	}
	defer rows.Close()

	var out []T
	for rows.Next() {
		v, err := mapper.Map(ctx, rows)
		if err != nil {
			d.record(ctx, "query", q, time.Since(start), err)
			return nil, fmt.Errorf("db: map row: %w", err)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		d.record(ctx, "query", q, time.Since(start), err)
		return nil, err
	}
	d.record(ctx, "query", q, time.Since(start), nil)
	return out, nil
}

// QueryIterUsing лениво выполняет запрос и маппит строки указанным маппером.
// Запрос уходит в базу при первой итерации; rows закрываются при завершении,
// ошибке или раннем break. Ошибки возвращаются вторым значением Seq2.
func (d *DB) QueryIterUsing[T any](ctx context.Context, mapper RowMapper[T], query string, args ...any) iter.Seq2[T, error] {
	return func(yield func(T, error) bool) {
		var zero T
		if mapper == nil {
			yield(zero, errors.New("db: nil row mapper"))
			return
		}
		q, a, err := d.prepare(query, args)
		if err != nil {
			yield(zero, err)
			return
		}

		ctx, cancel := d.applyQueryTimeout(ctx)
		defer cancel()

		start := time.Now()
		var finalErr error
		defer func() {
			d.record(ctx, "query", q, time.Since(start), finalErr)
		}()

		rows, err := d.QueryContext(ctx, q, a...)
		if err != nil {
			finalErr = err
			yield(zero, err)
			return
		}
		defer rows.Close()

		for rows.Next() {
			v, err := mapper.Map(ctx, rows)
			if err != nil {
				finalErr = fmt.Errorf("db: map row: %w", err)
				yield(zero, finalErr)
				return
			}
			if !yield(v, nil) {
				return
			}
		}
		if err := rows.Err(); err != nil {
			finalErr = err
			yield(zero, err)
		}
	}
}

// QueryIter лениво выполняет запрос: зарегистрированный маппер, иначе
// автоматический.
func (d *DB) QueryIter[T any](ctx context.Context, query string, args ...any) iter.Seq2[T, error] {
	return d.QueryIterUsing(ctx, mapperFor[T](d.strict), query, args...)
}

// Query выполняет запрос: зарегистрированный маппер, иначе автоматический.
func (d *DB) Query[T any](ctx context.Context, query string, args ...any) ([]T, error) {
	return d.QueryUsing(ctx, mapperFor[T](d.strict), query, args...)
}

// QueryOne возвращает первую строку или db.ErrNoRows.
func (d *DB) QueryOne[T any](ctx context.Context, query string, args ...any) (T, error) {
	var zero T
	items, err := d.Query[T](ctx, query, args...)
	if err != nil {
		return zero, err
	}
	if len(items) == 0 {
		return zero, ErrNoRows
	}
	return items[0], nil
}

// QueryUsingOne — QueryOne с явным маппером.
func (d *DB) QueryUsingOne[T any](ctx context.Context, mapper RowMapper[T], query string, args ...any) (T, error) {
	var zero T
	items, err := d.QueryUsing(ctx, mapper, query, args...)
	if err != nil {
		return zero, err
	}
	if len(items) == 0 {
		return zero, ErrNoRows
	}
	return items[0], nil
}

var (
	// tablePattern допускает имя таблицы с необязательной схемой.
	tablePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(\.[A-Za-z_][A-Za-z0-9_]*)?$`)
	// columnPattern — имя колонки (и любой другой простой идентификатор).
	columnPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// maxParams возвращает лимит числа параметров одного SQL-запроса для
// диалекта. SQLite (modernc) ограничен 999 параметрами, PostgreSQL и MySQL —
// 65535.
func maxParams(d Dialect) int {
	if d == nil {
		return 0
	}
	switch strings.ToLower(d.Name()) {
	case "sqlite":
		return 999
	case "postgres", "mysql":
		return 65535
	default:
		return 65535
	}
}

// batchRowsPerChunk вычисляет, сколько строк помещается в один INSERT при
// заданном числе колонок и лимите параметров.
func batchRowsPerChunk(columns, limit int) int {
	if columns <= 0 || limit <= 0 {
		return 0
	}
	return limit / columns
}

// InsertBatch вставляет rows multi-row INSERT'ами с плейсхолдерами диалекта и
// возвращает число вставленных строк. Имена таблицы и колонок проверяются по
// строгому шаблону, поэтому не могут содержать SQL.
//
// Пачка автоматически разбивается на чанки по лимиту параметров диалекта
// (SQLite — 999, PostgreSQL/MySQL — 65535), и каждый чанк выполняется в
// собственной транзакции: ошибка чанка откатывает только его, уже вставленные
// чанки остаются в базе. Поэтому при ошибке возвращается число вставленных до
// неё строк. Пустой rows — 0 без обращения к базе.
func (d *DB) InsertBatch(ctx context.Context, table string, columns []string, rows [][]any) (int64, error) {
	if !tablePattern.MatchString(table) {
		return 0, fmt.Errorf("db: InsertBatch: invalid table name %q", table)
	}
	for _, col := range columns {
		if !columnPattern.MatchString(col) {
			return 0, fmt.Errorf("db: InsertBatch: invalid column name %q", col)
		}
	}
	if len(rows) == 0 {
		return 0, nil
	}
	if len(columns) == 0 {
		return 0, errors.New("db: InsertBatch: no columns")
	}
	for i, row := range rows {
		if len(row) != len(columns) {
			return 0, fmt.Errorf("db: InsertBatch: row %d has %d values, want %d", i, len(row), len(columns))
		}
	}
	if d.dialect == nil {
		return 0, errors.New("db: InsertBatch: nil dialect")
	}

	limit := maxParams(d.dialect)
	perChunk := batchRowsPerChunk(len(columns), limit)
	if perChunk < 1 {
		return 0, fmt.Errorf("db: InsertBatch: %d columns exceed the %d-parameter limit of %s",
			len(columns), limit, d.dialect.Name())
	}

	var total int64
	for start := 0; start < len(rows); start += perChunk {
		end := start + perChunk
		if end > len(rows) {
			end = len(rows)
		}
		affected, err := d.insertBatchChunk(ctx, table, columns, rows[start:end])
		if err != nil {
			return total, fmt.Errorf("db: InsertBatch into %s (rows %d-%d): %w", table, start, end-1, err)
		}
		total += affected
	}
	return total, nil
}

// insertBatchChunk вставляет один чанк строк в транзакции и возвращает число
// затронутых строк.
func (d *DB) insertBatchChunk(ctx context.Context, table string, columns []string, rows [][]any) (int64, error) {
	var (
		b    strings.Builder
		args = make([]any, 0, len(rows)*len(columns))
		n    int
	)
	b.WriteString("INSERT INTO ")
	b.WriteString(table)
	b.WriteString(" (")
	b.WriteString(strings.Join(columns, ", "))
	b.WriteString(") VALUES ")
	for i, row := range rows {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteByte('(')
		for j, v := range row {
			if j > 0 {
				b.WriteString(", ")
			}
			n++
			b.WriteString(d.dialect.Placeholder(n))
			args = append(args, v)
		}
		b.WriteByte(')')
	}
	query := b.String()

	var affected int64
	err := d.Tx(ctx, func(tx *Tx) error {
		res, err := tx.execRaw(ctx, query, args)
		if err != nil {
			return err
		}
		got, err := res.RowsAffected()
		if err != nil {
			return err
		}
		affected = got
		return nil
	})
	if err != nil {
		return 0, err
	}
	return affected, nil
}

// record логирует медленный запрос и уведомляет Observer, подставляя в лог и
// событие нормализованный SQL (литералы заменены на `?`), чтобы значения
// параметров не попадали в логи и трейсы.
func (d *DB) record(ctx context.Context, op, query string, dur time.Duration, err error) {
	needLog := d.slow > 0 && dur >= d.slow
	needObs := hasObservers()
	if !needLog && !needObs {
		return
	}
	normalized := normalizeSQL(query)
	if needLog {
		d.logSlow(ctx, normalized, dur, err)
	}
	if needObs {
		notify(ctx, Event{DB: d.name, Op: op, Query: normalized, Duration: dur, Err: err})
	}
}

func (d *DB) logSlow(ctx context.Context, query string, dur time.Duration, err error) {
	if d.slow <= 0 || dur < d.slow || d.log == nil {
		return
	}
	attrs := []any{"db", d.name, "dur", dur, "query", query}
	if err != nil {
		attrs = append(attrs, "err", err)
	}
	d.log.WarnContext(ctx, "db: slow query", attrs...)
}
