package schedules

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// addSpec stores the spec session the request reqID made.
func addSpec(t *testing.T, s SQL, reqID, projectID string) {
	t.Helper()
	if _, err := s.DB.ExecContext(t.Context(), `INSERT INTO sessions (id, project_id, name, provider, model, mode, branch,
		kind, client_id) VALUES (?, ?, ?, 'claude', 'm', 'plan', 'b', 'spec', ?)`, "spec-"+reqID, projectID, reqID,
		reqID); err != nil {
		t.Fatal(err)
	}
}

func exec(t *testing.T, s SQL, q string, args ...any) {
	t.Helper()
	if _, err := s.DB.ExecContext(t.Context(), q, args...); err != nil {
		t.Fatal(err)
	}
}

// One spec session per target and limit per run, over all its projects; the same request is a yes again, a
// reservation taken back frees its place, and a target that ended gets none.
func TestReserveSpec_limits(t *testing.T) {
	s := newStore(t)
	addSchedule(t, s, "sc1", "p1", "p2", "p3")
	run := claim(t, s, "sc1", t0)
	reserve := func(i int, req string, want error) {
		t.Helper()
		if err := s.ReserveSpec(t.Context(), run.Targets[i].ID, req, "title", 2); !errors.Is(err, want) {
			t.Errorf("target %d, %s: %v, want %v", i, req, err, want)
		}
	}
	reserve(0, "r0", nil)
	reserve(0, "r0", nil)
	reserve(0, "r0b", ErrSpecTaken)
	reserve(1, "r1", nil)
	reserve(2, "r2", ErrSpecLimit)
	if err := s.ReleaseSpec(t.Context(), run.Targets[1].ID, "r1"); err != nil {
		t.Fatal(err)
	}
	reserve(2, "r2", nil)
	if _, err := s.FailTarget(t.Context(), run.Targets[1].ID, "x", t0); err != nil {
		t.Fatal(err)
	}
	reserve(1, "r1", ErrSpecClosed)
}

// Of targets that ask at once for a run's last place, one gets it.
func TestReserveSpec_atOnce(t *testing.T) {
	s := newStore(t)
	addSchedule(t, s, "sc1", "p1", "p2", "p3")
	run := claim(t, s, "sc1", t0)
	errs := make([]error, len(run.Targets))
	var wg sync.WaitGroup
	for i, tg := range run.Targets {
		wg.Go(func() { errs[i] = s.ReserveSpec(t.Context(), tg.ID, "r-"+tg.ID, "title", 1) })
	}
	wg.Wait()
	got := 0
	for _, err := range errs {
		if err == nil {
			got++
		} else if !errors.Is(err, ErrSpecLimit) {
			t.Error(err)
		}
	}
	if got != 1 {
		t.Errorf("%d reservations, want 1", got)
	}
}

// A spec session the owner has not dealt with refuses the project's next one, of this schedule only; built, archived
// or deleted it does not, and later runs are told what became of it.
func TestReserveSpec_earlierSpec(t *testing.T) {
	for _, tc := range []struct {
		name, state string
		then        func(t *testing.T, s SQL)
		want        error
	}{
		{"open", SpecOpen, func(*testing.T, SQL) {}, ErrSpecOpen},
		{"archived", SpecDismissed, func(t *testing.T, s SQL) {
			exec(t, s, `UPDATE sessions SET archived_at = '2026-12-10T09:00:00.000Z' WHERE id = 'spec-r1'`)
		}, nil},
		{"done", SpecDismissed, func(t *testing.T, s SQL) {
			exec(t, s, `UPDATE sessions SET settled_at = '2026-12-10T09:00:00.000Z' WHERE id = 'spec-r1'`)
		}, nil},
		{"done, plan approved", SpecOpen, func(t *testing.T, s SQL) {
			exec(t, s, `UPDATE sessions SET settled_at = '2026-12-10T09:00:00.000Z',
				spec_approved_at = '2026-12-10T08:00:00.000Z' WHERE id = 'spec-r1'`)
		}, ErrSpecOpen},
		{"deleted", SpecDismissed, func(t *testing.T, s SQL) { exec(t, s, `DELETE FROM sessions WHERE id = 'spec-r1'`) }, nil},
		{"built", SpecBuilt, func(t *testing.T, s SQL) {
			exec(t, s, `INSERT INTO sessions (id, project_id, name, provider, model, mode, branch, spec_id)
				VALUES ('build', 'p1', 'build', 'claude', 'm', 'auto', 'b', 'spec-r1')`)
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStore(t)
			addSchedule(t, s, "sc1", "p1")
			addSchedule(t, s, "sc2", "p1")
			first := claim(t, s, "sc1", t0).Targets[0]
			if err := s.ReserveSpec(t.Context(), first.ID, "r1", "Port to 13", 2); err != nil {
				t.Fatal(err)
			}
			addSpec(t, s, "r1", "p1")
			if got := target(t, s, first.ID); got.SpecSessionID == nil || *got.SpecSessionID != "spec-r1" {
				t.Errorf("target's spec session %v", got.SpecSessionID)
			}
			if _, err := s.FailTarget(t.Context(), first.ID, "x", t0); err != nil {
				t.Fatal(err)
			}
			tc.then(t, s)
			next := claim(t, s, "sc1", t0.Add(24*time.Hour)).Targets[0]
			if err := s.ReserveSpec(t.Context(), next.ID, "r2", "Other", 2); !errors.Is(err, tc.want) {
				t.Errorf("next run: %v, want %v", err, tc.want)
			}
			other := claim(t, s, "sc2", t0).Targets[0]
			if err := s.ReserveSpec(t.Context(), other.ID, "r3", "Other", 2); err != nil {
				t.Errorf("other schedule: %v", err)
			}
			specs, err := s.Specs(t.Context(), "sc1", "p1", 10)
			if err != nil || len(specs) == 0 {
				t.Fatalf("specs %+v, %v", specs, err)
			}
			if got := specs[len(specs)-1]; got.Title != "Port to 13" || got.State != tc.state || !got.At.Equal(t0) {
				t.Errorf("told %+v, want state %s", got, tc.state)
			}
		})
	}
}

// A run's prompt asks for a spec session and names the earlier ones of its own project only.
func TestStart_tellsEarlierSpecs(t *testing.T) {
	r := newWorkerRig(t)
	r.svc.MaxSpecs = 2
	addSchedule(t, r.st, "sc1", "p1", "p2")
	r.pass()
	tg := r.of(r.runs("sc1")[0], "p1")
	if _, err := r.svc.ReserveSpec(t.Context(), tg.ID, "r1", "Port to 13"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"p1", "p2"} {
		r.endQuiet(r.of(r.runs("sc1")[0], p), "done")
	}
	r.pass()
	r.advance(24 * time.Hour)
	r.pass()
	if len(r.fs.starts) != 4 {
		t.Fatalf("%d sessions started, want 4", len(r.fs.starts))
	}
	const line = `- "Port to 13", 2026-12-10, dismissed`
	for i, in := range r.fs.starts {
		if !strings.HasPrefix(in.Prompt, "check the deps"+runSuffix+specSuffix) {
			t.Errorf("prompt %d: %q", i, in.Prompt)
		}
		if got, want := strings.Contains(in.Prompt, line), i >= 2 && in.ProjectID == "p1"; got != want {
			t.Errorf("prompt %d of %s names the spec session: %t, want %t", i, in.ProjectID, got, want)
		}
	}
}
