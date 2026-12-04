package flowdfake

import (
	"bytes"
	"context"
	"fmt"
	"strings"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

// PutSecret implements flowdproto.API: the value is staged in memory under the request's key (Staged), refused as
// the real flowd refuses it. A permission.reply with provided moves it to the secret's name (Secret), as the host
// does; any other end of the request drops it.
func (f *Fake) PutSecret(_ context.Context, sessionID, key string, value []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.secretPuts++
	if !layout.ValidName(sessionID) || !layout.ValidName(key) {
		return fmt.Errorf("%w: secret key", flowdproto.ErrInvalid)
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
	f.secrets[stagedKey(sessionID, key)] = bytes.Clone(value)
	return nil
}

// DropSecret implements flowdproto.API: it drops a staged value.
func (f *Fake) DropSecret(_ context.Context, sessionID, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.secretDrops++
	if !layout.ValidName(sessionID) || !layout.ValidName(key) {
		return fmt.Errorf("%w: secret key", flowdproto.ErrInvalid)
	}
	delete(f.secrets, stagedKey(sessionID, key))
	return nil
}

// Staged returns the value staged under key (layout.SecretKey of the request id), as PutSecret last wrote it.
func (f *Fake) Staged(sessionID, key string) ([]byte, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.secrets[stagedKey(sessionID, key)]
	return bytes.Clone(v), ok
}

// Secret returns a session's secret name, as the provided reply moved it in.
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

// moveStaged makes the value staged for request requestID the session's secret name; callers hold mu.
func (f *Fake) moveStaged(sessionID, requestID, name string) {
	k := stagedKey(sessionID, layout.SecretKey(requestID))
	if v, ok := f.secrets[k]; ok {
		f.secrets[secretKey(sessionID, name)] = v
		delete(f.secrets, k)
	}
}

// dropStaged forgets the value staged for request requestID; callers hold mu.
func (f *Fake) dropStaged(sessionID, requestID string) {
	delete(f.secrets, stagedKey(sessionID, layout.SecretKey(requestID)))
}

// dropSecrets forgets every secret of a session, staged ones included, as StopSession on the real flowd; callers
// hold mu.
func (f *Fake) dropSecrets(sessionID string) {
	for k := range f.secrets {
		if strings.HasPrefix(k, sessionID+"/") {
			delete(f.secrets, k)
		}
	}
}

func secretKey(sessionID, name string) string { return sessionID + "/" + name }

// stagedKey cannot meet a secretKey: a name never starts with a dot.
func stagedKey(sessionID, key string) string { return sessionID + "/.pending/" + key }
