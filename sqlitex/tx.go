package sqlitex

import (
	"context"
	"database/sql"
)

// InTx runs fn in a transaction and commits it. It rolls back when fn returns
// an error, which InTx then returns, panics, which it lets continue, or exits
// the goroutine (t.FailNow).
//
// Every transaction [Open] begins takes the write lock: pass
// &sql.TxOptions{ReadOnly: true} for one that only reads.
func InTx(ctx context.Context, db *sql.DB, opts *sql.TxOptions, fn func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, opts)
	if err != nil {
		return err
	}
	// Unconditional, so every way out of fn releases the write lock; a no-op
	// after Commit.
	defer tx.Rollback() //nolint:errcheck // nothing to do about a failed rollback
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}
