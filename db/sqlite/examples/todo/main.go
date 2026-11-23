// Пример: SQLite + миграции + generics-запросы + зарегистрированный RowMapper.
//
// Запуск: go run ./examples/todo из модуля db/sqlite.
package main

import (
	"context"
	"embed"
	"fmt"
	"log"
	"strings"

	"github.com/baibeicha/flecta/db"
	"github.com/baibeicha/flecta/db/migrate"
	"github.com/baibeicha/flecta/db/sqlite"
)

//go:embed migrations/*.sql
var migrations embed.FS

type Todo struct {
	ID    int64  `db:"id"`
	Title string `db:"title"`
	Done  bool   `db:"done"`
}

// todoMapper — свой маппер: обрезает пробелы и пишет заголовок капсом.
// Регистрируется по типу и дальше используется автоматически.
var todoMapper = db.MapperFunc[Todo](func(_ context.Context, row db.Row) (Todo, error) {
	var t Todo
	if err := row.Scan(&t.ID, &t.Title, &t.Done); err != nil {
		return t, err
	}
	t.Title = strings.ToUpper(strings.TrimSpace(t.Title))
	return t, nil
})

func main() {
	sqlite.Enable()
	db.RegisterMapper[Todo](todoMapper)

	ctx := context.Background()
	d, err := db.Open(ctx, &db.Section{
		Driver:  "sqlite",
		DSN:     "file:todo.db",
		MaxOpen: 1,
	}, nil)
	if err != nil {
		log.Fatal(err)
	}
	defer d.Close()

	m, err := migrate.New(migrations, "migrations", d, nil)
	if err != nil {
		log.Fatal(err)
	}
	if err := m.Init(ctx); err != nil {
		log.Fatal(err)
	}

	if _, err := d.Exec(ctx,
		`INSERT INTO todos(title, done) VALUES (:title, :done)`,
		db.Named{"title": "  write docs  ", "done": false}); err != nil {
		log.Fatal(err)
	}

	// auto/registered mapper: Todo из реестра
	todos, err := d.Query[Todo](ctx, `SELECT id, title, done FROM todos ORDER BY id`)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("registered mapper: %+v\n", todos)

	// QueryUsing — точечный маппер на один запрос
	raw, err := d.QueryUsing[Todo](ctx,
		db.MapperFunc[Todo](func(_ context.Context, row db.Row) (Todo, error) {
			var t Todo
			err := row.Scan(&t.ID, &t.Title, &t.Done)
			return t, err
		}),
		`SELECT id, title, done FROM todos`)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("ad-hoc mapper:     %+v\n", raw)
}
