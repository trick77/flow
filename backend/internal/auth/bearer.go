package auth

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strings"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/apitokens"
	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/httpapi"
)

// Tokens verifies read-only API tokens (apitokens.Service): apitokens.ErrUnknown for a secret no token has,
// apitokens.ErrExpired for one past its expiry.
type Tokens interface {
	Verify(ctx context.Context, plaintext string) (apitokens.Token, error)
}

// logPrefix is how much of a presented secret a refusal logs: "flow_" and 4 more, as the token list shows it.
const logPrefix = apitokens.PrefixLen

// bearer is the API token path of both modes. It applies only when the Authorization header is a Bearer (any case)
// with a Flow secret (apitokens.SecretPrefix) and then answers the request; handled is false for any other request,
// and the cookie path runs as before. A proxy in front may add its own Authorization (Basic, an id-token Bearer):
// that must not take a signed-in browser off its cookie. A token is admitted on a GET or HEAD to a token route (token)
// and served by next, its context marked (httpapi.WithToken), without the origin check or the cookie: a browser never
// sends the header by itself, so whoever sent it did so on purpose and there is no cross-site request to fend off.
//   - A malformed header, no Tokens, an unknown or an expired token: 401 unauthenticated.
//   - A valid token on anything but a GET or HEAD to a token route: 403 forbidden.
//
// Every refusal is logged at warn with the reason, the secret's first characters and the client's address.
func bearer(w http.ResponseWriter, r *http.Request, next http.Handler, tokens Tokens, token bool,
	log *slog.Logger) (handled bool) {
	scheme, secret, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	secret = strings.TrimSpace(secret)
	if !strings.EqualFold(scheme, "Bearer") || !strings.HasPrefix(secret, apitokens.SecretPrefix) {
		return false
	}
	refuse := func(code apitypes.ErrorCode, reason, secret string) {
		attrs := []any{"reason", reason}
		if secret != "" {
			attrs = append(attrs, "prefix", apitypes.CutBytes(secret, logPrefix))
		}
		log.Warn("api token refused", append(attrs, "ip", remoteIP(r))...)
		httpapi.WriteError(w, apitypes.Fail(code, ""))
	}
	if strings.ContainsAny(secret, " \t") {
		refuse(apitypes.ErrorCodeUnauthenticated, "malformed header", "")
		return true
	}
	if tokens == nil {
		refuse(apitypes.ErrorCodeUnauthenticated, "no token store", secret)
		return true
	}
	_, err := tokens.Verify(r.Context(), secret)
	switch {
	case errors.Is(err, apitokens.ErrExpired):
		refuse(apitypes.ErrorCodeUnauthenticated, "expired", secret)
		return true
	case errors.Is(err, apitokens.ErrUnknown):
		refuse(apitypes.ErrorCodeUnauthenticated, "unknown", secret)
		return true
	case err != nil:
		log.Error("verifying an api token failed", logging.Err(err))
		httpapi.WriteError(w, err)
		return true
	case r.Method != http.MethodGet && r.Method != http.MethodHead:
		refuse(apitypes.ErrorCodeForbidden, "method not allowed", secret)
		return true
	case !token:
		refuse(apitypes.ErrorCodeForbidden, "route not allowed", secret)
		return true
	}
	// Marked, so the handlers that answer raw text redact it for a token reader.
	next.ServeHTTP(w, r.WithContext(httpapi.WithToken(r.Context())))
	return true
}

// remoteIP is the client's address without its port.
func remoteIP(r *http.Request) string {
	if h, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return h
	}
	return r.RemoteAddr
}
