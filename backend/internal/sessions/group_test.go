package sessions

import (
	"slices"
	"testing"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/flowdproto"
)

// removedOf drains updates and lists the ids announced as removed (session.removed).
func removedOf(updates <-chan apitypes.AppEvent) []string {
	var out []string
	for {
		select {
		case e := <-updates:
			if e.Kind == apitypes.AppEventKindSessionRemoved {
				out = append(out, e.SessionID)
			}
		default:
			return out
		}
	}
}

// archived reports whether each of ids is archived.
func archived(t *testing.T, r *rig, ids ...string) []bool {
	t.Helper()
	out := make([]bool, len(ids))
	for i, id := range ids {
		out[i] = row(t, r, id).ArchivedAt != nil
	}
	return out
}

// Archiving a built spec archives its build session too, with the sessions that one started, and each is announced
// removed.
func TestGroup_archiveSpec(t *testing.T) {
	r, lead := leadRig(t, "orchestrated-opencode")
	a, b := worker(t, r, "a", lead), worker(t, r, "b", lead)
	spec := *lead.SpecID
	updates, unsub, _ := r.hub.Subscribe("")
	defer unsub()
	if err := r.svc.ArchiveUnlessLoss(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	if got := archived(t, r, spec, lead.ID, a.ID, b.ID); slices.Contains(got, false) {
		t.Errorf("archived %v", got)
	}
	got := removedOf(updates)
	for _, id := range []string{spec, lead.ID, a.ID, b.ID} {
		if !slices.Contains(got, id) {
			t.Errorf("%s not announced removed: %v", id, got)
		}
	}
}

// A fork works in its spec session's directory: archiving either stops the fork first and removes its directory
// before the spec session's.
func TestGroup_forkFirst(t *testing.T) {
	for _, from := range []string{"spec", "fork"} {
		r := newRig(t)
		spec := ranSpec(t, r)
		fork := buildFrom(t, r, spec, "claude-opus-5-5")
		var stops []string
		r.svc.Sandboxes = &fakeSandboxesAPI{api: stopLog{API: r.sb.api, stops: &stops}}
		id := spec
		if from == "fork" {
			id = fork.ID
		}
		if err := r.svc.ArchiveUnlessLoss(t.Context(), id); err != nil {
			t.Fatalf("%s: %v", from, err)
		}
		if want := []string{fork.ID, spec, "-" + fork.ID, "-" + spec}; !slices.Equal(stops, want) {
			t.Errorf("%s: stops %v, want %v", from, stops, want)
		}
		if got := archived(t, r, spec, fork.ID); slices.Contains(got, false) {
			t.Errorf("%s: archived %v", from, got)
		}
	}
}

// Work to lose anywhere in the group refuses the whole group: the check sums it, the worktrees once (a fork's are its
// spec's); all stay stopped, none archived. With drop all go.
func TestGroup_lossRefusesAll(t *testing.T) {
	r := newRig(t)
	spec := ranSpec(t, r)
	fork := buildFrom(t, r, spec, "claude-opus-5-5")
	r.sb.api.SetArchiveLoss(spec, flowdproto.ArchiveLoss{Repos: []flowdproto.RepoLoss{{Repo: "trick77/toolkit",
		ChangedFiles: 2}}})
	check, err := r.svc.CheckArchive(t.Context(), fork.ID)
	if err != nil || len(check.Repos) != 1 || check.Repos[0].ChangedFiles != 2 {
		t.Errorf("check of the fork: %+v, %v", check, err)
	}
	failsWith(t, "dirty spec", r.svc.ArchiveUnlessLoss(t.Context(), fork.ID), apitypes.ErrorCodeWorkWouldBeLost)
	if got := archived(t, r, spec, fork.ID); slices.Contains(got, true) {
		t.Errorf("after the refusal: archived %v", got)
	}
	if err := r.svc.Archive(t.Context(), fork.ID); err != nil {
		t.Fatal(err)
	}
	if got := archived(t, r, spec, fork.ID); slices.Contains(got, false) {
		t.Errorf("with drop: archived %v", got)
	}
}

// A spec session not built is archived alone, as any session; so is a session of no group.
func TestGroup_alone(t *testing.T) {
	r := newRig(t)
	spec, other := approvedSpec(t, r, "p1"), approvedSpec(t, r, "p1")
	plain := newSession(t, r)
	if err := r.svc.ArchiveUnlessLoss(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	if got := archived(t, r, spec, other, plain); !slices.Equal(got, []bool{true, false, false}) {
		t.Errorf("archived %v", got)
	}
}

// A group archived in part (a failure after the first member) is finished by archiving any of it again.
func TestGroup_retryArchivesTheRest(t *testing.T) {
	r := newRig(t)
	spec := ranSpec(t, r)
	fork := buildFrom(t, r, spec, "claude-opus-5-5")
	archiveStarted(t, r, fork.ID) // the fork alone, as a failed group archive leaves it
	if got := archived(t, r, spec, fork.ID); !slices.Equal(got, []bool{false, true}) {
		t.Fatalf("archived %v", got)
	}
	if err := r.svc.Archive(t.Context(), fork.ID); err != nil {
		t.Fatal(err)
	}
	if row(t, r, spec).ArchivedAt == nil {
		t.Error("the spec is left")
	}
}
