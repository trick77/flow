package notify

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/trick77/flow/internal/store"
)

// SQL is the Store on Flow's database.
type SQL struct{ DB *sql.DB }

var _ Store = SQL{}

const columns = `id, endpoint, p256dh, auth, vapid_key, user_agent, created_at, updated_at, last_success_at`

func scan(sc interface{ Scan(...any) error }) (Subscription, error) {
	var s Subscription
	var created, updated string
	var success sql.NullString
	err := sc.Scan(&s.ID, &s.Endpoint, &s.P256dh, &s.Auth, &s.VAPIDKey, &s.UserAgent, &created, &updated, &success)
	s.CreatedAt, s.UpdatedAt, s.LastSuccessAt = store.Parse(created), store.Parse(updated), store.ParseNull(success)
	return s, err
}

// Save implements Store: a new endpoint is inserted, a known one gets the keys, the server key, the user agent and
// updated_at of s (its id and created_at stay). In the same transaction only the MaxSubscriptions newest by
// updated_at are kept.
func (s SQL) Save(ctx context.Context, sub Subscription) (err error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()
	if _, err = tx.ExecContext(ctx, `INSERT INTO push_subscriptions (`+columns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (endpoint) DO UPDATE SET p256dh = excluded.p256dh, auth = excluded.auth,
		vapid_key = excluded.vapid_key, user_agent = excluded.user_agent, updated_at = excluded.updated_at`,
		sub.ID, sub.Endpoint, sub.P256dh, sub.Auth, sub.VAPIDKey, sub.UserAgent, store.Format(sub.CreatedAt),
		store.Format(sub.UpdatedAt), store.Null(sub.LastSuccessAt)); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM push_subscriptions WHERE id NOT IN
		(SELECT id FROM push_subscriptions ORDER BY updated_at DESC, id DESC LIMIT ?)`, MaxSubscriptions); err != nil {
		return err
	}
	return tx.Commit()
}

// Delete implements Store.
func (s SQL) Delete(ctx context.Context, endpoint string) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM push_subscriptions WHERE endpoint = ?`, endpoint)
	return err
}

// DeleteStale implements Store.
func (s SQL) DeleteStale(ctx context.Context, sub Subscription) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM push_subscriptions WHERE endpoint = ? AND p256dh = ? AND auth = ?`,
		sub.Endpoint, sub.P256dh, sub.Auth)
	return err
}

// List implements Store, newest first.
func (s SQL) List(ctx context.Context) ([]Subscription, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+columns+` FROM push_subscriptions ORDER BY updated_at DESC, id DESC`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Subscription
	for rows.Next() {
		sub, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sub)
	}
	return out, rows.Err()
}

// Get implements Store.
func (s SQL) Get(ctx context.Context, endpoint string) (Subscription, error) {
	sub, err := scan(s.DB.QueryRowContext(ctx, `SELECT `+columns+` FROM push_subscriptions WHERE endpoint = ?`,
		endpoint))
	if errors.Is(err, sql.ErrNoRows) {
		return Subscription{}, ErrNotFound
	}
	return sub, err
}

// MarkSent implements Store.
func (s SQL) MarkSent(ctx context.Context, endpoint string, at time.Time) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE push_subscriptions SET last_success_at = ? WHERE endpoint = ?`,
		store.Format(at), endpoint)
	return err
}
