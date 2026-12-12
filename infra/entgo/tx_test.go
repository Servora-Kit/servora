package ent

import (
	"context"
	"errors"
	"strings"
	"testing"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
)

type stubTx struct {
	committed   bool
	rolledBack  bool
	commitErr   error
	rollbackErr error
}

func (f *stubTx) Commit() error {
	f.committed = true
	return f.commitErr
}

func (f *stubTx) Rollback() error {
	f.rolledBack = true
	return f.rollbackErr
}

func TestInTxLifecycle(t *testing.T) {
	ctx := context.Background()

	t.Run("commits on success", func(t *testing.T) {
		tx := &stubTx{}
		err := InTx(ctx, func(context.Context) (*stubTx, error) { return tx, nil }, func(got *stubTx) error {
			if got != tx {
				t.Fatalf("unexpected tx instance")
			}
			return nil
		})
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if !tx.committed || tx.rolledBack {
			t.Fatalf("expected commit=true rollback=false, got %+v", tx)
		}
	})

	t.Run("rolls back and joins error on callback failure", func(t *testing.T) {
		tx := &stubTx{rollbackErr: errors.New("rollback failed")}
		cbErr := errors.New("boom")
		err := InTx(ctx, func(context.Context) (*stubTx, error) { return tx, nil }, func(*stubTx) error {
			return cbErr
		})
		if !errors.Is(err, cbErr) || !errors.Is(err, tx.rollbackErr) {
			t.Fatalf("expected joined callback & rollback errors, got %v", err)
		}
		if tx.committed || !tx.rolledBack {
			t.Fatalf("expected commit=false rollback=true, got %+v", tx)
		}
	})

	t.Run("rolls back and re-panics on panic", func(t *testing.T) {
		tx := &stubTx{}
		defer func() {
			r := recover()
			if r != "panic-signal" {
				t.Fatalf("expected re-panic, got %v", r)
			}
			if tx.committed || !tx.rolledBack {
				t.Fatalf("expected rollback on panic, got %+v", tx)
			}
		}()
		_ = InTx(ctx, func(context.Context) (*stubTx, error) { return tx, nil }, func(*stubTx) error {
			panic("panic-signal")
		})
	})
}

func TestForUpdateDialectCompatibility(t *testing.T) {
	pg := entsql.Dialect(dialect.Postgres).Select("id").From(entsql.Table("organizations"))
	ForUpdate(pg)
	pgQuery, _ := pg.Query()
	if pg.Err() != nil {
		t.Fatalf("postgres ForUpdate error: %v", pg.Err())
	}
	if !strings.Contains(pgQuery, "FOR UPDATE") {
		t.Fatalf("postgres query = %q, want FOR UPDATE clause", pgQuery)
	}

	sq := entsql.Dialect(dialect.SQLite).Select("id").From(entsql.Table("organizations"))
	ForUpdate(sq)
	sqQuery, _ := sq.Query()
	if sq.Err() != nil {
		t.Fatalf("sqlite ForUpdate error: %v", sq.Err())
	}
	if strings.Contains(sqQuery, "FOR UPDATE") {
		t.Fatalf("sqlite query = %q, unexpectedly contains FOR UPDATE", sqQuery)
	}
}
