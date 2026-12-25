package system

import (
	"database/sql"
	"testing"
	"time"

	"github.com/trick77/flow/internal/store/storetest"
)

func openDB(t *testing.T) *sql.DB {
	t.Helper()
	return storetest.Open(t)
}

func insert(t *testing.T, s Store, x Sample) {
	t.Helper()
	if err := s.Insert(t.Context(), x); err != nil {
		t.Fatal(err)
	}
}

func ats(xs []Sample) []time.Time {
	out := make([]time.Time, len(xs))
	for i, x := range xs {
		out[i] = x.At
	}
	return out
}
