package sessions

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"
	"unsafe"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/sandboxes"
)

// heldBy names the holders that still hold something of the session.
func heldBy(s *Service, id string) []string {
	var by []string
	for _, h := range s.holders() {
		if h.Holds(id) {
			by = append(by, fmt.Sprintf("%T", h))
		}
	}
	return by
}

// fillHolders puts something of the session into every map a holder has.
func fillHolders(s *Service, id string) {
	s.setChecked(id, "r1")
	s.mu.Lock()
	s.lastActive = map[string]time.Time{id: s.now()}
	s.stateOf(id).stoppedSeq = 7
	s.mu.Unlock()
	s.words.mu.Lock()
	s.words.byID = map[string]*doing{id: {}}
	s.words.mu.Unlock()
	s.toolSetsMu.Lock()
	s.toolSets = map[string]string{id: "Bash|"}
	s.toolSetsMu.Unlock()
}

// The archive of a lead stops its ended worker's host once more, after the worker's follower forgot it: nothing of the
// worker stays, with no idle pass to clean up.
func TestState_archiveOfAnEndedChild(t *testing.T) {
	r, lead := leadRig(t, apitypes.OrchestratedOpencode)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(func() {
		cancel()
		r.svc.WaitFollowers()
	})
	if err := r.svc.Start(ctx); err != nil {
		t.Fatal(err)
	}
	c := worker(t, r, "c1", lead)
	if err := r.svc.endLocked(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the ended worker forgotten by its follower", func() bool {
		r.svc.mu.Lock()
		followed := r.svc.follows[c.ID] != nil
		r.svc.mu.Unlock()
		return !followed && len(heldBy(r.svc, c.ID)) == 0
	})
	if err := r.svc.Archive(ctx, lead.ID); err != nil {
		t.Fatal(err)
	}
	if row(t, r, c.ID).ArchivedAt == nil {
		t.Fatal("the worker was not archived along")
	}
	if by := heldBy(r.svc, c.ID); len(by) != 0 {
		t.Errorf("still held by %v", by)
	}
}

