package sessions

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
)

func patch(t *testing.T, r *rig, id, body string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	req := httptest.NewRequest("PATCH", "/api/sessions/"+id, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.SetPathValue("sessionId", id)
	(&API{Service: r.svc}).UpdateSession(w, req)
	return w
}

func newSession(t *testing.T, r *rig) string {
	t.Helper()
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto","title":"t"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	return s.Summary.ID
}

// settingsOf is the session.settings events in the fake host's log.
func settingsOf(t *testing.T, r *rig, id string) []event.SessionSettings {
	t.Helper()
	var out []event.SessionSettings
	for _, e := range logOf(t, r, id) {
		if e.Kind == event.KindSessionSettings {
			var s event.SessionSettings
			_ = json.Unmarshal(e.Data, &s)
			out = append(out, s)
		}
	}
	return out
}

// PATCH changes the title in the row only, and a model, mode or effort change also reaches the agent as settings.set
// (logged as session.settings); a mode above the cap is refused, an archived session is a conflict.
func TestUpdateSession(t *testing.T) {
	r := newRig(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := r.svc.Start(ctx); err != nil { // the follower mirrors the settings into the row
		t.Fatal(err)
	}
	id := newSession(t, r)
	w := patch(t, r, id, `{"title":"  New title  "}`)
	if w.Code != http.StatusOK {
		t.Fatalf("title: %d %s", w.Code, w.Body)
	}
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	se, _ := r.svc.Store.Get(t.Context(), id)
	if s.Summary.Title != "New title" || se.TitleSource != "owner" || len(settingsOf(t, r, id)) != 0 {
		t.Errorf("title change: %+v, source %s, settings %v", s.Summary, se.TitleSource, settingsOf(t, r, id))
	}

	w = patch(t, r, id, `{"model":"sonnet","mode":"plan","effort":"max"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("model and mode: %d %s", w.Code, w.Body)
	}
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	if s.Summary.Model != "sonnet" || s.Summary.Mode != "plan" || s.Summary.Effort != "max" {
		t.Errorf("answer %+v", s.Summary)
	}
	if got := settingsOf(t, r, id); len(got) != 1 || got[0].Model != "sonnet" || got[0].Mode != "plan" {
		t.Errorf("session.settings %+v", got)
	}
	waitRow(t, r, id, func(se Session) bool {
		return se.Model == "sonnet" && se.Mode == "plan" && se.Effort == "max"
	})

	_ = r.svc.Store.ApplyMirror(t.Context(), id, Mirror{ModeCap: "plan"})
	if w := patch(t, r, id, `{"mode":"auto"}`); w.Code != http.StatusBadRequest ||
		!strings.Contains(w.Body.String(), "mode_above_cap") {
		t.Errorf("mode above the cap: %d %s", w.Code, w.Body)
	}
	if err := r.svc.Archive(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if w := patch(t, r, id, `{"title":"x"}`); w.Code != http.StatusConflict {
		t.Errorf("archived session: %d %s", w.Code, w.Body)
	}
}

// A spec session's model changes only to one that writes specs and whose reviewer can run, never to a composition;
// its mode never leaves plan (its cap).
func TestUpdate_specSession(t *testing.T) {
	r := newRig(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := r.svc.Start(ctx); err != nil {
		t.Fatal(err)
	}
	r.svc.Keys = keyList{{kind: apitypes.ApiKeyKindOpencodeProvider, provider: "deepseek"}}
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"opus","mode":"plan",
		"kind":"spec","title":"s"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	id := s.Summary.ID
	for _, model := range []string{"haiku", "orchestrated", "orchestrated-opencode", "m"} {
		if w := patch(t, r, id, `{"model":"`+model+`"}`); w.Code != http.StatusConflict {
			t.Errorf("model %s: %d %s", model, w.Code, w.Body)
		}
	}
	if w := patch(t, r, id, `{"mode":"auto"}`); w.Code != http.StatusBadRequest ||
		!strings.Contains(w.Body.String(), "mode_above_cap") {
		t.Errorf("mode auto: %d %s", w.Code, w.Body)
	}
	// Its approval changes nothing of that: the spec stays a spec, capped at plan.
	if err := r.svc.Store.ApplyMirror(t.Context(), id, Mirror{SpecApproved: &noteNow}); err != nil {
		t.Fatal(err)
	}
	if w := patch(t, r, id, `{"mode":"auto"}`); w.Code != http.StatusBadRequest ||
		!strings.Contains(w.Body.String(), "mode_above_cap") {
		t.Errorf("mode auto, approved: %d %s", w.Code, w.Body)
	}
	if se := row(t, r, id); se.Kind != "spec" || se.ModeCap != "plan" || se.Mode != "plan" {
		t.Errorf("approved spec session: kind %s, mode %s, cap %s", se.Kind, se.Mode, se.ModeCap)
	}
	if got := settingsOf(t, r, id); len(got) != 0 {
		t.Errorf("a refused change reached the agent: %+v", got)
	}
	r.svc.Keys = keyList{}
	if w := patch(t, r, id, `{"model":"sonnet"}`); !strings.Contains(w.Body.String(), "provider_unavailable") {
		t.Errorf("sonnet without a reviewer: %d %s", w.Code, w.Body)
	}
	r.svc.Keys = keyList{{kind: apitypes.ApiKeyKindOpencodeProvider, provider: "deepseek"}}
	if w := patch(t, r, id, `{"model":"sonnet"}`); w.Code != http.StatusOK {
		t.Fatalf("sonnet: %d %s", w.Code, w.Body)
	}
	waitRow(t, r, id, func(se Session) bool {
		return se.Model == "sonnet" && se.Mode == "plan" && se.ModeCap == "plan" && se.Kind == "spec"
	})
}

// The follower mirrors the log's settings into the row: a session.settings (the owner's change as applied, or the
// agent's correction) and an approved plan's mode.
func TestFollow_mirrorsSettingsAndPlanMode(t *testing.T) {
	r := newRig(t)
	r.sb.api.Script = func(string) []event.EventDraft {
		d, _ := json.Marshal(event.PlanProposed{RequestID: "pl1", Plan: "do it"})
		return []event.EventDraft{{Kind: event.KindPlanProposed, Data: d}}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := r.svc.Start(ctx); err != nil {
		t.Fatal(err)
	}
	id := newSession(t, r)
	c, _ := event.NewCommand("s1", id, event.CmdSettingsSet, event.SettingsSet{Model: "x-model", Mode: "plan"})
	if _, err := r.sb.api.Command(ctx, c); err != nil {
		t.Fatal(err)
	}
	waitRow(t, r, id, func(se Session) bool { return se.Model == "x-model" && se.Mode == "plan" })
	if _, err := r.svc.Command(ctx, id, "m1", event.CmdMessageSend, event.MessageSend{MessageID: "m1", Text: "plan",
		Origin: event.MessageOriginUser}); err != nil {
		t.Fatal(err)
	}
	waitRow(t, r, id, func(se Session) bool { return se.Status == "plan" })
	if _, err := r.svc.Command(ctx, id, "reply-pl1", event.CmdPlanReply, event.PlanReply{RequestID: "pl1",
		Decision: event.PlanReplyDecisionApproved, Mode: "auto"}); err != nil {
		t.Fatal(err)
	}
	waitRow(t, r, id, func(se Session) bool { return se.Mode == "auto" })
}

func waitRow(t *testing.T, r *rig, id string, ok func(Session) bool) {
	t.Helper()
	var se Session
	matched := false
	defer func() {
		if !matched {
			t.Logf("last row: %+v", se)
		}
	}()
	waittest.For(t, "row matches", func() bool {
		var err error
		se, err = r.svc.Store.Get(t.Context(), id)
		return err == nil && ok(se)
	})
	matched = true
}

// resumes counts the session.resumed events in the fake host's log.
func resumes(t *testing.T, r *rig, id string) int {
	t.Helper()
	n := 0
	for _, e := range logOf(t, r, id) {
		if e.Kind == event.KindSessionResumed {
			n++
		}
	}
	return n
}

// A settings change on a session whose host is down starts nothing: each is held (row and a pending row of its own),
// the next start's spec carries them in order, the host logs each under its id, and Flow drops them once the host
// took them.
func TestUpdate_heldWhileTheHostIsDown(t *testing.T) {
	r := newRig(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := r.svc.Start(ctx); err != nil {
		t.Fatal(err)
	}
	id := newSession(t, r)
	if err := r.sb.api.StopSession(t.Context(), id, false); err != nil {
		t.Fatal(err)
	}
	before := resumes(t, r, id)
	for _, body := range []string{`{"mode":"plan"}`, `{"model":"sonnet"}`, `{"mode":"auto"}`} {
		w := patch(t, r, id, body)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", body, w.Code, w.Body)
		}
	}
	if st, _ := r.sb.api.Session(t.Context(), id); st.Unit == "active" || resumes(t, r, id) != before ||
		len(settingsOf(t, r, id)) != 0 {
		t.Errorf("host %s, %d resumes, settings %v: a held change started it", st.Unit, resumes(t, r, id)-before,
			settingsOf(t, r, id))
	}
	se, _ := r.svc.Store.Get(t.Context(), id)
	held, err := r.svc.Store.PendingSettings(t.Context(), id)
	if err != nil || len(held) != 3 || held[0].Mode != "plan" || held[1].Model != "sonnet" ||
		held[1].Mode != "" || held[2].Mode != "auto" || se.Model != "sonnet" ||
		se.Mode != "auto" {
		t.Fatalf("held %+v (%v), row %s %s", held, err, se.Model, se.Mode)
	}

	if _, err := r.svc.Host(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	var cmds []string
	for _, e := range logOf(t, r, id) {
		if e.Kind == event.KindSessionSettings {
			cmds = append(cmds, e.Cmd)
		}
	}
	want := []string{held[0].CmdID, held[1].CmdID, held[2].CmdID}
	if !slices.Equal(cmds, want) {
		t.Errorf("start logged %v, want the held changes in order %v", cmds, want)
	}
	if rest, err := r.svc.Store.PendingSettings(t.Context(), id); err != nil || len(rest) != 0 {
		t.Errorf("still held after the start: %+v, %v", rest, err)
	}
	waitRow(t, r, id, func(se Session) bool { return se.Model == "sonnet" && se.Mode == "auto" })
}

// A setting put back while an earlier change still waits for the session's lock (its host starts), or is not in the row
// yet, is the last word: the host runs with it.
func TestUpdate_putBack(t *testing.T) {
	mode := func(t *testing.T, r *rig, id string) event.PermissionMode {
		t.Helper()
		sp, ok := r.sb.api.Spec(id)
		if !ok {
			t.Fatal("no host")
		}
		return sp.Mode
	}
	t.Run("lock held", func(t *testing.T) {
		r := newRig(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		if err := r.svc.Start(ctx); err != nil {
			t.Fatal(err)
		}
		id := newSession(t, r)
		unlock := r.svc.Lock(id)
		var wg sync.WaitGroup
		for i, body := range []string{`{"mode":"plan"}`, `{"mode":"auto"}`} {
			wg.Go(func() {
				if w := patch(t, r, id, body); w.Code != http.StatusOK {
					t.Errorf("%s: %d %s", body, w.Code, w.Body)
				}
			})
			waittest.For(t, body+" waits for the lock", func() bool {
				r.svc.mu.Lock()
				defer r.svc.mu.Unlock()
				return r.svc.locks[id].users == i+2
			})
		}
		unlock()
		wg.Wait()
		if m := mode(t, r, id); m != "auto" {
			t.Errorf("the host runs in %s", m)
		}
	})
	t.Run("row behind", func(t *testing.T) {
		r := newRig(t) // not started: nothing mirrors the log
		id := newSession(t, r)
		for _, m := range []string{"plan", "auto"} {
			if w := patch(t, r, id, `{"mode":"`+m+`"}`); w.Code != http.StatusOK {
				t.Fatalf("%s: %d %s", m, w.Code, w.Body)
			}
		}
		if m := mode(t, r, id); m != "auto" {
			t.Errorf("the host runs in %s", m)
		}
	})
}

// Settings the host logged before a change was held, mirrored only after it: the row keeps what the owner changed and
// takes the rest.
func TestMirror_settingsLoggedBeforeAHeldChange(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	id := newSession(t, r)
	if err := r.svc.Store.HoldSettings(ctx, PendingSettings{SessionID: id, CmdID: "set-1", Model: "sonnet"}); err != nil {
		t.Fatal(err)
	}
	se := row(t, r, id)
	if se.Model != "sonnet" || se.Mode != "auto" {
		t.Fatalf("row with the change held: %s %s", se.Model, se.Mode)
	}
	r.svc.mirror(ctx, scripted{API: r.sb.api, evs: []event.Event{ev(t, se.LastSeq+1, 0, event.KindSessionSettings,
		event.SessionSettings{Model: "m", Mode: event.PermissionModePlan})}}, se, map[string]bool{}, map[string]toolInfo{})
	if se := row(t, r, id); se.Model != "sonnet" || se.Mode != "plan" {
		t.Errorf("row %s %s, want sonnet plan", se.Model, se.Mode)
	}
}

// A Stop or a stale reply on a session whose host is down starts it held: the cut-off turn is closed, the queue is
// left as it is (resume reason command, not message) and the host started for it is stopped again.
func TestCommandIfRunning_startsTheHostHeld(t *testing.T) {
	r := newRig(t)
	id := newSession(t, r)
	if err := r.sb.api.StopSession(t.Context(), id, false); err != nil {
		t.Fatal(err)
	}
	if _, ran, err := r.svc.CommandIfRunning(t.Context(), id, "interrupt-1", event.CmdTurnInterrupt,
		event.TurnInterrupt{}); err != nil || !ran {
		t.Fatalf("interrupt: %v, ran %v", err, ran)
	}
	var reasons []event.ResumeReason
	for _, e := range logOf(t, r, id) {
		if e.Kind == event.KindSessionResumed {
			var p event.SessionResumed
			_ = json.Unmarshal(e.Data, &p)
			reasons = append(reasons, p.Reason)
		}
	}
	if len(reasons) != 1 || reasons[0] != event.ResumeReasonCommand {
		t.Errorf("host started with resume reasons %v, want one command (queue left as it is)", reasons)
	}
	if st, _ := r.sb.api.Session(t.Context(), id); st.Unit == "active" {
		t.Error("the host started for the interrupt keeps running")
	}
}

// POST .../seen clears unseen once the owner saw the last seq.
func TestMarkSessionSeen(t *testing.T) {
	r := newRig(t)
	id := newSession(t, r)
	if err := r.svc.Store.ApplyMirror(t.Context(), id, Mirror{LastSeq: 7, Unseen: true}); err != nil {
		t.Fatal(err)
	}
	seen := func(id, body string) int {
		w := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/api/sessions/"+id+"/seen", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.SetPathValue("sessionId", id)
		(&API{Service: r.svc}).MarkSessionSeen(w, req)
		return w.Code
	}
	if c := seen(id, `{"seq":5}`); c != http.StatusNoContent {
		t.Fatalf("seen: %d", c)
	}
	if se, _ := r.svc.Store.Get(t.Context(), id); !se.Unseen || se.SeenSeq != 5 {
		t.Errorf("seen short of the end: %+v", se)
	}
	if c := seen(id, `{"seq":7}`); c != http.StatusNoContent {
		t.Fatalf("seen: %d", c)
	}
	if se, _ := r.svc.Store.Get(t.Context(), id); se.Unseen || se.SeenSeq != 7 {
		t.Errorf("seen to the end: %+v", se)
	}
}

// A create repeated with the same message clientId, also at the same moment, makes one session and answers it to
// both; a create with another clientId makes another.
func TestCreate_idempotentByClientID(t *testing.T) {
	r := newRig(t)
	body := `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto",
		"message":{"clientId":"c-1","text":"Fix the flaky test"}}`
	ids := make([]string, 4)
	var wg sync.WaitGroup
	for i := range ids {
		wg.Go(func() {
			w := create(t, r, body)
			if w.Code != http.StatusCreated {
				t.Errorf("create %d: %d %s", i, w.Code, w.Body)
				return
			}
			var s apitypes.Session
			_ = json.Unmarshal(w.Body.Bytes(), &s)
			ids[i] = s.Summary.ID
		})
	}
	wg.Wait()
	for _, id := range ids[1:] {
		if id != ids[0] || id == "" {
			t.Fatalf("repeated creates answered %v", ids)
		}
	}
	list, _ := r.svc.Store.List(t.Context(), ListFilter{ProjectID: "p1"})
	if len(list) != 1 {
		t.Fatalf("%d sessions for one clientId", len(list))
	}
	// The message ran once.
	n := 0
	for _, e := range logOf(t, r, ids[0]) {
		if e.Kind == event.KindMessageUser {
			n++
		}
	}
	if n != 1 {
		t.Errorf("the first message ran %d times", n)
	}
	w := create(t, r, strings.Replace(body, "c-1", "c-2", 1))
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	if w.Code != http.StatusCreated || s.Summary.ID == ids[0] {
		t.Errorf("another clientId: %d, %s", w.Code, s.Summary.ID)
	}
}

// cutOffCreate stores the row a create leaves that was cut off before its first message (clientID) went out.
func cutOffCreate(t *testing.T, r *rig, id, clientID string, target *string) Session {
	t.Helper()
	se := Session{ID: id, ProjectID: "p1", Name: id, Title: id, Provider: "claude", Model: "m", Mode: "auto",
		ClientID: clientID, ScheduleTargetID: target, CreatePending: true}
	if err := r.svc.Store.Create(t.Context(), se, nil); err != nil {
		t.Fatal(err)
	}
	return se
}

// A failed create leaves the session if its first message was mirrored since the create read the row.
func TestUndoCreate_mirroredMeanwhile(t *testing.T) {
	r := newRig(t)
	stale := cutOffCreate(t, r, "half", "c-1", nil)
	if err := r.svc.Store.ApplyMirror(t.Context(), "half", Mirror{LastSeq: 1, Status: "working",
		TurnStarted: true}); err != nil {
		t.Fatal(err)
	}
	failed := errors.New("no answer")
	if _, err := r.svc.undoCreate(t.Context(), stale, failed, true); !errors.Is(err, failed) {
		t.Errorf("answered %v, want the create's error", err)
	}
	if se := row(t, r, "half"); se.Status != "working" {
		t.Errorf("status %s, want working", se.Status)
	}
}

// A create cut off before its first message went out is finished by its retry: the same session, the message sent
// once however often the create is repeated.
func TestCreate_retryFinishesHalfMadeCreate(t *testing.T) {
	r := newRig(t)
	cutOffCreate(t, r, "half", "c-1", nil)
	for i := range 2 {
		w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto",
			"message":{"clientId":"c-1","text":"Fix the flaky test"}}`)
		var s apitypes.Session
		_ = json.Unmarshal(w.Body.Bytes(), &s)
		if w.Code != http.StatusCreated || s.Summary.ID != "half" {
			t.Fatalf("retry %d: %d %s", i, w.Code, w.Body)
		}
		var ids []string
		for _, e := range logOf(t, r, "half") {
			if e.Kind == event.KindMessageUser {
				var m event.UserMessage
				_ = json.Unmarshal(e.Data, &m)
				ids = append(ids, m.MessageID)
			}
		}
		if !slices.Equal(ids, []string{"c-1"}) {
			t.Errorf("retry %d: messages %v, want c-1 once", i, ids)
		}
	}
	if row(t, r, "half").CreatePending {
		t.Error("the finished create is still pending")
	}
}

