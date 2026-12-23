package signals

import (
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/notify"
)

// A repository no project holds gets an unmatched target: no session for it, counted on Signals until the owner
// acknowledges it, with the owner told at once. A repository two projects hold belongs to the older one.
func TestIngest_unmatched(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newWorkerRig(t)
		r.push("k1", finding("dev/none", "CVE-1"))
		one := r.only("dev/none")
		if one.Status != StatusUnmatched || one.ProjectID != nil || one.FinishedAt == nil {
			t.Fatalf("target %+v", one)
		}
		if notes := r.sent(); len(notes) != 1 || notes[0].Kind != notify.KindTurnFailed ||
			notes[0].Body != "The signal run failed: no project holds dev/none" ||
			notes[0].URL != "/signals/"+one.ID {
			t.Fatalf("notes %+v", notes)
		}
		r.pass()
		if len(r.fs.starts) != 0 {
			t.Errorf("%d sessions started", len(r.fs.starts))
		}
		d := r.signal(t, one.ID)
		if !d.Signal.Attention || d.Signal.SessionID != "" || d.Signal.Status != apitypes.SignalTargetStatusUnmatched {
			t.Errorf("signal %+v", d.Signal)
		}
		if err := r.svc.Acknowledge(t.Context(), one.ID); err != nil {
			t.Fatal(err)
		}
		if d = r.signal(t, one.ID); d.Signal.Attention || d.Signal.AcknowledgedAt == nil {
			t.Errorf("after the acknowledge: %+v", d.Signal)
		}
		if err := r.svc.Acknowledge(t.Context(), "nope"); !errors.Is(err, ErrNotFound) {
			t.Errorf("acknowledge of none: %v, want ErrNotFound", err)
		}
	})
}

// A repository two projects hold belongs to the older one.
func TestIngest_oldestProject(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newWorkerRig(t)
		r.push("k1", finding("trick77/toolkit", "CVE-1"))
		one := r.only("trick77/toolkit")
		if one.ProjectID == nil || *one.ProjectID != "p1" || one.ProjectName != "project p1" {
			t.Errorf("target %+v, want the older p1", one)
		}
	})
}

// Findings of a push and the ones of a push before it land in one target while it waits for its session.
func TestIngest_joinsPending(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newWorkerRig(t)
		r.push("k1", finding("trick77/toolkit", "CVE-1"))
		r.push("k2", finding("trick77/toolkit", "CVE-2"))
		one := r.only("trick77/toolkit")
		if got := r.findings(one.ID); len(got) != 2 || got[0].VulnID != "CVE-1" || got[1].VulnID != "CVE-2" {
			t.Fatalf("findings %+v", got)
		}
		r.pass()
		if len(r.fs.starts) != 1 {
			t.Errorf("%d sessions started, want the one", len(r.fs.starts))
		}
	})
}

// Findings that come while a repository's target runs make one waiting follow-up, whatever comes in between: it
// starts when the running one ended, with all of them and the pushes they came with.
func TestIngest_followUpWhileRunning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newWorkerRig(t)
		r.push("k1", finding("trick77/toolkit", "CVE-1"))
		r.pass()
		running := r.only("trick77/toolkit")
		r.push("k2", finding("trick77/toolkit", "CVE-2"))
		r.push("k3", finding("Trick77/Toolkit", "CVE-3"))
		r.pass()
		if len(r.fs.starts) != 1 {
			t.Fatalf("%d sessions started while one runs, want 1", len(r.fs.starts))
		}
		all := r.targets("trick77/toolkit")
		if len(all) != 2 || all[0].ID != running.ID || all[1].Status != StatusPending {
			t.Fatalf("targets %+v", all)
		}
		follow := all[1]
		if got := r.findings(follow.ID); len(got) != 2 || got[0].VulnID != "CVE-2" || got[1].VulnID != "CVE-3" {
			t.Fatalf("findings of the follow-up %+v", got)
		}
		d := r.signal(t, follow.ID)
		if len(d.Deliveries) != 2 || d.Deliveries[0].ID != "k2" || d.Deliveries[1].ID != "k3" {
			t.Errorf("deliveries %+v, want k2 and k3, oldest first", d.Deliveries)
		}
		r.report(running, OutcomeNothing, "Nothing to do.")
		r.endQuiet(running, "done")
		r.pass()
		if len(r.fs.starts) != 2 || r.target(follow.ID).Status != StatusRunning {
			t.Errorf("%d starts, follow-up %+v", len(r.fs.starts), r.target(follow.ID))
		}
	})
}

