package auth

import (
	"log/slog"
	"net/http"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/config"
	"github.com/trick77/flow/internal/httpapi"
)

// Dev is the dev mode: every request from the machine is the owner's. A loopback listener does not keep browsers
// out (any page open on the machine can send to 127.0.0.1, and DNS rebinding lets it read too), so the guard admits
// only a loopback Host and refuses requests whose Origin is another one (sameOrigin; a client sending neither
// Origin nor Referer, curl, may write). A request with an Authorization header takes the API token path (bearer),
// behind the loopback Host check too.
type Dev struct {
	httpapi.NotImplemented
	// Tokens verifies read-only API tokens; nil refuses every bearer request with unauthenticated.
	Tokens Tokens
	// Log takes the refusals of API tokens; nil is slog's default under area auth.
	Log *slog.Logger
}

// Require implements httpapi.Guard.
func (d Dev) Require(next http.Handler, token bool) http.Handler {
	log := d.Log
	if log == nil {
		log = slog.Default().With("area", "auth")
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !config.Loopback(r.Host) {
			httpapi.WriteError(w, apitypes.Fail(apitypes.ErrorCodeForbidden, ""))
			return
		}
		if bearer(w, r, next, d.Tokens, token, log) {
			return
		}
		if !sameOrigin(r, hostOrigin(r.Host), true) {
			httpapi.WriteError(w, apitypes.Fail(apitypes.ErrorCodeForbidden, ""))
			return
		}
		next.ServeHTTP(w, r)
	})
}

// GetAuthSession implements httpapi.Auth.
func (Dev) GetAuthSession(w http.ResponseWriter, _ *http.Request) {
	httpapi.WriteJSON(w, http.StatusOK, apitypes.AuthSession{SignedIn: true, Mode: apitypes.AuthModeDev, Name: "dev"})
}

// AuthLogin implements httpapi.Auth: signed in already, back to the app.
func (Dev) AuthLogin(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, "/", http.StatusFound)
}

// AuthLogout implements httpapi.Auth: there is no session to clear; the UI shows its sign-in screen, and signing in
// comes straight back.
func (Dev) AuthLogout(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusNoContent)
}
