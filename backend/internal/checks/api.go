package checks

import (
	"net/http"

	"github.com/trick77/flow/internal/httpapi"
)

// API implements httpapi.Checks.
type API struct{ Service *Service }

var _ httpapi.Checks = (*API)(nil)

// ListFlakyTests implements httpapi.Checks.
func (a *API) ListFlakyTests(w http.ResponseWriter, r *http.Request) {
	list, err := a.Service.Flaky(r.Context(), r.PathValue("projectId"))
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, list)
}