// The sweep that stops an archived session's host, its cleanup done or failing once more, leaves nothing of it.
func TestState_sweep(t *testing.T) {
	for _, fails := range []bool{false, true} {
		t.Run(fmt.Sprint("cleanup fails ", fails), func(t *testing.T) {
			r := newRig(t)
			id := newSession(t, r)
			r.sb.warmErr = sandboxes.ErrNotWarm
			if err := r.svc.Archive(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			r.sb.warmErr = nil
			r.svc.forgetSession(id) // the archive's own forgetting is not what is tested
			r.sb.api.SetCleanupFails(id, fails)
			r.svc.Sweep(t.Context(), r.sb.api)
			if got := row(t, r, id).CleanupPending; got != fails {
				t.Fatalf("cleanup pending %v after the sweep", got)
			}
			if by := heldBy(r.svc, id); len(by) != 0 {
				t.Errorf("still held by %v", by)
			}
		})
	}
}

// Whatever a path left of an archived session goes with the next idle pass, in a sandbox that does not run and with no
// session left too; one not archived keeps its entries.
func TestState_idlePassForgetsTheArchived(t *testing.T) {
	r, _ := idleRig(t)
	gone, live := newSession(t, r), newSession(t, r)
	if err := r.svc.Archive(t.Context(), gone); err != nil {
		t.Fatal(err)
	}
	fillHolders(r.svc, gone)
	if got := heldBy(r.svc, gone); len(got) != len(r.svc.holders()) {
		t.Fatalf("held by %v only", got)
	}
	idlePass(t, r)
	if by := heldBy(r.svc, gone); len(by) != 0 {
		t.Errorf("archived, still held by %v", by)
	}
	if _, known := r.svc.schedule(live); !known {
		t.Error("the live session's schedule was forgotten")
	}

	r.sb.warmErr = sandboxes.ErrNotWarm
	if err := r.svc.Archive(t.Context(), live); err != nil {
		t.Fatal(err)
	}
	fillHolders(r.svc, live)
	idlePass(t, r)
	if by := heldBy(r.svc, live); len(by) != 0 {
		t.Errorf("no session left, still held by %v", by)
	}
}

// Work beside the session's lock that lands after the archive notes nothing that stays.
func TestState_lateNoteAfterTheArchive(t *testing.T) {
	for _, tc := range []struct {
		name string
		late func(r *rig, id string)
	}{
		{"schedule read back", func(r *rig, id string) { r.svc.recoverScheduled(context.Background(), r.sb.api, id) }},
		{"helper title", func(r *rig, id string) { r.svc.renameWhenIdle(context.Background(), id, "Better title") }},
		{"settle of a sent revision", func(r *rig, id string) {
			r.svc.oweSettle(id)
			r.svc.settleSent(context.Background(), id)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			id := newSession(t, r)
			// The turn's end was never mirrored: the row says so for good.
			if err := r.svc.Store.ApplyMirror(t.Context(), id, Mirror{Status: string(event.SessionStatusWorking),
				TurnStarted: true}); err != nil {
				t.Fatal(err)
			}
			if err := r.svc.Archive(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			r.svc.forgetSession(id)
			tc.late(r, id)
			if by := heldBy(r.svc, id); len(by) != 0 {
				t.Errorf("still held by %v", by)
			}
		})
	}
}

// selfFreed are the maps by string of Service, and of its parts, that no holder covers, and why.
var selfFreed = map[string]string{
	"follows":         "a follower takes its own entry out as it ends",
	"locks":           "the last unlock drops the entry",
	"recoverBusy":     "the read drops its entry as it returns",
	"sending":         "the send drops its entry as it returns",
	"freezing":        "the send of the revision drops its entry as it returns",
	"waitHolds":       "the last hold let go drops the entry",
	"worktreesUnsure": "outlives the follower on purpose: a failed remove's next start is no resume",
	"inflight":        "by request id",
	"replyBackoff":    "each pass keeps only what is still due (replyPass)",
	"revisionBackoff": "by revision still to send, each pass keeps only those (deliverRevisions)",
	"recapWork.fails": "kept past the archive for the final recap pass, dropped by age (recapStateTTL)",
	"pulls.asked":     "rebuilt each round",
	"pulls.fresh":     "rebuilt each round",
	"pulls.shown":     "rebuilt each round",
}

// stringMaps are the paths of v's maps keyed by a plain string, those in struct values of this package included.
func stringMaps(v reflect.Value, path string) map[string]reflect.Value {
	out := map[string]reflect.Value{}
	for i := range v.NumField() {
		f, name := v.Field(i), path+v.Type().Field(i).Name
		switch {
		case f.Kind() == reflect.Map && f.Type().Key() == reflect.TypeFor[string]():
			out[name] = f
		case f.Kind() == reflect.Struct && f.Type().PkgPath() == v.Type().PkgPath():
			for n, m := range stringMaps(f, name+".") {
				out[n] = m
			}
		}
	}
	return out
}

// Every map of Service that may be keyed by session id is one a holder covers, all the way: held, listed and gone with
// forgetSession. One that is not says why in selfFreed.
func TestState_everyMapHasAHolder(t *testing.T) {
	const id = "s1"
	var names []string
	for name := range stringMaps(reflect.ValueOf(&Service{}).Elem(), "") {
		names = append(names, name)
	}
	for name := range selfFreed {
		if !slices.Contains(names, name) {
			t.Errorf("selfFreed names %s: no such map", name)
		}
	}
	for _, name := range names {
		s := &Service{}
		m := stringMaps(reflect.ValueOf(s).Elem(), "")[name]
		m = reflect.NewAt(m.Type(), unsafe.Pointer(m.UnsafeAddr())).Elem() // the field is unexported
		entry := reflect.Zero(m.Type().Elem())
		if entry.Kind() == reflect.Pointer {
			entry = reflect.New(entry.Type().Elem())
		}
		m.Set(reflect.MakeMap(m.Type()))
		m.SetMapIndex(reflect.ValueOf(id), entry)
		held := len(heldBy(s, id)) > 0
		switch _, excepted := selfFreed[name]; {
		case excepted && held:
			t.Errorf("%s has a holder: take it off selfFreed", name)
		case excepted:
			continue
		case !held:
			t.Errorf("%s: no holder covers it (Service.holders), and selfFreed gives no reason", name)
			continue
		}
		if !slices.Contains(s.heldIDs(), id) {
			t.Errorf("%s: its holder does not list the session", name)
		}
		if s.forgetSession(id); m.Len() != 0 {
			t.Errorf("%s: still there after forgetSession", name)
		}
	}
}