// The same key again is taken as the push was and changes nothing.
func TestIngest_idempotent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newWorkerRig(t)
		r.push("k1", finding("trick77/toolkit", "CVE-1"))
		at := r.only("trick77/toolkit")
		r.push("k1", finding("trick77/toolkit", "CVE-2"))
		one := r.only("trick77/toolkit")
		if one.ID != at.ID || len(r.findings(one.ID)) != 1 {
			t.Fatalf("after the same key again: %+v, %d findings", one, len(r.findings(one.ID)))
		}
		d := r.signal(t, one.ID)
		if len(d.Deliveries) != 1 || d.Deliveries[0].ID != "k1" {
			t.Errorf("deliveries %+v", d.Deliveries)
		}
	})
}

// Pushes at the same moment take their targets one after the other: their findings fold into the one waiting
// target per repository, and no push fails.
func TestIngest_serialised(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newWorkerRig(t)
		var wg sync.WaitGroup
		var mu sync.Mutex
		var errs []error
		for _, key := range []string{"k1", "k2", "k3", "k4"} {
			wg.Go(func() {
				err := r.svc.Ingest(t.Context(), key, []byte(`{"schema":1}`),
					apitypes.RadarPush{Schema: 1, Findings: []apitypes.RadarFinding{finding("trick77/toolkit", "CVE-1")}})
				mu.Lock()
				defer mu.Unlock()
				errs = append(errs, err)
			})
		}
		wg.Wait()
		for _, err := range errs {
			if err != nil {
				t.Fatalf("push: %v", err)
			}
		}
		one := r.only("trick77/toolkit")
		if got := r.findings(one.ID); len(got) != 4 {
			t.Fatalf("%d findings, want 4", len(got))
		}
		r.pass()
		if len(r.fs.starts) != 1 {
			t.Errorf("%d sessions started, want 1", len(r.fs.starts))
		}
	})
}

// An explanation may come before its finding, a newer one replaces it and an older one arriving late does not. It goes
// 90 days after it came, but not while a finding still names its vulnerability.
func TestIngest_texts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newWorkerRig(t)
		written := time.Now()
		explain := func(key, vuln, plain string, at time.Time) {
			t.Helper()
			if err := r.svc.Ingest(t.Context(), key, []byte(`{"schema":1}`), apitypes.RadarPush{Schema: 1,
				Texts: []apitypes.RadarText{{VulnID: vuln, Plain: plain, WrittenAt: at}}}); err != nil {
				t.Fatal(err)
			}
		}
		explain("t1", "CVE-1", "first", written)
		explain("t2", "CVE-9", "of no finding", written)
		if n := len(r.published()); n != 0 {
			t.Errorf("%d signals published before there is one", n)
		}
		r.push("k1", finding("trick77/toolkit", "CVE-1"))
		one := r.only("trick77/toolkit")
		shows := func(want string) {
			t.Helper()
			if got := r.signal(t, one.ID).Texts; len(got) != 1 || got[0].VulnID != "CVE-1" || got[0].Plain != want {
				t.Errorf("texts %+v, want %q", got, want)
			}
		}
		shows("first")
		explain("t3", "CVE-1", "second", written.Add(time.Hour))
		shows("second")
		r.published()
		explain("t4", "CVE-1", "late", written.Add(time.Minute))
		shows("second")
		if n := len(r.published()); n != 0 {
			t.Errorf("%d signals published for a text that changed nothing", n)
		}
		r.advance(KeepFor + time.Hour)
		if _, err := r.st.Prune(t.Context(), time.Now(), KeepFor); err != nil {
			t.Fatal(err)
		}
		shows("second")
		var n int
		if err := r.st.DB.QueryRowContext(t.Context(), `SELECT count(*) FROM signal_texts`).Scan(&n); err != nil ||
			n != 1 {
			t.Errorf("%d texts kept, %v; want only the one a finding names", n, err)
		}
	})
}

// The last delivery's time follows every push.
func TestIngest_lastDelivery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newWorkerRig(t)
		st, err := r.st.Settings(t.Context())
		if err != nil || st.LastDeliveryAt != nil {
			t.Fatalf("settings %+v, %v; want no delivery yet", st, err)
		}
		r.advance(time.Second)
		r.push("k1", finding("trick77/toolkit", "CVE-1"))
		if st, err = r.st.Settings(t.Context()); err != nil || st.LastDeliveryAt == nil {
			t.Errorf("settings %+v, %v; want the delivery's time", st, err)
		}
	})
}
