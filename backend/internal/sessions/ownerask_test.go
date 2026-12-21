package sessions

import "testing"

// A session asks the owner while the turn the answer is about is its last: whether the answer or the mirror of the
// turn's end comes first, and never past the next turn's start.
func TestAsksOwner(t *testing.T) {
	r, id := reportRows(t, "c1")
	ctx := t.Context()
	asks := func(id string) bool {
		t.Helper()
		se, err := r.svc.Store.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		sum, err := r.svc.Summary(ctx, se)
		if err != nil {
			t.Fatal(err)
		}
		return sum.AsksOwner
	}
	mirror := func(id string, m Mirror) {
		t.Helper()
		if err := r.svc.Store.ApplyMirror(ctx, id, m); err != nil {
			t.Fatal(err)
		}
	}
	turn := func(id string, start int64) {
		t.Helper()
		mirror(id, Mirror{LastSeq: start, Status: "working", TurnStarted: true})
	}
	end := func(id string, seq int64, interrupted bool) {
		t.Helper()
		mirror(id, Mirror{LastSeq: seq, TurnEnded: true, Interrupted: interrupted})
		mirror(id, Mirror{LastSeq: seq + 1, Status: "done"})
	}

	turn(id, 1)
	end(id, 5, false)
	if asks(id) {
		t.Error("asks before any answer")
	}
	r.svc.AsksOwner(ctx, id, 5)
	if !asks(id) {
		t.Error("does not ask after the answer")
	}

	turn(id, 10)
	if asks(id) {
		t.Error("asks while the next turn runs")
	}
	r.svc.AsksOwner(ctx, id, 15) // before its turn's end is mirrored
	if asks(id) {
		t.Error("asks before its turn ended")
	}
	end(id, 15, false)
	if !asks(id) {
		t.Error("an answer ahead of the mirror is lost")
	}

	turn(id, 20)
	end(id, 25, false)
	r.svc.AsksOwner(ctx, id, 15) // a late answer about an earlier turn
	if asks(id) {
		t.Error("asks on an earlier turn's answer")
	}

	turn(id, 30)
	end(id, 35, true)
	r.svc.AsksOwner(ctx, id, 35)
	if asks(id) {
		t.Error("asks after a turn the owner interrupted")
	}

	turn("c1", 1)
	end("c1", 5, false)
	r.svc.AsksOwner(ctx, "c1", 5)
	if asks("c1") {
		t.Error("a started session asks the owner")
	}
}
