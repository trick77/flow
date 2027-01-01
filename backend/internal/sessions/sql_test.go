package sessions

import (
	"context"
	"testing"

	"github.com/trick77/flow/internal/event"
)

// A log a machine crash left shorter than its row takes the row back to its end: what the next host logs under the
// lost seqs is mirrored, unseen again, and a turn whose start is lost runs no more.
func TestFollow_logShorterThanRow(t *testing.T) {
	for _, tc := range []struct {
		name       string
		mirrored   func(t *testing.T) []event.Event
		left       int // how many of them the crash left
		next       func(t *testing.T) []event.Event
		status     string
		seq        int64
		wantUnseen bool
	}{
		{"the turn's end reuses lost seqs", func(t *testing.T) []event.Event {
			return []event.Event{turnStarted(t, 1), status(t, 2, event.SessionStatusWorking), text(t, 3, "a"),
				text(t, 4, "b"), text(t, 5, "c")}
		}, 2, func(t *testing.T) []event.Event {
			return []event.Event{turnEnded(t, 3, event.TurnOutcomeLost), status(t, 4, event.SessionStatusFailed)}
		}, "failed", 4, true},
		{"the turn's start is lost", func(t *testing.T) []event.Event {
			return []event.Event{status(t, 1, event.SessionStatusIdle), turnStarted(t, 2),
				status(t, 3, event.SessionStatusWorking)}
		}, 1, func(*testing.T) []event.Event { return nil }, "idle", 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			id := newSession(t, r)
			log := tc.mirrored(t)
			r.svc.mirror(t.Context(), scripted{API: r.sb.api, evs: log}, row(t, r, id), map[string]bool{},
				map[string]toolInfo{})
			full := int64(len(log))
			if se := row(t, r, id); se.LastSeq != full || se.TurnStartedAt == nil {
				t.Fatalf("before the crash: last_seq %d, turn open %v", se.LastSeq, se.TurnStartedAt != nil)
			}
			if err := r.svc.Store.MarkSeen(t.Context(), id, full); err != nil {
				t.Fatal(err)
			}
			left := log[:tc.left:tc.left]
			r.sb.api.Seed(id, left, int64(tc.left))
			ctx, cancel := context.WithCancel(t.Context())
			defer func() {
				cancel()
				r.svc.WaitFollowers()
			}()
			if err := r.svc.Start(ctx); err != nil {
				t.Fatal(err)
			}
			waitRow(t, r, id, func(se Session) bool { return se.LastSeq == int64(tc.left) })
			next := tc.next(t)
			r.sb.api.Seed(id, append(left, next...), int64(tc.left+len(next)))
			waitRow(t, r, id, func(se Session) bool { return se.LastSeq == tc.seq })
			if se := row(t, r, id); se.Status != tc.status || se.TurnStartedAt != nil || se.Unseen != tc.wantUnseen {
				t.Errorf("row %s, turn open %v, unseen %v; want %s, false, %v", se.Status, se.TurnStartedAt != nil,
					se.Unseen, tc.status, tc.wantUnseen)
			}
		})
	}
}

func TestSQL_GetByShortID(t *testing.T) {
	r := newRig(t)
	st := r.svc.Store.(SQL)
	mk := func(id, name string) {
		t.Helper()
		if err := st.Create(t.Context(), Session{ID: id, ProjectID: "p1", Name: name, Provider: "claude", Model: "m",
			Mode: "auto", Branch: "flow/" + name}, nil); err != nil {
			t.Fatal(err)
		}
	}
	mk("0190a1b2-c3d4-7e5f-8a9b-0123456789ab", "one")
	mk("0190a1b2-c3d4-7e5f-8a9b-aaaaaaaaaaaa", "two")
	mk("0190ffff-c3d4-7e5f-8a9b-aaaaaaaaaaaa", "three")
	for _, tc := range []struct {
		short string
		want  int
	}{
		{"0123456789ab", 1},
		{"aaaaaaaaaaaa", 2},
		{"bbbbbbbbbbbb", 0},
		{"%", 0},
		{"456789ab", 0},
	} {
		got, err := st.GetByShortID(t.Context(), tc.short)
		if err != nil || len(got) != tc.want {
			t.Errorf("GetByShortID(%q) = %d sessions, %v; want %d", tc.short, len(got), err, tc.want)
		}
	}
}
