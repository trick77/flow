package credentials

import (
	"context"
	"errors"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
	"github.com/trick77/flow/internal/store"
)

// Bounds of the owner's stored secrets. Every push of Env carries all of them, and flowd reads a push of at most
// event.MaxLine (1 MiB): MaxSecretsTotal JSON-escaped at worst (\u00XX, six bytes per byte) stays under it with the
// rest of the set. One value may be as large as a session secret (flowdproto.MaxSecret, an SSH key fits).
const (
	MaxSecrets      = 64
	MaxSecretsTotal = 128 << 10
)

// SetSecret stores or replaces the owner's secret name, its value as flowdproto.NormaliseSecret makes it. The value
// goes into no log line, error or response.
func (s *Service) SetSecret(ctx context.Context, name, value string) (apitypes.OwnerSecret, error) {
	if s.Secrets == nil {
		return apitypes.OwnerSecret{}, apitypes.Fail(apitypes.ErrorCodeNotImplemented, "")
	}
	if !layout.ValidName(name) {
		return apitypes.OwnerSecret{}, apitypes.Invalid("name")
	}
	value = flowdproto.NormaliseSecret(value)
	if value == "" || len(value) > flowdproto.MaxSecret {
		return apitypes.OwnerSecret{}, apitypes.Invalid("value")
	}
	// The check and the write are one step: two stores at once must not both fit under the bounds checked against
	// the same list.
	s.secretsMu.Lock()
	defer s.secretsMu.Unlock()
	list, err := s.Secrets.ListSecrets(ctx)
	if err != nil {
		return apitypes.OwnerSecret{}, err
	}
	// The bounds count what a push carries: the stored values that open, the one being replaced left out. One sealed
	// under another key is in no push and in no list, so it takes no room the owner cannot see or free.
	total, count := len(value), 1
	for _, o := range list {
		if o.Name == name {
			continue
		}
		plain, err := s.Sealer.Open(o.Sealed)
		if err != nil {
			continue
		}
		total += len(plain)
		count++
	}
	if count > MaxSecrets {
		return apitypes.OwnerSecret{}, apitypes.Invalid("secrets")
	}
	if total > MaxSecretsTotal {
		return apitypes.OwnerSecret{}, apitypes.Invalid("value")
	}
	sealed, err := s.Sealer.Seal([]byte(value))
	if err != nil {
		return apitypes.OwnerSecret{}, errors.New("credentials: sealing failed")
	}
	now := s.now().UTC()
	o, err := s.Secrets.PutSecret(ctx, OwnerSecret{ID: store.NewID(), Name: name, Sealed: sealed, CreatedAt: now,
		UpdatedAt: now})
	if err != nil {
		return apitypes.OwnerSecret{}, err
	}
	s.log().Info("owner secret stored", "name", name)
	s.changed()
	return ownerSecret(o), nil
}

// DeleteSecret removes the owner's secret name; ErrNotFound for none.
func (s *Service) DeleteSecret(ctx context.Context, name string) error {
	if s.Secrets == nil {
		return ErrNotFound
	}
	if err := s.Secrets.DeleteSecret(ctx, name); err != nil {
		return err
	}
	s.log().Info("owner secret deleted", "name", name)
	s.changed()
	return nil
}

// ListSecrets lists the owner's stored secrets by name, never a value. One that does not open with this seal key is
// left out, as Env leaves it out (Keys says why).
func (s *Service) ListSecrets(ctx context.Context) ([]apitypes.OwnerSecret, error) {
	out := []apitypes.OwnerSecret{}
	if s.Secrets == nil {
		return out, nil
	}
	list, err := s.Secrets.ListSecrets(ctx)
	if err != nil {
		return nil, err
	}
	for _, o := range list {
		if _, err := s.Sealer.Open(o.Sealed); err != nil {
			continue
		}
		out = append(out, ownerSecret(o))
	}
	return out, nil
}

// openSecrets is Env's Secrets: every stored secret opened; one that does not open is logged by name and left out.
func (s *Service) openSecrets(ctx context.Context) (map[string]string, error) {
	if s.Secrets == nil {
		return nil, nil
	}
	list, err := s.Secrets.ListSecrets(ctx)
	if err != nil {
		return nil, err
	}
	var out map[string]string
	for _, o := range list {
		plain, err := s.Sealer.Open(o.Sealed)
		if err != nil {
			s.log().Warn("stored owner secret does not open with this seal key; store it again", "name", o.Name)
			continue
		}
		if out == nil {
			out = map[string]string{}
		}
		out[o.Name] = string(plain)
	}
	return out, nil
}

func ownerSecret(o OwnerSecret) apitypes.OwnerSecret {
	return apitypes.OwnerSecret{Name: o.Name, CreatedAt: o.CreatedAt, UpdatedAt: o.UpdatedAt}
}