// A retry that fails leaves the session while its first message may be in the log unmirrored: the log is ahead of the
// row, or flowd cannot say. The next retry finishes it, the message sent once.
func TestCreate_failedRetryKeepsSentMessage(t *testing.T) {
	for name, broken := range map[string][]string{
		"log ahead":  {"Command"},
		"log unread": {"Command", "Session"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			spec, err := r.svc.Spec(t.Context(), cutOffCreate(t, r, "half", "c-1", nil))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := r.sb.api.EnsureSession(t.Context(), spec); err != nil {
				t.Fatal(err)
			}
			c, err := event.NewCommand("c-1", "half", event.CmdMessageSend, event.MessageSend{MessageID: "c-1",
				Text: "Fix the flaky test", Origin: event.MessageOriginUser})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := r.sb.api.Command(t.Context(), c); err != nil {
				t.Fatal(err)
			}
			const body = `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto",
				"message":{"clientId":"c-1","text":"Fix the flaky test"}}`
			breakAPI(r, nil, broken...)
			if w := create(t, r, body); w.Code != http.StatusServiceUnavailable {
				t.Errorf("failing retry: %d %s", w.Code, w.Body)
			}
			if _, err := r.svc.Store.Get(t.Context(), "half"); err != nil {
				t.Fatalf("the session after the failed retry: %v", err)
			}
			r.svc.Sandboxes = r.sb
			if w := create(t, r, body); w.Code != http.StatusCreated {
				t.Errorf("retry: %d %s", w.Code, w.Body)
			}
			n := 0
			for _, e := range logOf(t, r, "half") {
				if e.Kind == event.KindMessageUser {
					n++
				}
			}
			if n != 1 {
				t.Errorf("the message ran %d times, want once", n)
			}
		})
	}
}
