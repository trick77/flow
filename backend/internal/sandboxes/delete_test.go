package sandboxes

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/layout"
	"github.com/trick77/flow/internal/sandbox"
)

const instance = InstanceName

func code(err error) apitypes.ErrorCode {
	var e *apitypes.Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

// A project's delete runs its rows under the sandbox's lock and leaves the sandbox as it was: the other projects live
// in it. The rows' error comes back as is.
func TestDelete(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	r.m.LockWait = 20 * time.Millisecond
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	ran := false
	if err := r.m.Delete(ctx, pid, func(context.Context) error {
		if unlock, err := r.m.tryLock(); err == nil {
			unlock()
			t.Error("rows ran without the sandbox's lock")
		}
		ran = true
		return nil
	}); err != nil || !ran {
		t.Fatalf("Delete = %v, rows ran %v", err, ran)
	}
	r.m.cleaning.Wait()
	if in, ok := r.rt.Instance(instance); !ok || in.Status != sandbox.StatusRunning {
		t.Errorf("instance after a project's delete %+v", in)
	}
	refused := errors.New("project has sessions")
	if err := r.m.Delete(ctx, pid, func(context.Context) error { return refused }); !errors.Is(err, refused) {
		t.Errorf("Delete = %v, want the rows' error", err)
	}
}

// A deleted project's checkout errors are forgotten with it.
func TestDelete_forgetsCheckoutErrors(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	r.d.fake.SetRepoErr("trick77/toolkit", errors.New("repository not found"))
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if r.m.repoErr("r1") == "" {
		t.Fatal("the failed checkout left no error")
	}
	if err := r.m.Delete(ctx, pid, func(ctx context.Context) error { return r.ps.Delete(ctx, pid) }); err != nil {
		t.Fatal(err)
	}
	if e := r.m.repoErr("r1"); e != "" {
		t.Errorf("error kept after the delete: %s", e)
	}
}

// Delete and Rebuild answer sandbox_busy while a bring-up holds the lock, instead of waiting minutes for it.
func TestDeleteAndRebuild_busy(t *testing.T) {
	r := newRig(t)
	unlock := r.m.lock()
	defer unlock()
	done := make(chan [2]error)
	go func() { done <- [2]error{r.m.Delete(t.Context(), pid, r.deleteRows), r.m.Rebuild(t.Context())} }()
	select {
	case errs := <-done:
		for _, err := range errs {
			if code(err) != apitypes.ErrorCodeSandboxBusy {
				t.Errorf("during a bring-up: %v", err)
			}
		}
	case <-time.After(waittest.HangGuard):
		t.Fatal("waited for the bring-up's lock")
	}
}

func waitState(t *testing.T, r *rig, state apitypes.SandboxState) {
	t.Helper()
	waittest.For(t, "state "+string(state), func() bool { return r.m.Describe(t.Context()).State == state })
}

// Rebuild makes a new instance from the base image on the same address, delivers flowd to it again and clones the
// repositories afresh.
func TestRebuild(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	before, _ := r.m.Store.Get(ctx)
	// Something on the old instance's filesystem, which a new instance does not have.
	if err := r.rt.Push(ctx, instance, sandbox.File{Path: layout.Config + ".old", Content: []byte("x")}); err != nil {
		t.Fatal(err)
	}
	if err := r.m.Rebuild(ctx); err != nil {
		t.Fatal(err)
	}
	waitState(t, r, apitypes.SandboxStateWarm)
	in, ok := r.rt.Instance(instance)
	if !ok || in.Status != sandbox.StatusRunning {
		t.Fatalf("instance after the rebuild %+v", in)
	}
	if _, ok := in.Files[layout.Config+".old"]; ok {
		t.Error("the old instance's filesystem survived the rebuild")
	}
	after, _ := r.m.Store.Get(ctx)
	eps := r.d.endpoints
	if after.ID != before.ID || len(eps) != 2 || eps[0].Address != eps[1].Address || eps[0].Token != eps[1].Token {
		t.Errorf("row before %+v, after %+v, endpoints %+v", before, after, eps)
	}
}

func TestAPI_RebuildSandbox(t *testing.T) {
	r := newRig(t)
	a := &API{Manager: r.m}
	req := httptest.NewRequest("POST", "/", nil)
	w := httptest.NewRecorder()
	a.RebuildSandbox(w, req)
	if w.Code != http.StatusAccepted {
		t.Errorf("rebuild: %d %s", w.Code, w.Body)
	}
	waitState(t, r, apitypes.SandboxStateWarm)
}
