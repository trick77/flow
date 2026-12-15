package credentials

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/httpapi"
)

// SecretsAPI implements httpapi.Secrets: the owner's stored secrets.
type SecretsAPI struct{ Service *Service }

var _ httpapi.Secrets = (*SecretsAPI)(nil)

// ListOwnerSecrets implements httpapi.Secrets: names and times, never a value.
func (a *SecretsAPI) ListOwnerSecrets(w http.ResponseWriter, r *http.Request) {
	list, err := a.Service.ListSecrets(r.Context())
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, list)
}

// PutOwnerSecret implements httpapi.Secrets: store or replace.
func (a *SecretsAPI) PutOwnerSecret(w http.ResponseWriter, r *http.Request) {
	var in apitypes.OwnerSecretValue
	if err := decodeSecret(r, &in); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	o, err := a.Service.SetSecret(r.Context(), r.PathValue("secretName"), in.Value)
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, o)
}

// maxSecretBody bounds a secret's request body: a value of flowdproto.MaxSecret bytes JSON-escaped at worst (\u00XX,
// six bytes per byte) and the object around it.
const maxSecretBody = 6*flowdproto.MaxSecret + 1024

// decodeSecret is httpapi.Decode for a body holding a secret: any refusal is invalid_request on value, never the
// decoder's message, which can quote a byte of the value.
func decodeSecret(r *http.Request, v *apitypes.OwnerSecretValue) error {
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		return apitypes.Invalid("Content-Type")
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, maxSecretBody+1))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil || dec.More() {
		return apitypes.Invalid("value")
	}
	return nil
}

// DeleteOwnerSecret implements httpapi.Secrets.
func (a *SecretsAPI) DeleteOwnerSecret(w http.ResponseWriter, r *http.Request) {
	err := a.Service.DeleteSecret(r.Context(), r.PathValue("secretName"))
	if errors.Is(err, ErrNotFound) {
		err = apitypes.Fail(apitypes.ErrorCodeNotFound, "")
	}
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
