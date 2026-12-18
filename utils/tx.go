package utils

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
)

// InTx runs fn in one database transaction on db and commits it only if fn succeeds. fn's result is returned only
// after the commit has succeeded; if fn fails or panics, or the commit fails, everything fn wrote is rolled back.
//
// fn must make all its queries through the transaction it is given: a query on db itself would not see the
// transaction's writes, and could wait for the connection the transaction holds.
func InTx[T any](ctx context.Context, db *sql.DB, fn func(*sql.Tx) (T, error)) (T, error) {
	var none T

	// The transaction's connection is held here, not only by the transaction, so that it can be cleaned up when the
	// commit fails: SQLite keeps the transaction open after a failed COMMIT (SQLITE_BUSY, a deferred constraint),
	// and database/sql would otherwise return the connection to the pool still inside it.
	conn, err := db.Conn(ctx)
	if err != nil {
		return none, fmt.Errorf("getting a database connection: %w", err)
	}
	defer conn.Close()

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return none, fmt.Errorf("beginning transaction: %w", err)
	}
	defer rollback(conn, tx) // on panic; after Commit or Rollback it does nothing

	result, err := fn(tx)
	if err != nil {
		if rerr := rollback(conn, tx); rerr != nil {
			err = errors.Join(err, fmt.Errorf("rolling back: %w", rerr))
		}
		return none, err
	}
	if err := tx.Commit(); err != nil {
		err = fmt.Errorf("committing: %w", err)
		if _, rerr := conn.ExecContext(context.Background(), "ROLLBACK"); rerr != nil &&
			!strings.Contains(rerr.Error(), "no transaction is active") {
			discard(conn)
			err = errors.Join(err, fmt.Errorf("rolling back: %w", rerr))
		}
		return none, err
	}
	return result, nil
}

// rollback rolls tx back. If that fails, the connection may still be inside the transaction, and database/sql would
// return it to the pool as it is (it discards a connection only on driver.ErrBadConn): it is closed instead.
func rollback(conn *sql.Conn, tx *sql.Tx) error {
	err := tx.Rollback()
	if err == nil || errors.Is(err, sql.ErrTxDone) {
		return nil
	}
	discard(conn)
	return err
}

// discard makes database/sql close the connection instead of reusing it, as its state is unknown.
func discard(conn *sql.Conn) {
	conn.Raw(func(any) error { return driver.ErrBadConn })
}
