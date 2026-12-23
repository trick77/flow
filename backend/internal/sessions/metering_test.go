package sessions

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/metering"
)

// The follower feeds the recorder, and sessions records started-session waits and pull-request changes through
// it: metering imports no area, so this compiles.
var (
	_ Meter                                             = (*metering.Recorder)(nil)
	_ func(context.Context, metering.PullRequest) error = (*metering.Recorder)(nil).RecordPullRequest
	_ func(context.Context, metering.Wait) error        = (*metering.Recorder)(nil).RecordWait
)

// brokenMeter refuses its first fails events (only of a kind, when set: the real ones take what they do not record)
// and keeps the seqs of those it takes.
type brokenMeter struct {
	fails int
	kind  event.EventKind
	took  []int64
}

func (m *brokenMeter) Observe(_ context.Context, _ metering.Session, e event.Event) error {
	if m.fails > 0 && (m.kind == "" || m.kind == e.Kind) {
		m.fails--
		return errors.New("broken")
	}
	m.took = append(m.took, e.Seq)
	return nil
}

func (m *brokenMeter) Forget(string) {}

// meterRig mirrors three events (working, a background count, idle) of one session through m; pass is one pass of its follower, d after
// the last, and answers the row's status and last seq.
func meterRig(t *testing.T, m Meter) (pass func(d time.Duration) (string, int64)) {
	t.Helper()
	r := newRig(t)
	id := quietRow(t, r)
	r.svc.Meter = m
	now := time.Now()
	r.svc.Now = func() time.Time { return now }
	evs := []event.Event{status(t, 1, event.SessionStatusWorking), backgroundEvent(t, 2, 0),
		status(t, 3, event.SessionStatusIdle)}
	ns := &noteState{}
	row := func() Session {
		se, err := r.svc.Store.Get(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		return se
	}
	return func(d time.Duration) (string, int64) {
		t.Helper()
		now = now.Add(d)
		r.svc.mirrorStream(t.Context(), t.Context(), scripted{API: r.sb.api, evs: evs}, row(), map[string]bool{},
			map[string]toolInfo{}, ns, false)
		se := row()
		return se.Status, se.LastSeq
	}
}

// A Meter that fails for a while loses nothing: the mirror waits at the event and hands it on again.
func TestMeter_transientFailure(t *testing.T) {
	m := &brokenMeter{fails: meterTries}
	pass := meterRig(t, m)
	for i := range meterTries {
		// Many tries in a short time, then few in a long one, are both no reason to go on without it.
		if st, seq := pass(0); seq != 0 {
			t.Fatalf("try %d: mirrored up to %d (%s)", i+1, seq, st)
		}
	}
	if st, seq := pass(time.Hour); seq != 3 || st != string(event.SessionStatusIdle) {
		t.Errorf("mirrored up to %d (%s), want 3 (idle)", seq, st)
	}
	if want := []int64{1, 2, 3}; !slices.Equal(m.took, want) {
		t.Errorf("took %v, want %v", m.took, want)
	}
}

// A Meter that fails for good does not hold the session's status: after meterTries and meterWait the mirror goes on
// without it, over every event that follows, and the other Meters get all of them.
func TestMeter_permanentFailure(t *testing.T) {
	broken, sound := &brokenMeter{fails: 1 << 30, kind: event.KindSessionStatus}, &brokenMeter{}
	pass := meterRig(t, Meters{broken, sound})
	for i := range meterTries - 1 {
		if _, seq := pass(meterWait); seq != 0 {
			t.Fatalf("try %d: mirrored up to %d", i+1, seq)
		}
	}
	if st, seq := pass(0); seq != 3 || st != string(event.SessionStatusIdle) {
		t.Errorf("mirrored up to %d (%s), want 3 (idle)", seq, st)
	}
	if got := slices.Compact(slices.Clone(sound.took)); !slices.Equal(got, []int64{1, 2, 3}) {
		t.Errorf("the sound one took %v, want 1, 2 and 3", got)
	}
}

// A Meter given up on takes no other one with it: that one's own short failure is still waited for.
func TestMeter_failuresCountedApart(t *testing.T) {
	broken, short := &brokenMeter{fails: 1 << 30, kind: event.KindSessionStatus},
		&brokenMeter{fails: 1, kind: event.KindSessionBackground}
	pass := meterRig(t, Meters{broken, short})
	for range meterTries - 1 {
		pass(meterWait)
	}
	if _, seq := pass(0); seq != 1 {
		t.Fatalf("mirrored up to %d, want 1: the short failure at 2 is waited for", seq)
	}
	if _, seq := pass(0); seq != 3 || !slices.Contains(short.took, 2) {
		t.Errorf("mirrored up to %d, the short one took %v; want 3 and 2 among them", seq, short.took)
	}
}
