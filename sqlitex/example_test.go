package sqlitex_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/neodata-io/neokit/errs"
	"github.com/neodata-io/neokit/sqlitex"
)

var migrations = []sqlitex.Migration{
	{Name: "tasks", Up: func(tx *sql.Tx) error {
		_, err := tx.Exec(`CREATE TABLE task (id TEXT PRIMARY KEY, title TEXT NOT NULL)`)
		return err
	}},
	// Append only: a step's position is its version.
}

// A store in four calls: open with migrations, write in a transaction, read
// through Query, and let CheckAffected turn a missing row into a 404.
func Example() {
	dir, _ := os.MkdirTemp("", "example") // t.TempDir() in a test; never ":memory:"
	defer os.RemoveAll(dir)
	ctx := context.Background()

	db, err := sqlitex.Open(filepath.Join(dir, "app.db"), func(db *sql.DB) error {
		return sqlitex.Migrate(db, migrations)
	})
	if err != nil {
		panic(err)
	}
	defer db.Close()

	err = sqlitex.InTx(ctx, db, nil, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO task (id, title) VALUES (?, ?), (?, ?)`,
			"1", "write tests", "2", "ship")
		return err
	})
	if err != nil {
		panic(err)
	}

	titles, err := sqlitex.Query(ctx, db, `SELECT title FROM task ORDER BY id`, nil,
		func(r *sql.Rows) (string, error) {
			var s string
			return s, r.Scan(&s)
		})
	fmt.Println(titles, err)

	res, err := db.ExecContext(ctx, `DELETE FROM task WHERE id = ?`, "missing")
	if err == nil {
		err = sqlitex.CheckAffected(res)
	}
	fmt.Println(errors.Is(err, errs.ErrNotFound))
	// Output:
	// [write tests ship] <nil>
	// true
}
