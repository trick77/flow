package sessions

import (
	"context"
	"errors"
	"testing"

	"github.com/trick77/flow/internal/flowdproto"
)

// Every spec carries the owner's preferences as they are now (flowd keeps the first); without a reader the
// defaults, and a reader's failure fails the spec rather than starting with the defaults.
func TestSpec_preferences(t *testing.T) {
	r := newRig(t)
	se := Session{ID: "s1", Name: "one", Provider: "claude"}
	if sp, err := r.svc.Spec(t.Context(), se); err != nil || sp.Preferences != (flowdproto.Preferences{}) {
		t.Errorf("without a reader: %+v, %v", sp.Preferences, err)
	}
	want := flowdproto.Preferences{Attribution: true}
	r.svc.Preferences = func(context.Context) (flowdproto.Preferences, error) { return want, nil }
	if sp, err := r.svc.Spec(t.Context(), se); err != nil || sp.Preferences != want {
		t.Errorf("with a reader: %+v, %v", sp.Preferences, err)
	}
	r.svc.Preferences = func(context.Context) (flowdproto.Preferences, error) {
		return flowdproto.Preferences{}, errors.New("database closed")
	}
	if _, err := r.svc.Spec(t.Context(), se); err == nil {
		t.Error("a failed read gave a spec")
	}
}
