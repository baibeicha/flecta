// Package outbox — transactional outbox поверх flecta/db и брокера.
//
// Сообщения пишутся в таблицу в той же транзакции, что и бизнес-данные,
// затем фоновый publisher доставляет их в брокер (at-least-once).
//
// Повторы ограничены Section.MaxAttempts: после каждой неудачной публикации
// attempts увеличивается, а next_attempt_at сдвигается по экспоненте
// (Section.Backoff, Section.MaxBackoff) — «отравленное» сообщение не
// перепубликуется каждую секунду вечно и не блокирует остальные. Исчерпавшее
// попытки сообщение уходит в DLQ: Section.DeadLetter или <topic>.dlq с
// заголовками flecta-original-topic, flecta-error-code и flecta-error (код и
// тип ошибки; текст остаётся в логе).
//
// Конкурентные publisher'ы разведены claim'ом строк:
//   - PostgreSQL и MySQL 8 — SELECT ... FOR UPDATE SKIP LOCKED в транзакции;
//   - SQLite — один publisher на базу: WARN в лог при конкурентном RunOnce,
//     а параллельные процессы могут дать дубль доставки (at-least-once
//     допускает дубли, но не потерю).
//
// Публикацию можно разделить между инстансами: WithShard(index, total)
// ограничивает выборку RunOnce (и перенос в DLQ) строками id % total = index.
// Остальные методы — Stats, ListDead, ReplayDead, Purge, PurgeDead — работают
// по всей таблице: это наблюдаемость и операции оператора.
package outbox

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"time"

	jsonv2 "encoding/json/v2"

	"github.com/baibeicha/flecta/broker"
	"github.com/baibeicha/flecta/db"
)

// DefaultDLQSuffix — суффикс DLQ-топика по умолчанию: <topic>.dlq.
const DefaultDLQSuffix = ".dlq"

// Section — секция конфига flecta.outbox.
type Section struct {
	Table    string        `json:"table" default:"flecta_outbox"`
	Batch    int           `json:"batch" default:"100"`
	Interval time.Duration `json:"interval" default:"1s"`
	// MaxAttempts — сколько попыток публикации делать до перевода в DLQ.
	// Ноль означает DefaultMaxAttempts.
	MaxAttempts int `json:"max_attempts" default:"10"`
	// Backoff — базовая пауза экспоненциального backoff: перед n-й попыткой
	// ждём Backoff * 2^(n-1), но не больше MaxBackoff. Ноль — DefaultBackoff.
	Backoff time.Duration `json:"backoff" default:"1s"`
	// MaxBackoff — верхняя граница паузы; ноль — DefaultMaxBackoff.
	MaxBackoff time.Duration `json:"max_backoff" default:"1h"`
	// DeadLetter — топик DLQ для сообщений, исчерпавших MaxAttempts. Пустое
	// значение означает <topic><DefaultDLQSuffix>; исходный топик всё равно
	// сохраняется в заголовке flecta-original-topic.
	DeadLetter string `json:"dead_letter"`
}

// Значения по умолчанию для Section.
const (
	// DefaultMaxAttempts — число попыток до DLQ по умолчанию.
	DefaultMaxAttempts = 10
	// DefaultBackoff — базовая пауза backoff по умолчанию.
	DefaultBackoff = time.Second
	// DefaultMaxBackoff — верхняя граница паузы backoff по умолчанию.
	DefaultMaxBackoff = time.Hour
)

// Stats — срез состояния таблицы outbox для метрик.
//
// Категории не пересекаются и покрывают всю таблицу:
// Pending + Dead + Published равно числу строк. Опубликованное сообщение
// может иметь attempts >= MaxAttempts (markPublished инкрементирует счётчик),
// поэтому Dead дополнительно требует published_at IS NULL.
type Stats struct {
	// Pending — ещё не опубликованные сообщения, у которых остались попытки.
	Pending int64
	// Ready — часть Pending, которую publisher заберёт прямо сейчас:
	// next_attempt_at (для старых строк без него — created_at) уже наступил.
	Ready int64
	// Dead — исчерпавшие MaxAttempts или уже помеченные dead_letter_at.
	Dead int64
	// Published — доставленные сообщения (published_at заполнен).
	Published int64
	// Oldest — возраст самого старого Pending-сообщения; 0, если очередь пуста.
	Oldest time.Duration
}

// DeadMessage — сообщение из DLQ, лежащее в таблице outbox.
type DeadMessage struct {
	ID        int64
	Topic     string
	Key       string
	Headers   map[string]string
	Body      []byte
	Attempts  int
	LastError string
	CreatedAt time.Time
}

// ErrMaxAttempts — сообщение исчерпало Section.MaxAttempts и переведено в
// dead letter. Причина попадает в DLQ-заголовки как код outbox_max_attempts.
var ErrMaxAttempts error = maxAttemptsError{}

// maxAttemptsError — причина DLQ-перевода; ErrorCode даёт стабильный код.
type maxAttemptsError struct{}

