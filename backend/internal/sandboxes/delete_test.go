package sandboxes

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/layout"
	"github.com/trick77/flow/internal/sandbox"
)

const instance = InstanceName

// failingDelete is the fake runtime with a delete (or a state read) that fails.
type failingDelete struct {
	sandbox.Runtime
	deleteErr, stateErr error
}

func (f failingDelete) Delete(ctx context.Context, name string) error {
	if f.deleteErr != nil {
		return f.deleteErr
	}
	return f.Runtime.Delete(ctx, name)
}

func (f failingDelete) State(ctx context.Context, name string) (sandbox.State, error) {
	if f.stateErr != nil {
		return sandbox.State{}, f.stateErr
	}
	return f.Runtime.State(ctx, name)
}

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
	if in, ok := r.rt.Instance(instance); !ok || in.Status != sandbox.StatusRunning {
		t.Errorf("instance after a project's delete %+v", in)
	}
	if sb, err := r.m.Store.Get(ctx); err != nil || sb.State != StateWarm {
		t.Errorf("row %+v, %v", sb, err)
	}
	if _, err := r.m.Warm(ctx); err != nil {
		t.Errorf("Warm after a project's delete: %v", err)
	}
	refused := errors.New("project has sessions")
	if err := r.m.Delete(ctx, pid, func(context.Context) error { return refused }); !errors.Is(err, refused) {
		t.Errorf("Delete = %v, want the rows' error", err)
	}
	if d := r.m.Describe(ctx); d.State != apitypes.SandboxStateWarm {
		t.Errorf("after the rows failed: %+v", d)
	}
	if err := r.m.Delete(ctx, pid, nil); err != nil {
		t.Errorf("Delete without rows: %v", err)
	}
}

// A delete before any bring-up makes no sandbox row.
func TestDelete_neverBroughtUp(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	if err := r.m.Delete(ctx, pid, func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := r.m.Store.Get(ctx); !errors.Is(err, ErrNotFound) {
		t.Errorf("a row after the delete: %v", err)
	}
	if _, ok := r.rt.Instance(instance); ok {
		t.Error("instance made by the delete")
	}
}

// Delete and Rebuild answer sandbox_busy while a bring-up holds the lock, instead of waiting minutes for it.
func TestDeleteAndRebuild_busy(t *testing.T) {
	r := newRig(t)
	unlock := r.m.lock()
	defer unlock()
	done := make(chan [2]error)
	go func() { done <- [2]error{r.m.Delete(t.Context(), pid, nil), r.m.Rebuild(t.Context())} }()
	select {
	case errs := <-done:
		for _, err := range errs {
			if code(err) != apitypes.ErrorCodeSandboxBusy {
				t.Errorf("during a bring-up: %v", err)
			}
		}
	case <-time.After(time.Second):
		t.Fatal("waited for the bring-up's lock")
	}
}

func waitState(t *testing.T, r *rig, state apitypes.SandboxState) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for r.m.Describe(t.Context()).State != state {
		if time.Now().After(deadline) {
			t.Fatalf("state %s, want %s", r.m.Describe(t.Context()).State, state)
		}
		time.Sleep(5 * time.Millisecond)
	}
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
	// A sandbox never brought up: the rebuild is its first bring-up.
	r2 := newRig(t)
	if err := r2.m.Rebuild(t.Context()); err != nil {
		t.Fatal(err)
	}
	waitState(t, r2, apitypes.SandboxStateWarm)
}

func TestRebuild_failingDelete(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	r.m.Runtime = failingDelete{Runtime: r.m.Runtime, deleteErr: errors.New("incus said no")}
	if err := r.m.Rebuild(ctx); code(err) != apitypes.ErrorCodeSandboxUnavailable {
		t.Errorf("failing delete: %v", err)
	}
	if d := r.m.Describe(ctx); d.State != apitypes.SandboxStateFailed {
		t.Errorf("after a failed rebuild: %+v", d)
	}
	r.m.Runtime = failingDelete{Runtime: r.rt, stateErr: errors.New("incus away")}
	if err := r.m.Rebuild(ctx); code(err) != apitypes.ErrorCodeSandboxUnavailable {
		t.Errorf("unreadable state: %v", err)
	}
	_ = r.db.Close()
	if err := r.m.Rebuild(ctx); err == nil {
		t.Error("closed database: no error")
	}
}

// A setup asked for shows at once: the first row, a stopped sandbox. A bring-up running records its own state.
func TestMarkSetup(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	unlock := r.m.lock()
	r.m.markSetup()
	unlock()
	if _, err := r.m.Store.Get(ctx); !errors.Is(err, ErrNotFound) {
		t.Errorf("marked during a bring-up: %v", err)
	}
	r.m.markSetup()
	if d := r.m.Describe(ctx); d.State != apitypes.SandboxStateSetup {
		t.Errorf("first row: %+v", d)
	}
	if sb, _ := r.m.Store.Get(ctx); sb.Instance != InstanceName {
		t.Errorf("row %+v", sb)
	}
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	r.m.markSetup()
	if d := r.m.Describe(ctx); d.State != apitypes.SandboxStateWarm {
		t.Errorf("warm sandbox: %+v", d)
	}
	if err := r.m.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	r.m.markSetup()
	if d := r.m.Describe(ctx); d.State != apitypes.SandboxStateSetup {
		t.Errorf("stopped sandbox: %+v", d)
	}
	_ = r.db.Close()
	r.m.markSetup() // logged, nothing else
}

func TestAPI_RebuildSandbox(t *testing.T) {
	r := newRig(t)
	active := 1
	r.m.ActiveSessions = func(context.Context) (int, error) {
		if active < 0 {
			return 0, errors.New("down")
		}
		return active, nil
	}
	a := &API{Manager: r.m}
	do := func(id string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/", nil)
		req.SetPathValue("projectId", id)
		w := httptest.NewRecorder()
		a.RebuildSandbox(w, req)
		return w
	}
	if w := do("nope"); w.Code != 404 {
		t.Errorf("unknown project: %d", w.Code)
	}
	if w := do(pid); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "project_has_sessions") {
		t.Errorf("with a session in use: %d %s", w.Code, w.Body)
	}
	active = -1
	if w := do(pid); w.Code != 500 {
		t.Errorf("counting failed: %d", w.Code)
	}
	active = 0
	if w := do(pid); w.Code != http.StatusAccepted {
		t.Errorf("rebuild: %d %s", w.Code, w.Body)
	}
	waitState(t, r, apitypes.SandboxStateWarm)
	unlock := r.m.lock()
	if w := do(pid); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "sandbox_busy") {
		t.Errorf("during a bring-up: %d %s", w.Code, w.Body)
	}
	unlock()
}
