package flowdfake

import (
	"bytes"
	"context"
	"fmt"
	"strings"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

// PutSecret implements flowdproto.API: the value is kept in memory (Secret), refused as the real flowd refuses it.
func (f *Fake) PutSecret(_ context.Context, sessionID, name string, value []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.secretPuts++
	if !layout.ValidName(sessionID) || !layout.ValidName(name) {
		return fmt.Errorf("%w: secret name", flowdproto.ErrInvalid)
	}
	if len(value) == 0 || len(value) > flowdproto.MaxSecret {
		return fmt.Errorf("%w: secret of %d bytes", flowdproto.ErrInvalid, len(value))
	}
	if _, ok := f.sessions[sessionID]; !ok {
		return fmt.Errorf("%w: session %s", flowdproto.ErrNotFound, sessionID)
	}
	if f.secrets == nil {
		f.secrets = map[string][]byte{}
	}
	f.secrets[secretKey(sessionID, name)] = bytes.Clone(value)
	return nil
}

// DropSecret implements flowdproto.API.
func (f *Fake) DropSecret(_ context.Context, sessionID, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.secretDrops++
	if !layout.ValidName(sessionID) || !layout.ValidName(name) {
		return fmt.Errorf("%w: secret name", flowdproto.ErrInvalid)
	}
	delete(f.secrets, secretKey(sessionID, name))
	return nil
}

// Secret returns a session's secret as PutSecret last wrote it.
func (f *Fake) Secret(sessionID, name string) ([]byte, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.secrets[secretKey(sessionID, name)]
	return bytes.Clone(v), ok
}

// SecretCalls is the number of PutSecret and DropSecret calls so far, refused ones included.
func (f *Fake) SecretCalls() (puts, drops int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.secretPuts, f.secretDrops
}

// dropSecrets forgets every secret of a session, as StopSession on the real flowd; callers hold mu.
func (f *Fake) dropSecrets(sessionID string) {
	for k := range f.secrets {
		if strings.HasPrefix(k, sessionID+"/") {
			delete(f.secrets, k)
		}
	}
}

func secretKey(sessionID, name string) string { return sessionID + "/" + name }
