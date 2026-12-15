package sessions

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
)

// The last work.updated goes into the row and the summary; a session without one has none.
func TestWork_mirrored(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	id := newSession(t, r)
	se, err := r.svc.Store.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	ev := func(seq int64, w event.WorkUpdated) event.Event {
		b, err := json.Marshal(w)
		if err != nil {
			t.Fatal(err)
		}
		return event.Event{V: 1, Seq: seq, TS: time.Now(), Kind: event.KindWorkUpdated, Data: b}
	}
	first := event.WorkUpdated{Repos: []event.WorkRepo{{Repo: "o/a", Ahead: 1}}}
	last := event.WorkUpdated{Repos: []event.WorkRepo{{Repo: "o/a", Ahead: 2, Pushed: true, Pull: 241,
		GateFailed: true, GateStep: "go test"}}}
	r.svc.mirror(ctx, scripted{API: r.sb.api, evs: []event.Event{ev(1, first), ev(2, last), backgroundEvent(t, 3, 0)}},
		se, map[string]bool{}, map[string]toolInfo{})
	if se, err = r.svc.Store.Get(ctx, id); err != nil {
		t.Fatal(err)
	}
	sum, err := r.svc.Summary(ctx, se)
	if err != nil {
		t.Fatal(err)
	}
	want := &apitypes.Work{Repos: []apitypes.WorkRepo{{Repo: "o/a", Ahead: 2, Pushed: true, Pull: 241,
		GateFailed: true, GateStep: "go test"}}}
	if !reflect.DeepEqual(sum.Work, want) {
		t.Fatalf("work %+v, want %+v", sum.Work, want)
	}
	other, err := r.svc.Store.Get(ctx, newSession(t, r))
	if err != nil {
		t.Fatal(err)
	}
	if sum, _ := r.svc.Summary(ctx, other); sum.Work != nil {
		t.Fatalf("work on a session without one: %+v", sum.Work)
	}
}
