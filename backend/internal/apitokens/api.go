package apitokens

import (
	"net/http"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/httpapi"
)

// lifetimes are the expiresInDays a token may be created with; 0 never expires.
var lifetimes = map[int]bool{0: true, 30: true, 90: true}

// API implements httpapi.Tokens.
type API struct{ Service *Service }

var _ httpapi.Tokens = (*API)(nil)

func view(t Token) apitypes.ApiToken {
	return apitypes.ApiToken{ID: t.ID, Name: t.Name, Prefix: t.Prefix, CreatedAt: t.CreatedAt, ExpiresAt: t.ExpiresAt,
		LastUsedAt: t.LastUsedAt}
}

// ListAPITokens implements httpapi.Tokens: newest first, never a secret.
func (a *API) ListAPITokens(w http.ResponseWriter, r *http.Request) {
	list, err := a.Service.List(r.Context())
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	out := make([]apitypes.ApiToken, 0, len(list))
	for _, t := range list {
		out = append(out, view(t))
	}
	httpapi.WriteJSON(w, http.StatusOK, out)
}

// CreateAPIToken implements httpapi.Tokens: the secret is in this answer only.
func (a *API) CreateAPIToken(w http.ResponseWriter, r *http.Request) {
	var in apitypes.ApiTokenCreate
	if err := httpapi.Decode(r, &in); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	if !lifetimes[in.ExpiresInDays] {
		httpapi.WriteError(w, apitypes.Invalid("expiresInDays"))
		return
	}
	t, secret, err := a.Service.Create(r.Context(), in.Name, time.Duration(in.ExpiresInDays)*24*time.Hour)
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusCreated, apitypes.ApiTokenCreated{Token: view(t), Secret: secret})
}

// DeleteAPIToken implements httpapi.Tokens.
func (a *API) DeleteAPIToken(w http.ResponseWriter, r *http.Request) {
	if err := a.Service.Delete(r.Context(), r.PathValue("tokenId")); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
