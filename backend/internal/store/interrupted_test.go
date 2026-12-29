package store_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/ncruces/go-sqlite3"
	"github.com/ncruces/go-sqlite3/driver"

	"github.com/trick77/flow/internal/store"
	"github.com/trick77/flow/internal/store/storetest"
)

func TestInterrupted(t *testing.T) {
	for _, c := range []struct {
		err  error
		want bool
	}{
		{midStatement(t), true},
		{fmt.Errorf("sqlite3: invalid _pragma: %w", sqlite3.INTERRUPT), true},
		{fmt.Errorf("list: %w", context.Canceled), true},
		{context.DeadlineExceeded, false},
		{sqlite3.BUSY, false},
		{errors.New("disk full"), false},
	} {
		if got := store.Interrupted(c.err); got != c.want {
			t.Errorf("Interrupted(%v) = %t, want %t", c.err, got, c.want)
		}
	}
}

// midStatement is the driver's own error for a statement whose context ends while it runs: the statement itself calls
// cancel. Exec, not Query: sql.Rows may answer the context's error in place of the driver's. The LIMIT ends the
// statement should nothing interrupt it.
func midStatement(t *testing.T) error {
	t.Helper()
	conn, err := storetest.Open(t).Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := conn.Raw(func(c any) error {
		return c.(driver.Conn).Raw().CreateFunction("cancel", 0, 0, func(fn sqlite3.Context, _ ...sqlite3.Value) {
			cancel()
			fn.ResultInt(1)
		})
	}); err != nil {
		t.Fatal(err)
	}
	_, err = conn.ExecContext(ctx, `WITH RECURSIVE c(x) AS (SELECT cancel() UNION ALL SELECT x+1 FROM c LIMIT 10000000)
		SELECT count(*) FROM c`)
	t.Logf("the driver's error: %v (%T)", err, err)
	if !errors.Is(err, sqlite3.INTERRUPT) || errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled mid-statement: %v, want the driver's own interrupt", err)
	}
	return err
}
