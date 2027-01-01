package sessions

import (
	"errors"
	"slices"
	"testing"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/sandboxes"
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
		fork := buildFrom(t, r, spec, "opus")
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

// A build or revision made while the archive waits for its group's locks (a create_session holds one) goes along.
func TestGroup_grownMeanwhile(t *testing.T) {
	for name, setup := range map[string]func(t *testing.T, r *rig) (id string, newcomer func() Session){
		"revision": func(t *testing.T, r *rig) (string, func() Session) {
			spec, build := builtSpec(t, r)
			return build, func() Session { return revision(t, r, spec, "v1") }
		},
		"fork": func(t *testing.T, r *rig) (string, func() Session) {
			spec := ranSpec(t, r)
			return spec, func() Session { return buildFrom(t, r, spec, "opus") }
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			id, newcomer := setup(t, r)
			unlock := r.svc.Lock("children-" + id)
			done := make(chan error, 1)
			go func() { done <- r.svc.Archive(t.Context(), id) }()
			eventually(t, "the archive waits", func() bool {
				r.svc.mu.Lock()
				defer r.svc.mu.Unlock()
				return r.svc.locks["children-"+id].users == 2
			})
			late := newcomer()
			unlock()
			if err := waittest.Recv(t, "the archive", done); err != nil {
				t.Fatal(err)
			}
			if got := archived(t, r, id, late.ID); slices.Contains(got, false) {
				t.Errorf("archived %v", got)
			}
		})
	}
}

// Work to lose anywhere in the group refuses the whole group: the check sums it, the worktrees once (a fork's are its
// spec's); all stay stopped, none archived. With drop all go.
func TestGroup_lossRefusesAll(t *testing.T) {
	r := newRig(t)
	spec := ranSpec(t, r)
	fork := buildFrom(t, r, spec, "opus")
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

// On a stopped sandbox nothing can be checked: the unconfirmed archive refuses the whole group, none archived.
func TestGroup_stoppedSandboxRefusesAll(t *testing.T) {
	r := newRig(t)
	spec := ranSpec(t, r)
	fork := buildFrom(t, r, spec, "opus")
	r.sb.warmErr = sandboxes.ErrNotWarm
	var ae *apitypes.Error
	if err := r.svc.ArchiveUnlessLoss(t.Context(), fork.ID); !errors.As(err, &ae) ||
		ae.Code != apitypes.ErrorCodeWorkWouldBeLost || ae.ArchiveCheck == nil || ae.ArchiveCheck.Reachable {
		t.Errorf("unconfirmed archive: %v", err)
	}
	if got := archived(t, r, spec, fork.ID); slices.Contains(got, true) {
		t.Errorf("after the refusal: archived %v", got)
	}
}

// A group archived in part (a failure after the first member) is finished by archiving any of it again.
func TestGroup_retryArchivesTheRest(t *testing.T) {
	r := newRig(t)
	spec := ranSpec(t, r)
	fork := buildFrom(t, r, spec, "opus")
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
