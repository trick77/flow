package credentials

import (
	"context"
	"fmt"

	"github.com/trick77/flow/internal/store"
)

var _ SecretStore = SQL{}

// ListSecrets implements SecretStore, by name.
func (s SQL) ListSecrets(ctx context.Context) ([]OwnerSecret, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT id, name, sealed, created_at, updated_at FROM owner_secrets ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []OwnerSecret
	for rows.Next() {
		var o OwnerSecret
		var created, updated string
		if err := rows.Scan(&o.ID, &o.Name, &o.Sealed, &created, &updated); err != nil {
			return nil, err
		}
		o.CreatedAt, o.UpdatedAt = store.Parse(created), store.Parse(updated)
		out = append(out, o)
	}
	return out, rows.Err()
}

// PutSecret implements SecretStore.
func (s SQL) PutSecret(ctx context.Context, o OwnerSecret) (OwnerSecret, error) {
	var created string
	err := s.DB.QueryRowContext(ctx, `INSERT INTO owner_secrets (id, name, sealed, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (name) DO UPDATE SET sealed = excluded.sealed, updated_at = excluded.updated_at
		RETURNING id, created_at`,
		o.ID, o.Name, o.Sealed, store.Format(o.CreatedAt), store.Format(o.UpdatedAt)).Scan(&o.ID, &created)
	if err != nil {
		return OwnerSecret{}, err
	}
	o.CreatedAt = store.Parse(created)
	return o, nil
}

// DeleteSecret implements SecretStore.
func (s SQL) DeleteSecret(ctx context.Context, name string) error {
	res, err := s.DB.ExecContext(ctx, `DELETE FROM owner_secrets WHERE name = ?`, name)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: secret %s", ErrNotFound, name)
	}
	return nil
}
