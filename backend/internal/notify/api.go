package notify

import (
	"errors"
	"net/http"
	"regexp"
	"strings"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/httpapi"
	"github.com/trick77/flow/internal/webpush"
)

// API implements httpapi.Notifications.
type API struct{ Service *Service }

var _ httpapi.Notifications = (*API)(nil)

// tabRE is a tab id as a tab makes it.
var tabRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// errPushOff answers what needs push when it is off.
var errPushOff = apitypes.Fail(apitypes.ErrorCodeConflict, "push notifications are off")

// GetPush implements httpapi.Notifications.
func (a *API) GetPush(w http.ResponseWriter, _ *http.Request) {
	httpapi.WriteJSON(w, http.StatusOK, apitypes.PushConfig{Available: a.Service.Available(),
		PublicKey: a.Service.PublicKey()})
}

// SavePushSubscription implements httpapi.Notifications: a subscription made with another server key is refused,
// so the browser subscribes again with the current one.
func (a *API) SavePushSubscription(w http.ResponseWriter, r *http.Request) {
	var in apitypes.PushSubscription
	if err := httpapi.Decode(r, &in); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	if !a.Service.Available() {
		httpapi.WriteError(w, errPushOff)
		return
	}
	sub := webpush.Subscription{Endpoint: in.Endpoint, P256dh: in.Keys.P256dh, Auth: in.Keys.Auth}
	if err := webpush.ValidEndpoint(sub.Endpoint); err != nil {
		httpapi.WriteError(w, apitypes.Invalid("endpoint"))
		return
	}
	if err := sub.Validate(); err != nil {
		field := "keys.auth"
		if strings.Contains(err.Error(), "p256dh") {
			field = "keys.p256dh"
		}
		httpapi.WriteError(w, apitypes.Invalid(field))
		return
	}
	if in.ApplicationServerKey != a.Service.PublicKey() {
		httpapi.WriteError(w, apitypes.Invalid("applicationServerKey"))
		return
	}
	if err := a.Service.Subscribe(r.Context(), sub, r.UserAgent()); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// DeletePushSubscription implements httpapi.Notifications: 204 also when nothing was stored.
func (a *API) DeletePushSubscription(w http.ResponseWriter, r *http.Request) {
	var in apitypes.PushEndpoint
	if err := httpapi.Decode(r, &in); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	if err := a.Service.Store.Delete(r.Context(), in.Endpoint); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// TestPush implements httpapi.Notifications: answers once the push service took the test notification.
func (a *API) TestPush(w http.ResponseWriter, r *http.Request) {
	var in apitypes.PushEndpoint
	if err := httpapi.Decode(r, &in); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	if !a.Service.Available() {
		httpapi.WriteError(w, errPushOff)
		return
	}
	err := a.Service.Test(r.Context(), in.Endpoint)
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, ErrNotFound):
		httpapi.WriteError(w, apitypes.Fail(apitypes.ErrorCodeNotFound, "no such subscription"))
	case errors.Is(err, ErrRefused):
		httpapi.WriteError(w, apitypes.Fail(apitypes.ErrorCodeUpstream, "the push service refused the message"))
	default:
		httpapi.WriteError(w, err)
	}
}

// MarkPresence implements httpapi.Notifications; it works whether push is on or off.
func (a *API) MarkPresence(w http.ResponseWriter, r *http.Request) {
	var in apitypes.Presence
	if err := httpapi.Decode(r, &in); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	if !tabRE.MatchString(in.Tab) {
		httpapi.WriteError(w, apitypes.Invalid("tab"))
		return
	}
	a.Service.Presence.Mark(in.Tab, in.Active)
	w.WriteHeader(http.StatusNoContent)
}
