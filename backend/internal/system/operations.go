package system

import "context"

// Ops is the aggregate reads of the usage ledger the operations figures need. Windows are half-open [from, to) in
// store.Format text; every read is read-only.
type Ops interface {
	// TurnCounts counts the turns that ended in the window, and of those the ones that ended in an error or were lost.
	TurnCounts(ctx context.Context, from, to string) (turns, errors int, err error)
	// Counters sums the counters' counts by when they happened, per counter; a counter without rows is missing.
	Counters(ctx context.Context, from, to string) (map[string]int64, error)
	// Waits sums the waits that started in the window per reason, in no order; a reason without rows is missing.
	Waits(ctx context.Context, from, to string) ([]WaitTotal, error)
}

// WaitTotal is the waits of one reason added up.
type WaitTotal struct {
	Reason  string
	TotalMs int64
	Count   int
}

var _ Ops = SQL{}

// TurnCounts implements Ops.
func (s SQL) TurnCounts(ctx context.Context, from, to string) (turns, errors int, err error) {
	err = s.DB.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(outcome IN ('error', 'lost')), 0)
		FROM metering_turns WHERE ended_at >= ? AND ended_at < ?`, from, to).Scan(&turns, &errors)
	return turns, errors, err
}

// Counters implements Ops.
func (s SQL) Counters(ctx context.Context, from, to string) (map[string]int64, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT counter, SUM(count) FROM metering_counters
		WHERE at >= ? AND at < ? GROUP BY counter`, from, to)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]int64{}
	for rows.Next() {
		var c string
		var n int64
		if err := rows.Scan(&c, &n); err != nil {
			return nil, err
		}
		out[c] = n
	}
	return out, rows.Err()
}

// Waits implements Ops.
func (s SQL) Waits(ctx context.Context, from, to string) ([]WaitTotal, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT reason, SUM(duration_ms), COUNT(*) FROM metering_waits
		WHERE started_at >= ? AND started_at < ? GROUP BY reason`, from, to)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []WaitTotal
	for rows.Next() {
		var x WaitTotal
		if err := rows.Scan(&x.Reason, &x.TotalMs, &x.Count); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}
