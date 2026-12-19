package signals

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/httpapi"
)

// publishTimeout bounds the read of a signal for its signal.updated.
const publishTimeout = 10 * time.Second

// API implements httpapi.Signals over the Service, and turns the service's changes into app events
// (PublishUpdated, PublishRemoved: the service's Publish and Removed).
type API struct {
	Service *Service
	// Publish sends an app event (signal.updated, signal.removed); it must not block. nil: none.
	Publish func(apitypes.AppEvent)

	// publishing makes a signal's read and its event one step, and orders it with the removal's event: two changes
	// that read in one order and published in the other would leave the older state shown, and an update published
	// after the removal would show a pruned signal again.
	publishing sync.Mutex
}

var _ httpapi.Signals = (*API)(nil)

// apiError is err as the API answers it: the service's own errors as their codes, an *apitypes.Error as it is,
// anything else internal (httpapi.WriteError).
func apiError(err error) error {
	var ae *apitypes.Error
	switch {
	case errors.As(err, &ae):
		return err
	case errors.Is(err, ErrNotFound):
		return apitypes.Fail(apitypes.ErrorCodeNotFound, "")
	}
	return err
}

func (a *API) fail(w http.ResponseWriter, err error) { httpapi.WriteError(w, apiError(err)) }

func (a *API) publish(e apitypes.AppEvent) {
	if a.Publish != nil {
		a.Publish(e)
	}
}

// PublishUpdated sends signal.updated with the signal as it is now (the service's Publish); one that cannot be
// read (pruned meanwhile) sends nothing. The read is bounded by publishTimeout and outlives the request that
// caused the change.
func (a *API) PublishUpdated(signalID string) {
	a.publishing.Lock()
	defer a.publishing.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), publishTimeout)
	defer cancel()
	d, err := a.Service.Get(ctx, signalID)
	if err != nil {
		if !errors.Is(err, ErrNotFound) {
			a.Service.log().Warn("signals: a change not published", "signal", signalID, "err", err)
		}
		return
	}
	s := d.Signal
	a.publish(apitypes.AppEvent{Kind: apitypes.AppEventKindSignalUpdated, Signal: &s, SignalID: s.ID})
}

// PublishRemoved sends signal.removed (the service's Removed).
func (a *API) PublishRemoved(signalID string) {
	a.publishing.Lock()
	defer a.publishing.Unlock()
	a.publish(apitypes.AppEvent{Kind: apitypes.AppEventKindSignalRemoved, SignalID: signalID})
}

// ListSignals implements httpapi.Signals; it reads ?filter= (open, done or all; an unknown one is
// invalid_request with the field filter).
func (a *API) ListSignals(w http.ResponseWriter, r *http.Request) {
	list, err := a.Service.List(r.Context(), r.URL.Query().Get("filter"))
	if err != nil {
		a.fail(w, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, apitypes.SignalList{Items: list})
}

// GetSignal implements httpapi.Signals: one signal with the pushes its findings came with.
func (a *API) GetSignal(w http.ResponseWriter, r *http.Request) {
	d, err := a.Service.Get(r.Context(), r.PathValue("signalId"))
	if err != nil {
		a.fail(w, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, d)
}

// AcknowledgeSignal implements httpapi.Signals: the signal stops counting on Signals.
func (a *API) AcknowledgeSignal(w http.ResponseWriter, r *http.Request) {
	if err := a.Service.Acknowledge(r.Context(), r.PathValue("signalId")); err != nil {
		a.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// GetSignalSettings implements httpapi.Signals.
func (a *API) GetSignalSettings(w http.ResponseWriter, r *http.Request) {
	st, err := a.Service.Settings(r.Context())
	if err != nil {
		a.fail(w, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, st)
}

// UpdateSignalSettings implements httpapi.Signals. Pointers, unlike the generated type's omitempty fields: an
// absent field is no change, an empty mcpServerId the choice cleared. The fields the update leaves out keep their
// stored value on the way to the service.
func (a *API) UpdateSignalSettings(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Enabled     *bool                        `json:"enabled"`
		MCPServerID *string                      `json:"mcpServerId"`
		Projects    []apitypes.SignalProjectShip `json:"projects"`
	}
	if err := httpapi.Decode(r, &in); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	cur, err := a.Service.Settings(r.Context())
	if err != nil {
		a.fail(w, err)
		return
	}
	up := apitypes.SignalSettingsUpdate{Enabled: cur.Enabled, MCPServerID: cur.MCPServerID, Projects: in.Projects}
	if in.Enabled != nil {
		up.Enabled = *in.Enabled
	}
	if in.MCPServerID != nil {
		up.MCPServerID = *in.MCPServerID
	}
	st, err := a.Service.UpdateSettings(r.Context(), up)
	if err != nil {
		a.fail(w, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, st)
}

// CreateSignalToken implements httpapi.Signals: the token is in the answer this once.
func (a *API) CreateSignalToken(w http.ResponseWriter, r *http.Request) {
	t, err := a.Service.CreateToken(r.Context())
	if err != nil {
		a.fail(w, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, t)
}
