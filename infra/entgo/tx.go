package ent

import (
	"context"
	"errors"
	"fmt"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
)

// Tx captures the minimal commit/rollback contract satisfied by generated Ent transaction types.
type Tx interface {
	Commit() error
	Rollback() error
}

// InTx begins a transaction via begin, executes fn, rolls back on error or panic, and commits on success.
func InTx[T Tx](ctx context.Context, begin func(context.Context) (T, error), fn func(T) error) error {
	if begin == nil {
		return fmt.Errorf("ent tx: begin function is nil")
	}
	if fn == nil {
		return fmt.Errorf("ent tx: callback function is nil")
	}
	tx, err := begin(ctx)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	defer func() {
		if panicValue := recover(); panicValue != nil {
			_ = tx.Rollback()
			panic(panicValue)
		}
	}()
	if err := fn(tx); err != nil {
		return errors.Join(err, tx.Rollback())
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit transaction: %w", err)
	}
	return nil
}

// ForUpdate acquires a row-level UPDATE lock (SELECT ... FOR UPDATE) on dialects
// that support it (such as PostgreSQL and MySQL) while skipping it on SQLite, where
// write transactions are already serialized and FOR UPDATE syntax is unsupported.
func ForUpdate(s *entsql.Selector) {
	if s.Dialect() != dialect.SQLite {
		s.ForUpdate()
	}
}
