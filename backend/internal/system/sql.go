package system

import (
	"context"
	"database/sql"
	"time"

	"github.com/trick77/flow/internal/store"
)

// SQL is the Store on Flow's database.
type SQL struct{ DB *sql.DB }

var _ Store = SQL{}

// Insert implements Store.
func (s SQL) Insert(ctx context.Context, x Sample) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO system_samples (at, cpu_some_avg10, cpu_full_avg10, mem_current,
		mem_max, processes, process_limit) VALUES (?, ?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`,
		store.Format(x.At), x.CPUSomeAvg10, x.CPUFullAvg10, x.MemCurrent, x.MemMax, x.Processes, x.ProcessLimit)
	return err
}

// Prune implements Store.
func (s SQL) Prune(ctx context.Context, before time.Time) (int64, error) {
	res, err := s.DB.ExecContext(ctx, `DELETE FROM system_samples WHERE at < ?`, store.Format(before))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// Window implements Store.
func (s SQL) Window(ctx context.Context, from, to time.Time) ([]Sample, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT at, cpu_some_avg10, cpu_full_avg10, mem_current, mem_max, processes,
		process_limit FROM system_samples WHERE at >= ? AND at < ? ORDER BY at`, store.Format(from), store.Format(to))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Sample
	for rows.Next() {
		var x Sample
		var at string
		if err := rows.Scan(&at, &x.CPUSomeAvg10, &x.CPUFullAvg10, &x.MemCurrent, &x.MemMax, &x.Processes,
			&x.ProcessLimit); err != nil {
			return nil, err
		}
		x.At = store.Parse(at)
		out = append(out, x)
	}
	return out, rows.Err()
}
