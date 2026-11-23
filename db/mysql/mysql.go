// Package mysql — драйвер MySQL (go-sql-driver/mysql) для flecta/db.
package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"

	gomysql "github.com/go-sql-driver/mysql"

	"github.com/baibeicha/flecta/db"
)

var once sync.Once

// Enable регистрирует драйвер "mysql" в flecta/db.
// DSN — стандартный для go-sql-driver: "user:pass@tcp(host:3306)/db?parseTime=true&tls=true".
//
// При открытии проверяется TLS: tls=false, tls=skip-verify и tls=preferred
// (а также отсутствие tls) не допускаются. Для разработки небезопасный режим
// разрешается явно — Section.AllowInsecureDSN / Connection.AllowInsecureDSN
// (JSON: allow_insecure_dsn).
//
// Диалект: `?`-плейсхолдеры, savepoints есть, RETURNING нет,
// LastInsertId поддерживается.
func Enable() {
	once.Do(func() {
		db.Register("mysql", func(_ context.Context, cfg *db.Connection) (*sql.DB, db.Dialect, error) {
			dsn := cfg.DSN.Reveal()
			if err := validateDSN(dsn, cfg.AllowInsecureDSN); err != nil {
				return nil, nil, err
			}
			handle, err := sql.Open("mysql", dsn)
			if err != nil {
				return nil, nil, err
			}
			return handle, db.QuestionDialect("mysql", false, true), nil
		})
	})
}

// validateDSN разбирает DSN и требует шифрование без пропуска проверки
// сертификата: tls=true или именованный TLS-конфиг. allowInsecure снимает
// требование (только для разработки).
func validateDSN(dsn string, allowInsecure bool) error {
	cfg, err := gomysql.ParseDSN(dsn)
	if err != nil {
		return fmt.Errorf("mysql: invalid DSN: %w", err)
	}
	if allowInsecure {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(cfg.TLSConfig)) {
	case "", "false", "skip-verify", "preferred":
		return errors.New(`mysql: insecure DSN: tls must be "true" or a custom TLS config; ` +
			`tls=false/skip-verify/preferred is not allowed — set allow_insecure_dsn: true for development`)
	default:
		return nil
	}
}
