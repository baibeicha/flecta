// Package sqlite — драйвер SQLite (modernc.org/sqlite, без cgo) для flecta/db.
package sqlite

import (
	"context"
	"database/sql"
	"sync"

	_ "modernc.org/sqlite"

	"github.com/baibeicha/flecta/db"
)

var once sync.Once

// Enable регистрирует драйвер "sqlite" (DSN: путь к файлу или :memory:).
func Enable() {
	once.Do(func() {
		db.Register("sqlite", func(_ context.Context, cfg *db.Connection) (*sql.DB, db.Dialect, error) {
			handle, err := sql.Open("sqlite", cfg.DSN.Reveal())
			if err != nil {
				return nil, nil, err
			}
			return handle, db.QuestionDialect("sqlite", true, true), nil
		})
	})
}