func (maxAttemptsError) Error() string     { return "outbox: max attempts exceeded" }
func (maxAttemptsError) ErrorCode() string { return "outbox_max_attempts" }

// Outbox — писатель и фоновый publisher.
type Outbox struct {
	db  *db.DB
	pub broker.Publisher
	cfg Section
	log *slog.Logger

	// guard сериализует RunOnce внутри процесса: даже для диалектов с
	// SKIP LOCKED это дешевле, чем конкуренция за одни и те же строки, а для
	// SQLite — единственная защита от дублей в одном процессе.
	guard sync.Mutex
	// warnOnce выдаёт предупреждение о конкурентной публикации один раз.
	warnOnce sync.Once

	mu      sync.Mutex
	stop    chan struct{}
	running bool
	wg      sync.WaitGroup

	// shardWhere — SQL-условие шарда; пусто, если шардирование не включено
	// (total <= 1) или Outbox собран вручную в тестах.
	shardWhere string
}

// Option настраивает Outbox при создании.
type Option func(*options)

type options struct {
	shardIndex int
	shardTotal int
	shardSet   bool
}

// WithShard ограничивает публикацию частью таблицы: инстанс обрабатывает
// только строки с id % total == index. Это позволяет запустить несколько
// publisher'ов на одной таблице без дублей даже там, где нет SKIP LOCKED.
//
// total <= 1 отключает фильтр (один publisher на таблицу). index должен быть
// в диапазоне [0, total), total — положительным; иначе New вернёт ошибку.
// Для MySQL условие строится через MOD(id, total), для PostgreSQL и SQLite —
// через id % total.
//
// Фильтр влияет только на публикующую выборку RunOnce (включая перенос в DLQ);
// Stats, ListDead, ReplayDead, Purge и PurgeDead остаются табличными.
func WithShard(index, total int) Option {
	return func(o *options) {
		o.shardIndex = index
		o.shardTotal = total
		o.shardSet = true
	}
}

var tableRe = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

// New создаёт outbox.
//
// Публикацию можно развести по инстансам опцией WithShard; остальные Option
// зарезервированы под будущие настройки. Для регистрации в DI (flecta.Of не
// поддерживает variadic-конструкторы) используйте NewDefault.
func New(d *db.DB, pub broker.Publisher, cfg *Section, log *slog.Logger, opts ...Option) (*Outbox, error) {
	if d == nil {
		return nil, errors.New("outbox: nil db")
	}
	if pub == nil {
		return nil, errors.New("outbox: nil publisher")
	}
	var opt options
	for _, apply := range opts {
		if apply != nil {
			apply(&opt)
		}
	}
	if opt.shardSet {
		if opt.shardTotal <= 0 {
			return nil, fmt.Errorf("outbox: shard total must be positive, got %d", opt.shardTotal)
		}
		if opt.shardIndex < 0 || opt.shardIndex >= opt.shardTotal {
			return nil, fmt.Errorf("outbox: shard index %d out of range [0, %d)", opt.shardIndex, opt.shardTotal)
		}
	}
	c := Section{
		Table:       "flecta_outbox",
		Batch:       100,
		Interval:    time.Second,
		MaxAttempts: DefaultMaxAttempts,
		Backoff:     DefaultBackoff,
		MaxBackoff:  DefaultMaxBackoff,
	}
	if cfg != nil {
		if cfg.Table != "" {
			c.Table = cfg.Table
		}
		if cfg.Batch > 0 {
			c.Batch = cfg.Batch
		}
		if cfg.Interval > 0 {
			c.Interval = cfg.Interval
		}
		if cfg.MaxAttempts < 0 {
			return nil, fmt.Errorf("outbox: negative max_attempts %d", cfg.MaxAttempts)
		}
		if cfg.MaxAttempts > 0 {
			c.MaxAttempts = cfg.MaxAttempts
		}
		if cfg.Backoff < 0 {
			return nil, fmt.Errorf("outbox: negative backoff %s", cfg.Backoff)
		}
		if cfg.Backoff > 0 {
			c.Backoff = cfg.Backoff
		}
		if cfg.MaxBackoff < 0 {
			return nil, fmt.Errorf("outbox: negative max_backoff %s", cfg.MaxBackoff)
		}
		if cfg.MaxBackoff > 0 {
			c.MaxBackoff = cfg.MaxBackoff
		}
		if c.MaxBackoff < c.Backoff {
			c.MaxBackoff = c.Backoff
		}
		c.DeadLetter = strings.TrimSpace(cfg.DeadLetter)
	}
	if !tableRe.MatchString(c.Table) {
		return nil, fmt.Errorf("outbox: invalid table name %q", c.Table)
	}
	out := &Outbox{db: d, pub: pub, cfg: c, log: log}
	if opt.shardSet {
		out.shardWhere = shardPredicate(out.dialectName(), opt.shardIndex, opt.shardTotal)
	}
	return out, nil
}

