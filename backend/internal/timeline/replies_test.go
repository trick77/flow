package timeline

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
)

func (r *rig) do(t *testing.T, method, path, body string) (int, []byte) {
	t.Helper()
	req, _ := http.NewRequestWithContext(t.Context(), method, r.srv.URL+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

// A plan reply becomes the host's command, one per request (the command id is the request's), and forwards the mode.
// Replies the agent could not use are refused: an empty question reply, a rejection with a mode.
func TestReplies_questionAndPlan(t *testing.T) {
	r := newRig(t)
	base := "/s/" + r.id
	if code := r.post(t, base+"/questions/q9", `{}`); code != http.StatusBadRequest {
		t.Errorf("empty question reply: %d", code)
	}

	// A plan reply with no turn open and no plan left open is the host's to refuse: the turn waits on one first.
	r.fake.Script = planScript
	if code := r.post(t, base+"/messages", `{"clientId":"m1","text":"plan"}`); code != http.StatusAccepted {
		t.Fatalf("message: %d", code)
	}
	waittest.For(t, "the turn waiting on the plan", func() bool {
		return r.hostState(t).Status == event.SessionStatusPlan
	})
	if code := r.post(t, base+"/plans/pl1", `{"decision":"approved","mode":"auto"}`); code != http.StatusNoContent {
		t.Fatalf("plan approval: %d", code)
	}
	c := r.fake.last()
	var pr event.PlanReply
	_ = json.Unmarshal(c.Data, &pr)
	if c.Kind != event.CmdPlanReply || c.ID != "reply-pl1" || pr.Decision != event.PlanReplyDecisionApproved ||
		pr.Mode != event.PermissionModeAuto {
		t.Errorf("plan command %s %s %+v", c.Kind, c.ID, pr)
	}
	if code := r.post(t, base+"/plans/p9", `{"decision":"rejected","mode":"auto"}`); code != http.StatusBadRequest {
		t.Errorf("rejection with a mode: %d", code)
	}
}

// Send now and remove reach the host under the message's id; a message no longer queued is not_found.
func TestQueue_sendNowAndRemove(t *testing.T) {
	r := newRig(t)
	base := "/s/" + r.id + "/queue/"
	// The host takes both only for a message in its queue: m2 and m3 wait behind a turn that waits on its plan.
	r.fake.Script = planScript
	for _, body := range []string{`{"clientId":"m1","text":"plan"}`, `{"clientId":"m2","text":"two"}`,
		`{"clientId":"m3","text":"three"}`} {
		if code := r.post(t, "/s/"+r.id+"/messages", body); code != http.StatusAccepted {
			t.Fatalf("message %s: %d", body, code)
		}
	}
	if code, _ := r.do(t, "DELETE", base+"m3", ""); code != http.StatusNoContent {
		t.Errorf("remove: %d", code)
	}
	if c := r.fake.last(); c.Kind != event.CmdMessageRemove || c.ID != "remove-m3" {
		t.Errorf("remove sent %s %s", c.Kind, c.ID)
	}
	if code, _ := r.do(t, "POST", base+"m2/send-now", ""); code != http.StatusNoContent {
		t.Errorf("send now: %d", code)
	}
	if c := r.fake.last(); c.Kind != event.CmdMessageSendNow || c.ID != "send-now-m2" {
		t.Errorf("send now sent %s %s", c.Kind, c.ID)
	}
	if code, _ := r.do(t, "DELETE", base+"gone", ""); code != http.StatusNotFound {
		t.Errorf("remove of a message not queued: %d", code)
	}
}

// The log reads in pages by seq, forwards and backwards, and answers sandbox_unavailable while the sandbox is
// stopped, without starting it.
func TestReadSessionLog(t *testing.T) {
	r := newRig(t)
	if c := r.post(t, "/s/"+r.id+"/messages", `{"clientId":"m1","text":"go"}`); c != http.StatusAccepted {
		t.Fatal(c)
	}
	read := func(query string) apitypes.EventPage {
		t.Helper()
		code, body := r.do(t, "GET", "/s/"+r.id+"/log"+query, "")
		if code != http.StatusOK {
			t.Fatalf("log%s: %d %s", query, code, body)
		}
		var p apitypes.EventPage
		if err := json.Unmarshal(body, &p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	seqs := func(p apitypes.EventPage) []int64 {
		var out []int64
		for _, raw := range p.Events {
			var e event.Event
			_ = json.Unmarshal(raw, &e)
			out = append(out, e.Seq)
		}
		return out
	}
	waittest.For(t, "six events in the log", func() bool { return read("").LastSeq >= 6 })
	if got := seqs(read("?after=2&limit=3")); !slices.Equal(got, []int64{3, 4, 5}) {
		t.Errorf("forwards: %v", got)
	}
	if code, _ := r.do(t, "GET", "/s/"+r.id+"/log?after=1&before=3", ""); code != http.StatusBadRequest {
		t.Errorf("after and before: %d", code)
	}
	ensures := r.sb.set(true)
	if code, body := r.do(t, "GET", "/s/"+r.id+"/log", ""); code != http.StatusServiceUnavailable ||
		!strings.Contains(string(body), "sandbox_unavailable") {
		t.Errorf("stopped sandbox: %d %s", code, body)
	}
	if r.sb.count() != ensures {
		t.Error("the log read started the sandbox")
	}
}
