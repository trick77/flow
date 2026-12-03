package httpapi

import "context"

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