// NewDefault — New без опций: конструктор для flecta.Of, который не
// поддерживает variadic-функции. Для шардирования используйте New напрямую.
func NewDefault(d *db.DB, pub broker.Publisher, cfg *Section, log *slog.Logger) (*Outbox, error) {
	return New(d, pub, cfg, log)
}

// Migrate создаёт таблицу под текущий диалект и догоняет колонки, которых нет
// в таблицах, созданных прошлыми версиями (next_attempt_at, dead_letter_at,
// last_error).
func (o *Outbox) Migrate(ctx context.Context) error {
	var ddl string
	switch o.dialectName() {
	case "postgres":
		ddl = fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (
			id BIGSERIAL PRIMARY KEY,
			topic TEXT NOT NULL,
			key TEXT NOT NULL DEFAULT '',
			headers JSONB NOT NULL DEFAULT '{}',
			body BYTEA NOT NULL,
			attempts INT NOT NULL DEFAULT 0,
			next_attempt_at TIMESTAMPTZ NOT NULL,
			dead_letter_at TIMESTAMPTZ,
			last_error TEXT,
			created_at TIMESTAMPTZ NOT NULL,
			published_at TIMESTAMPTZ
		)`, o.cfg.Table)
	case "mysql":
		ddl = fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (
			id BIGINT AUTO_INCREMENT PRIMARY KEY,
			topic VARCHAR(255) NOT NULL,
			key_v VARCHAR(255) NOT NULL DEFAULT '',
			headers JSON NOT NULL,
			body LONGBLOB NOT NULL,
			attempts INT NOT NULL DEFAULT 0,
			next_attempt_at DATETIME(6) NOT NULL,
			dead_letter_at DATETIME(6) NULL,
			last_error TEXT NULL,
			created_at DATETIME(6) NOT NULL,
			published_at DATETIME(6) NULL
		)`, o.cfg.Table)
	default: // sqlite
		ddl = fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			topic TEXT NOT NULL,
			key TEXT NOT NULL DEFAULT '',
			headers TEXT NOT NULL,
			body BLOB NOT NULL,
			attempts INTEGER NOT NULL DEFAULT 0,
			next_attempt_at TIMESTAMP NOT NULL,
			dead_letter_at TIMESTAMP,
			last_error TEXT,
			created_at TIMESTAMP NOT NULL,
			published_at TIMESTAMP
		)`, o.cfg.Table)
	}
	if _, err := o.db.Exec(ctx, ddl); err != nil {
		return err
	}
	return o.ensureColumns(ctx)
}

// ensureColumns добавляет колонки, появившиеся в этой версии, в таблицу,
// созданную прошлой версией. MySQL и SQLite не умеют ADD COLUMN IF NOT EXISTS,
// поэтому ошибка «колонка уже есть» игнорируется.
func (o *Outbox) ensureColumns(ctx context.Context) error {
	var stmts []string
	switch o.dialectName() {
	case "postgres":
		stmts = []string{
			fmt.Sprintf(`ALTER TABLE %s ADD COLUMN IF NOT EXISTS next_attempt_at TIMESTAMPTZ`, o.cfg.Table),
			fmt.Sprintf(`ALTER TABLE %s ADD COLUMN IF NOT EXISTS dead_letter_at TIMESTAMPTZ`, o.cfg.Table),
			fmt.Sprintf(`ALTER TABLE %s ADD COLUMN IF NOT EXISTS last_error TEXT`, o.cfg.Table),
		}
	case "mysql":
		stmts = []string{
			fmt.Sprintf(`ALTER TABLE %s ADD COLUMN next_attempt_at DATETIME(6) NULL`, o.cfg.Table),
			fmt.Sprintf(`ALTER TABLE %s ADD COLUMN dead_letter_at DATETIME(6) NULL`, o.cfg.Table),
			fmt.Sprintf(`ALTER TABLE %s ADD COLUMN last_error TEXT NULL`, o.cfg.Table),
		}
	default:
		stmts = []string{
			fmt.Sprintf(`ALTER TABLE %s ADD COLUMN next_attempt_at TIMESTAMP`, o.cfg.Table),
			fmt.Sprintf(`ALTER TABLE %s ADD COLUMN dead_letter_at TIMESTAMP`, o.cfg.Table),
			fmt.Sprintf(`ALTER TABLE %s ADD COLUMN last_error TEXT`, o.cfg.Table),
		}
	}
	for _, stmt := range stmts {
		if _, err := o.db.Exec(ctx, stmt); err != nil && !isDuplicateColumn(err) {
			return fmt.Errorf("outbox: migrate %s: %w", o.cfg.Table, err)
		}
	}
	return nil
}

// isDuplicateColumn распознаёт ошибку «колонка уже существует»: тексты
// различаются у SQLite, MySQL и PostgreSQL.
func isDuplicateColumn(err error) bool {
	msg := strings.ToLower(err.Error())
	for _, marker := range []string{"duplicate column", "already exists"} {
		if strings.Contains(msg, marker) {
			return true
		}
	}
	return false
}

// dialectName возвращает имя диалекта (пустая строка, если его нет).
func (o *Outbox) dialectName() string {
	if o.db.Dialect() == nil {
		return ""
	}
	return o.db.Dialect().Name()
}

// Purge удаляет опубликованные сообщения с published_at < before и
// возвращает число удалённых строк. before в будущем очищает всю
// опубликованную историю, неопубликованные сообщения остаются в очереди.
// Dead-letter-строки (dead_letter_at IS NOT NULL) Purge не трогает: их
// разбирает оператор. Метод работает по всей таблице, независимо от WithShard.
func (o *Outbox) Purge(ctx context.Context, before time.Time) (int64, error) {
	res, err := o.db.Exec(ctx, fmt.Sprintf(
		`DELETE FROM %s WHERE published_at IS NOT NULL AND published_at < :before`, o.cfg.Table),
		db.Named{"before": before})
	if err != nil {
		return 0, fmt.Errorf("outbox: purge: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("outbox: purge: %w", err)
	}
	return n, nil
}

// PurgeDead удаляет dead-letter-сообщения, ставшие dead до before, и
// возвращает число удалённых строк. Возрастом считается dead_letter_at, а для
// строк, исчерпавших MaxAttempts без отметки dead_letter_at (публикация в DLQ
// ещё не удалась), — created_at. Опубликованные и живые сообщения не
// трогаются. before в будущем очищает весь DLQ. Метод работает по всей
// таблице, независимо от WithShard.
func (o *Outbox) PurgeDead(ctx context.Context, before time.Time) (int64, error) {
	res, err := o.db.Exec(ctx, fmt.Sprintf(
		`DELETE FROM %s
		  WHERE published_at IS NULL
		    AND (dead_letter_at IS NOT NULL OR attempts >= :max_attempts)
		    AND COALESCE(dead_letter_at, created_at) < :before`, o.cfg.Table),
		db.Named{"max_attempts": o.cfg.MaxAttempts, "before": before})
	if err != nil {
		return 0, fmt.Errorf("outbox: purge dead: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("outbox: purge dead: %w", err)
	}
	return n, nil
}

// Stats собирает счётчики таблицы outbox для метрик. Метод работает по всей
// таблице, независимо от WithShard.
//
// Pending — published_at IS NULL, dead_letter_at IS NULL и attempts <
// MaxAttempts; Ready — те из Pending, у которых наступил next_attempt_at (для
// старых строк без next_attempt_at — created_at); Dead — исчерпавшие
// MaxAttempts или уже помеченные dead_letter_at; Published — опубликованные.
// Категории не пересекаются. Oldest — возраст самого старого Pending-сообщения
// (0 для пустой очереди).
func (o *Outbox) Stats(ctx context.Context) (Stats, error) {
	now := time.Now()
	const (
		pending = `published_at IS NULL AND dead_letter_at IS NULL AND attempts < :max_attempts`
		dead    = `published_at IS NULL AND (dead_letter_at IS NOT NULL OR attempts >= :max_attempts)`
	)
	row, err := o.db.QueryOne[statsRow](ctx, fmt.Sprintf(
		`SELECT COUNT(CASE WHEN %s THEN 1 END) AS pending,
		        COUNT(CASE WHEN %s AND COALESCE(next_attempt_at, created_at) <= :now THEN 1 END) AS ready,
		        COUNT(CASE WHEN %s THEN 1 END) AS dead,
		        COUNT(CASE WHEN published_at IS NOT NULL THEN 1 END) AS published
		   FROM %s`, pending, pending, dead, o.cfg.Table),
		db.Named{"max_attempts": o.cfg.MaxAttempts, "now": now})
	if err != nil {
		return Stats{}, fmt.Errorf("outbox: stats: %w", err)
	}
	s := Stats{
		Pending:   row.Pending,
		Ready:     row.Ready,
		Dead:      row.Dead,
		Published: row.Published,
	}

	oldest, err := o.db.QueryOne[oldestRow](ctx, fmt.Sprintf(
		`SELECT created_at FROM %s WHERE %s ORDER BY created_at LIMIT 1`,
		o.cfg.Table, pending),
		db.Named{"max_attempts": o.cfg.MaxAttempts})
	switch {
	case errors.Is(err, db.ErrNoRows):
		return s, nil
	case err != nil:
		return Stats{}, fmt.Errorf("outbox: stats oldest: %w", err)
	}
	if age := time.Since(oldest.CreatedAt); age > 0 {
		s.Oldest = age
	}
	return s, nil
}

// ListDead возвращает до limit dead-letter-сообщений, сначала старые (ORDER BY
// id). В выборку попадают и строки, исчерпавшие MaxAttempts, но ещё не
// помеченные dead_letter_at из-за неудачной публикации в DLQ. LastError —
// текст последней ошибки публикации; он пуст для строк, у которых ошибка не
// сохранялась (старые таблицы, ручная правка). limit должен быть
// положительным. Метод работает по всей таблице, независимо от WithShard.
func (o *Outbox) ListDead(ctx context.Context, limit int) ([]DeadMessage, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("outbox: list dead: limit must be positive, got %d", limit)
	}
	rows, err := o.db.Query[deadRow](ctx, fmt.Sprintf(
		`SELECT id, topic, key, headers, body, attempts,
		        COALESCE(last_error, '') AS last_error, created_at
		   FROM %s
		  WHERE published_at IS NULL
		    AND (dead_letter_at IS NOT NULL OR attempts >= :max_attempts)
		  ORDER BY id LIMIT %d`, o.cfg.Table, limit),
		db.Named{"max_attempts": o.cfg.MaxAttempts})
	if err != nil {
		return nil, fmt.Errorf("outbox: list dead: %w", err)
	}
	out := make([]DeadMessage, 0, len(rows))
	for _, r := range rows {
		var headers map[string]string
		if strings.TrimSpace(r.Headers) != "" {
			if err := jsonv2.Unmarshal([]byte(r.Headers), &headers); err != nil {
				return nil, fmt.Errorf("outbox: list dead %d: headers: %w", r.ID, err)
			}
		}
		out = append(out, DeadMessage{
			ID:        r.ID,
			Topic:     r.Topic,
			Key:       r.Key,
			Headers:   headers,
			Body:      r.Body,
			Attempts:  r.Attempts,
			LastError: r.LastError,
			CreatedAt: r.CreatedAt,
		})
	}
	return out, nil
}

// ReplayDead возвращает до limit dead-letter-сообщений в очередь: attempts = 0,
// next_attempt_at = created_at, dead_letter_at = NULL, last_error = NULL.
// Следующий RunOnce опубликует их заново; доставка остаётся at-least-once,
// поэтому если исходная публикация всё же дошла, получатель увидит дубль.
// Возвращает число возвращённых строк.
//
// Колонка next_attempt_at объявлена NOT NULL, поэтому вместо NULL (как хотелось
// бы для «готово сразу») записывается created_at: batchQuery читает
// COALESCE(next_attempt_at, created_at), и поведение получается тем же.
//
// Метод работает по всей таблице, независимо от WithShard.
func (o *Outbox) ReplayDead(ctx context.Context, limit int) (int64, error) {
	if limit <= 0 {
		return 0, fmt.Errorf("outbox: replay dead: limit must be positive, got %d", limit)
	}
	var replayed int64
	err := o.db.Tx(ctx, func(tx *db.Tx) error {
		rows, err := tx.Query[deadID](ctx, fmt.Sprintf(
			`SELECT id FROM %s
			  WHERE published_at IS NULL
			    AND (dead_letter_at IS NOT NULL OR attempts >= :max_attempts)
			  ORDER BY id LIMIT %d`, o.cfg.Table, limit),
			db.Named{"max_attempts": o.cfg.MaxAttempts})
		if err != nil {
			return err
		}
		for _, r := range rows {
			res, err := tx.Exec(ctx, fmt.Sprintf(
				`UPDATE %s SET attempts = 0, next_attempt_at = created_at,
				              dead_letter_at = NULL, last_error = NULL
				  WHERE id = :id`, o.cfg.Table),
				db.Named{"id": r.ID})
			if err != nil {
				return fmt.Errorf("message %d: %w", r.ID, err)
			}
			n, err := res.RowsAffected()
			if err != nil {
				return fmt.Errorf("message %d: %w", r.ID, err)
			}
			replayed += n
		}
		return nil
	})
	if err != nil {
		// Транзакция откачена: ни одна строка не вернулась в очередь.
		return 0, fmt.Errorf("outbox: replay dead: %w", err)
	}
	return replayed, nil
}

// Add записывает сообщения в outbox внутри транзакции. next_attempt_at
// выставляется в момент создания: первая попытка не ждёт backoff.
func (o *Outbox) Add(ctx context.Context, tx *db.Tx, msgs ...broker.Message) error {
	if tx == nil {
		return errors.New("outbox: nil transaction")
	}
	for _, m := range msgs {
		headers := m.Headers
		if headers == nil {
			headers = map[string]string{}
		}
		raw, err := jsonv2.Marshal(headers)
		if err != nil {
			return err
		}
		ts := m.Timestamp
		if ts.IsZero() {
			ts = time.Now()
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf(
			`INSERT INTO %s(topic, key, headers, body, attempts, next_attempt_at, created_at)
			 VALUES (:topic, :key, :headers, :body, 0, :ts, :ts)`, o.cfg.Table),
			db.Named{"topic": m.Topic, "key": m.Key, "headers": string(raw), "body": m.Body, "ts": ts},
		); err != nil {
			return err
		}
	}
	return nil
}

// RunOnce публикует одну пачку неотправленных сообщений.
//
// Сначала в DLQ выносятся сообщения, исчерпавшие MaxAttempts (включая те, что
// исчерпали их в этом же вызове), затем публикуется пачка, у которой
// attempts < MaxAttempts и next_attempt_at <= now. Неудачная публикация
// увеличивает attempts и откладывает следующую попытку по экспоненте, поэтому
// «отравленное» сообщение не блокирует остальные и не публикуется вечно.
//
// Для PostgreSQL и MySQL 8 пачка забирается в транзакции под
// FOR UPDATE SKIP LOCKED, поэтому параллельные publisher'ы не публикуют одно
// сообщение дважды. SQLite claim'а не имеет: один publisher на базу (WARN при
// конкуренции), иначе возможны дубли доставки — at-least-once их допускает,
// но терять сообщения нельзя.
func (o *Outbox) RunOnce(ctx context.Context) (int, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if !o.guard.TryLock() {
		o.warnContention()
		o.guard.Lock()
	}
	defer o.guard.Unlock()

	dlqErr := o.deadLetterExhausted(ctx)

	var (
		published int
		runErr    error
	)
	if o.usesSkipLocked() {
		published, runErr = o.runOnceLocked(ctx)
	} else {
		published, runErr = o.runOnce(ctx)
	}
	if runErr != nil {
		// Попытки выросли: часть строк могла исчерпать MaxAttempts.
		dlqErr = errors.Join(dlqErr, o.deadLetterExhausted(ctx))
	}
	return published, errors.Join(runErr, dlqErr)
}

// warnContention предупреждает о конкурентном RunOnce один раз на Outbox.
func (o *Outbox) warnContention() {
	o.warnOnce.Do(func() {
		if o.log == nil {
			return
		}
		if o.dialectName() == "sqlite" {
			o.log.Warn("outbox: concurrent RunOnce on SQLite; exactly one publisher per database is required (duplicates are possible)",
				"table", o.cfg.Table)
			return
		}
		o.log.Debug("outbox: concurrent RunOnce; строки разведены SKIP LOCKED", "table", o.cfg.Table)
	})
}

// runOnce — путь для диалектов без FOR UPDATE SKIP LOCKED (SQLite).
func (o *Outbox) runOnce(ctx context.Context) (int, error) {
	query, args := o.batchQuery(false)
	rows, err := o.db.Query[entry](ctx, query, args)
	if err != nil {
		return 0, err
	}
	if len(rows) == 0 {
		return 0, nil
	}

	if err := o.publish(ctx, rows); err != nil {
		return 0, errors.Join(err, o.reschedule(ctx, o.db, rows, err))
	}
	if err := o.markPublished(ctx, o.db, rows); err != nil {
		return 0, err
	}
	return len(rows), nil
}

// runOnceLocked — путь для Postgres и MySQL: выборка, публикация и отметка
// идут в одной транзакции, а SKIP LOCKED разводит конкурентных publisher'ов.
func (o *Outbox) runOnceLocked(ctx context.Context) (int, error) {
	var (
		published int
		pubErr    error
	)
	err := o.db.Tx(ctx, func(tx *db.Tx) error {
		query, args := o.batchQuery(true)
		rows, err := tx.Query[entry](ctx, query, args)
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}

		if err := o.publish(ctx, rows); err != nil {
			pubErr = err
			// попытки фиксируем отдельно, иначе откат транзакции потеряет счётчик
			return o.reschedule(ctx, tx, rows, err)
		}
		if err := o.markPublished(ctx, tx, rows); err != nil {
			return err
		}
		published = len(rows)
		return nil
	})
	if err != nil {
		if pubErr != nil {
			return 0, errors.Join(pubErr, err)
		}
		return 0, err
	}
	if pubErr != nil {
		return 0, pubErr
	}
	return published, nil
}

// usesSkipLocked сообщает, поддерживает ли диалект FOR UPDATE SKIP LOCKED:
// PostgreSQL и MySQL 8. SQLite его не умеет — там один publisher.
func supportsSkipLocked(dialect string) bool {
	switch dialect {
	case "postgres", "mysql":
		return true
	default:
		return false
	}
}

func (o *Outbox) usesSkipLocked() bool {
	switch o.dialectName() {
	case "postgres", "mysql":
		return true
	default:
		return false
	}
}

// batchQuery возвращает SELECT пачки сообщений, которым пора на публикацию, и
// параметры к нему: attempts < max_attempts и next_attempt_at <= now.
// COALESCE покрывает строки из таблиц прошлых версий, где next_attempt_at ещё
// NULL: для них моментом готовности считается created_at. При активном
// WithShard выборка ограничена строками своего шарда.
func (o *Outbox) batchQuery(locked bool) (string, db.Named) {
	where := `published_at IS NULL AND dead_letter_at IS NULL
		   AND attempts < :max_attempts
		   AND COALESCE(next_attempt_at, created_at) <= :now`
	if o.shardWhere != "" {
		where += "\n\t\t   AND " + o.shardWhere
	}
	q := fmt.Sprintf(
		`SELECT id, topic, key, headers, body, attempts FROM %s
		 WHERE %s
		 ORDER BY COALESCE(next_attempt_at, created_at), id LIMIT %d`,
		o.cfg.Table, where, o.cfg.Batch)
	if locked {
		// порядок важен для Postgres/MySQL: LIMIT идёт до FOR UPDATE
		q += " FOR UPDATE SKIP LOCKED"
	}
	return q, db.Named{"max_attempts": o.cfg.MaxAttempts, "now": time.Now()}
}

// shardPredicate возвращает SQL-условие шарда для диалекта. total <= 1
// означает отсутствие фильтра. index и total уже проверены New.
func shardPredicate(dialect string, index, total int) string {
	if total <= 1 {
		return ""
	}
	if strings.EqualFold(dialect, "mysql") {
		return fmt.Sprintf("MOD(id, %d) = %d", total, index)
	}
	return fmt.Sprintf("id %% %d = %d", total, index)
}

// deadLetterExhausted переопубликовывает в DLQ строки, исчерпавшие
// MaxAttempts, и помечает их dead_letter_at. Пока публикация в DLQ не удалась,
// строка остаётся в таблице (а попытка откладывается), поэтому сообщение не
// теряется: DLQ-публикация повторяется в следующем RunOnce.
func (o *Outbox) deadLetterExhausted(ctx context.Context) error {
	now := time.Now()
	where := `published_at IS NULL AND dead_letter_at IS NULL
		   AND attempts >= :max_attempts
		   AND COALESCE(next_attempt_at, created_at) <= :now`
	if o.shardWhere != "" {
		where += "\n\t\t   AND " + o.shardWhere
	}
	rows, err := o.db.Query[entry](ctx, fmt.Sprintf(
		`SELECT id, topic, key, headers, body, attempts FROM %s
		 WHERE %s
		 ORDER BY id LIMIT %d`, o.cfg.Table, where, o.cfg.Batch),
		db.Named{"max_attempts": o.cfg.MaxAttempts, "now": now})
	if err != nil {
		return fmt.Errorf("outbox: dead letter: %w", err)
	}
	if len(rows) == 0 {
		return nil
	}

	msgs := make([]broker.Message, 0, len(rows))
	for _, r := range rows {
		dlq := broker.DLQMessage(o.message(r), ErrMaxAttempts)
		dlq.Topic = o.deadLetterTopic(r.Topic)
		msgs = append(msgs, dlq)
	}

	pubCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := o.pub.Publish(pubCtx, msgs...); err != nil {
		// Откладываем повтор DLQ-публикации: attempts растёт, backoff тоже.
		// last_error не трогаем: там остаётся причина, почему сообщение dead.
		_ = o.reschedule(ctx, o.db, rows, nil)
		return fmt.Errorf("outbox: dead letter publish: %w", err)
	}
	for _, r := range rows {
		if _, err := o.db.Exec(ctx, fmt.Sprintf(
			`UPDATE %s SET dead_letter_at = :ts WHERE id = :id`, o.cfg.Table),
			db.Named{"ts": now, "id": r.ID}); err != nil {
			return fmt.Errorf("outbox: mark dead letter %d: %w", r.ID, err)
		}
	}
	if o.log != nil {
		o.log.Warn("outbox: messages moved to dead letter",
			"table", o.cfg.Table, "count", len(rows), "dlq", o.deadLetterTopic(""))
	}
	return nil
}

// deadLetterTopic возвращает топик DLQ: Section.DeadLetter или <topic>.dlq.
// Пустой topic (для лога) даёт DefaultDLQSuffix.
func (o *Outbox) deadLetterTopic(topic string) string {
	if o.cfg.DeadLetter != "" {
		return o.cfg.DeadLetter
	}
	return topic + DefaultDLQSuffix
}

// message восстанавливает сообщение из строки outbox.
func (o *Outbox) message(r entry) broker.Message {
	var headers map[string]string
	if len(r.Headers) > 0 {
		_ = jsonv2.Unmarshal([]byte(r.Headers), &headers)
	}
	return broker.Message{
		Topic:     r.Topic,
		Key:       r.Key,
		Headers:   headers,
		Body:      r.Body,
		Attempt:   r.Attempts,
		Timestamp: time.Now(),
	}
}

// publish доставляет пачку в брокер.
func (o *Outbox) publish(ctx context.Context, rows []entry) error {
	msgs := make([]broker.Message, 0, len(rows))
	for _, r := range rows {
		msgs = append(msgs, o.message(r))
	}

	pubCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := o.pub.Publish(pubCtx, msgs...); err != nil {
		return fmt.Errorf("outbox: publish: %w", err)
	}
	return nil
}

// backoff вычисляет паузу перед следующей попыткой.
func (o *Outbox) backoff(attempts int) time.Duration {
	return Backoff(o.cfg.Backoff, o.cfg.MaxBackoff, attempts)
}

// Backoff вычисляет экспоненциальную паузу перед попыткой attempts (1-based):
// base * 2^(attempts-1), но не больше max. base <= 0 даёт 0.
func Backoff(base, max time.Duration, attempts int) time.Duration {
	if base <= 0 {
		return 0
	}
	if max < base {
		max = base
	}
	if attempts < 1 {
		attempts = 1
	}
	d := base
	for i := 1; i < attempts; i++ {
		if d >= max/2 {
			return max
		}
		d *= 2
	}
	if d > max {
		return max
	}
	return d
}

// execer — общий интерфейс *db.DB и *db.Tx.
type execer interface {
	Exec(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// markPublished отмечает строки опубликованными (та же транзакция, если ex — *db.Tx).
// Текст прошлой ошибки очищается: после успешной доставки он не нужен.
func (o *Outbox) markPublished(ctx context.Context, ex execer, rows []entry) error {
	now := time.Now()
	for _, r := range rows {
		if _, err := ex.Exec(ctx, fmt.Sprintf(
			`UPDATE %s SET published_at = :ts, attempts = attempts + 1, last_error = NULL WHERE id = :id`, o.cfg.Table),
			db.Named{"ts": now, "id": r.ID}); err != nil {
			return err
		}
	}
	return nil
}

// reschedule увеличивает attempts и откладывает следующую попытку по
// экспоненте от текущего момента. Момент считается от now, а не от attempts,
// поэтому ручная правка attempts не сдвигает расписание в прошлое.
//
// Если cause не nil, его текст (до maxLastErrorLen рун) сохраняется в
// last_error. Повтор DLQ-публикации передаёт nil и не затирает ошибку,
// из-за которой сообщение стало dead.
func (o *Outbox) reschedule(ctx context.Context, ex execer, rows []entry, cause error) error {
	now := time.Now()
	var errs []error
	for _, r := range rows {
		attempts := r.Attempts + 1
		sets := `attempts = :attempts, next_attempt_at = :next`
		args := db.Named{"attempts": attempts, "next": now.Add(o.backoff(attempts)), "id": r.ID}
		if cause != nil {
			sets += `, last_error = :last_error`
			args["last_error"] = errorText(cause)
		}
		if _, err := ex.Exec(ctx, fmt.Sprintf(
			`UPDATE %s SET %s WHERE id = :id`, o.cfg.Table, sets), args); err != nil {
			errs = append(errs, fmt.Errorf("outbox: reschedule %d: %w", r.ID, err))
		}
	}
	return errors.Join(errs...)
}

// maxLastErrorLen — сколько рун текста ошибки хранить в last_error.
const maxLastErrorLen = 1024

// errorText готовит текст ошибки для колонки last_error: nil даёт пустую
// строку, слишком длинный текст обрезается по границе руны.
func errorText(err error) string {
	if err == nil {
		return ""
	}
	s := err.Error()
	if r := []rune(s); len(r) > maxLastErrorLen {
		s = string(r[:maxLastErrorLen])
	}
	return s
}

// Start запускает фоновую публикацию.
func (o *Outbox) Start() error {
	o.mu.Lock()
	if o.running {
		o.mu.Unlock()
		return nil
	}
	o.running = true
	o.stop = make(chan struct{})
	stop := o.stop
	o.mu.Unlock()

	o.wg.Add(1)
	go func() {
		defer o.wg.Done()
		ticker := time.NewTicker(o.cfg.Interval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				if n, err := o.RunOnce(context.Background()); err != nil && o.log != nil {
					o.log.Warn("outbox: publish failed", "err", err)
				} else if n > 0 && o.log != nil {
					o.log.Debug("outbox: published", "count", n)
				}
			}
		}
	}()
	return nil
}

// Stop останавливает фоновую публикацию.
func (o *Outbox) Stop(context.Context) error {
	o.mu.Lock()
	if !o.running {
		o.mu.Unlock()
		return nil
	}
	o.running = false
	close(o.stop)
	o.mu.Unlock()
	o.wg.Wait()
	return nil
}

// Init запускает outbox при сборке приложения.
func (o *Outbox) Init(context.Context) error { return o.Start() }

// Close останавливает outbox при остановке приложения.
func (o *Outbox) Close() error { return o.Stop(context.Background()) }

// Shutdown останавливает outbox при остановке DI-контейнера.
func (o *Outbox) Shutdown(ctx context.Context) error { return o.Stop(ctx) }

type entry struct {
	ID       int64  `db:"id"`
	Topic    string `db:"topic"`
	Key      string `db:"key"`
	Headers  string `db:"headers"`
	Body     []byte `db:"body"`
	Attempts int    `db:"attempts"`
}

// statsRow — агрегаты одного запроса Stats.
type statsRow struct {
	Pending   int64 `db:"pending"`
	Ready     int64 `db:"ready"`
	Dead      int64 `db:"dead"`
	Published int64 `db:"published"`
}

// oldestRow — created_at самого старого Pending-сообщения.
type oldestRow struct {
	CreatedAt time.Time `db:"created_at"`
}

// deadRow — строка для ListDead.
type deadRow struct {
	ID        int64     `db:"id"`
	Topic     string    `db:"topic"`
	Key       string    `db:"key"`
	Headers   string    `db:"headers"`
	Body      []byte    `db:"body"`
	Attempts  int       `db:"attempts"`
	LastError string    `db:"last_error"`
	CreatedAt time.Time `db:"created_at"`
}

// deadID — идентификатор строки для ReplayDead.
type deadID struct {
	ID int64 `db:"id"`
}
