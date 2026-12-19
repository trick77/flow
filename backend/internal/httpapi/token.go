package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"

	"github.com/trick77/flow/internal/redact"
)

// tokenKey marks a request context admitted by an API token.
type tokenKey struct{}

// WithToken is ctx marked as a request an API token admitted; the Guard's token path sets it.
func WithToken(ctx context.Context) context.Context {
	return context.WithValue(ctx, tokenKey{}, true)
}

// ViaToken is whether ctx belongs to a request an API token admitted. A handler that answers raw text (setup lines,
// session events) redacts it then: a token reader is not the signed-in owner.
func ViaToken(ctx context.Context) bool {
	v, _ := ctx.Value(tokenKey{}).(bool)
	return v
}

// WriteReader answers v as JSON for whoever reads it: as it is for the signed-in owner, with every secret redact finds
// masked for a token reader. For answers with text of a session in them: what the owner typed, what an agent wrote.
func WriteReader(w http.ResponseWriter, r *http.Request, v any) {
	if ViaToken(r.Context()) {
		b, err := redactedJSON(v)
		if err != nil {
			WriteError(w, err)
			return
		}
		v = b
	}
	WriteJSON(w, http.StatusOK, v)
}

// redactedJSON is v as JSON with its secrets masked. Each decoded string is redacted on its own, not the JSON text as a
// whole: the URL userinfo pattern runs up to the next @ and would swallow a closing quote, merging two strings into
// one, still valid JSON but with keys gone. Numbers stay as written (UseNumber).
func redactedJSON(v any) (json.RawMessage, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var tree any
	if err := dec.Decode(&tree); err != nil {
		return nil, err
	}
	return json.Marshal(redactStrings(tree))
}

// redactStrings is v, a decoded JSON value, with every string (keys too) redacted.
func redactStrings(v any) any {
	switch t := v.(type) {
	case string:
		return redact.String(t)
	case []any:
		for i := range t {
			t[i] = redactStrings(t[i])
		}
		return t
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, e := range t {
			out[redact.String(k)] = redactStrings(e)
		}
		return out
	}
	return v
}
