package opencode

import (
	"context"
	"encoding/json"
	"log/slog"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/event"
)

// replier is what a request needs from the server: the three calls that answer or withdraw one.
type replier interface {
	ReplyPermission(ctx context.Context, sessionID, requestID, decision, message string) error
	ReplyForm(ctx context.Context, sessionID, formID string, answer map[string]any) error
	WithdrawForm(ctx context.Context, sessionID, formID string) error
}

// requestKind tells a permission prompt from a question form: the two settle through different calls and different
// resolution events.
type requestKind int

const (
	permissionRequest requestKind = iota
	questionRequest
)

// entry is one prompt the owner sees: the draft that shows it, and what answering it needs.
type entry struct {
	kind  requestKind
	id    string
	draft event.EventDraft
	// fields are a question's fields: the key the answer names them by, and whether they take several values.
	fields []questionField
}

// questionField is one field of a question form as the answer needs it.
type questionField struct {
	key         string
	multiSelect bool
}

// requests turns OpenCode's permission prompts and question forms into Flow requests, one at a time: the host shows
// one request and the owner answers it, so a second prompt waits here until the first is settled. No locking: only
// the run's goroutine uses it.
type requests struct {
	r   replier
	sid string
	cwd string
	// modes is the mode and cap in force, read at each request: a cap below full_access is what the owner sees.
	modes func() (mode, cap event.PermissionMode)
	// tool is the turn's memory of a tool call: its name and the input it was called with.
	tool func(id string) (name string, input json.RawMessage, ok bool)
	log  *slog.Logger

	// queue are the prompts waiting for the shown one to settle; shown is the one the owner sees (nil: none).
	queue []*entry
	shown *entry
	// settling: this code replied, and the server sends the answered frames of everything that reply settled before
	// any other frame of the session. Nothing waiting is shown until one of those other frames arrives, or a prompt
	// the answer covered would flash up only to expire.
	settling bool
	// replied are the ids this code answered itself: the server's reply frame for one of them is our own doing.
	replied map[string]bool
}

// frame maps one frame of the session to drafts: a request to show, or the resolution of the shown one and the next
// request. live says a turn is open; without one nothing may be shown, since the host would have no turn to hang the
// request on and the agent would wait for an answer nobody can give. ctx bounds the replies this code makes by
// itself, for a prompt nothing can show or a form of another kind.
func (q *requests) frame(ctx context.Context, e Envelope, live bool) []event.EventDraft {
	switch e.Type {
	case "permission.asked":
		return q.permissionAsked(ctx, e, live)
	case "form.created":
		return q.formCreated(ctx, e, live)
	case "permission.replied":
		return q.settled(e.Data, "requestID")
	case "form.replied":
		return q.settled(e.Data, "id")
	default:
		return nil
	}
}

// knows reports whether the id is a request this code shows or answered: a form.replied frame may carry no session,
// and only a form this code holds is this session's.
func (q *requests) knows(id string) bool {
	if id == "" {
		return false
	}
	if q.shown != nil && q.shown.id == id {
		return true
	}
	for _, req := range q.queue {
		if req.id == id {
			return true
		}
	}
	return q.replied[id]
}

// permissionAsked turns one permission prompt into a request. Its action says what the agent wants to do, its
// resources what it wants it on.
func (q *requests) permissionAsked(ctx context.Context, e Envelope, live bool) []event.EventDraft {
	var d struct {
		ID        string   `json:"id"`
		Action    string   `json:"action"`
		Resources []string `json:"resources"`
		Save      []string `json:"save"`
		Source    struct {
			ID string `json:"id"`
		} `json:"source"`
	}
	if json.Unmarshal(e.Data, &d) != nil || d.ID == "" {
		q.log.Debug("opencode permission frame without a prompt")
		return nil
	}
	resource := ""
	if len(d.Resources) > 0 {
		resource = d.Resources[0]
	}
	mode, cap := q.modes()
	if cap == "" || cap == event.PermissionModeFullAccess {
		// Nothing is capped below the most permissive mode, so there the frame says nothing.
		cap = ""
	}
	p := event.PermissionRequested{
		RequestID: d.ID, ToolID: d.Source.ID, Kind: kindFor(d.Action, d.Source.ID, q.tool), Mode: mode, ModeCap: cap,
		Cwd: q.cwd,
		// Only a rule the server offers can be remembered; without one the host remembers by tool and input.
		CanAlwaysAllow: len(d.Save) > 0,
	}
	switch p.Kind {
	case event.PermissionKindCommand:
		p.Command = resource
	case event.PermissionKindEdit, event.PermissionKindWrite, event.PermissionKindRead:
		p.Path = adapterkit.DisplayPath(resource, q.cwd)
	}
	p.Tool = d.Action
	if q.tool != nil && d.Source.ID != "" {
		if name, input, ok := q.tool(d.Source.ID); ok {
			p.Tool = name
			if len(input) > 0 {
				p.Input, _ = adapterkit.CapJSON(input, adapterkit.Cap)
			}
		}
	}
	return q.add(ctx, &entry{kind: permissionRequest, id: d.ID,
		draft: adapterkit.Draft(event.KindPermissionRequested, p)}, live)
}

// kindFor is the Flow kind of a permission's action: a shell command, a file edit, a write, a read or a fetch. The
// edit action covers OpenCode's write tool too, which the owner sees as a write.
func kindFor(action, toolID string, tool func(string) (string, json.RawMessage, bool)) event.PermissionKind {
	switch action {
	case "shell":
		return event.PermissionKindCommand
	case "edit":
		if tool != nil && toolID != "" {
			if name, _, ok := tool(toolID); ok && name == "write" {
				return event.PermissionKindWrite
			}
		}
		return event.PermissionKindEdit
	case "read":
		return event.PermissionKindRead
	case "webfetch", "websearch":
		return event.PermissionKindWeb
	default:
		return event.PermissionKindOther
	}
}

// formCreated turns a question form into a request. A form of another kind is nothing the owner is shown here, and
// leaving it open would wait for an answer that cannot come, so it is withdrawn.
func (q *requests) formCreated(ctx context.Context, e Envelope, live bool) []event.EventDraft {
	if id := formSession(e); id != "" && id != q.sid {
		// The form carries its session inside itself, not in the frame envelope: a form of another session must not
		// reach this one's owner.
		return nil
	}
	var d struct {
		Form struct {
			ID       string `json:"id"`
			Metadata struct {
				Kind string `json:"kind"`
				Tool struct {
					ID string `json:"id"`
				} `json:"tool"`
			} `json:"metadata"`
			Fields []struct {
				Key         string `json:"key"`
				Title       string `json:"title"`
				Description string `json:"description"`
				Type        string `json:"type"`
				Options     []struct {
					Value       string `json:"value"`
					Label       string `json:"label"`
					Description string `json:"description"`
				} `json:"options"`
			} `json:"fields"`
		} `json:"form"`
	}
	if json.Unmarshal(e.Data, &d) != nil || d.Form.ID == "" {
		q.log.Debug("opencode form frame without a form")
		return nil
	}
	if d.Form.Metadata.Kind != "question" {
		q.log.Warn("opencode form withdrawn", "kind", d.Form.Metadata.Kind)
		q.withdraw(ctx, d.Form.ID)
		return nil
	}
	req := &entry{kind: questionRequest, id: d.Form.ID}
	asked := event.QuestionAsked{RequestID: d.Form.ID, ToolID: d.Form.Metadata.Tool.ID}
	for _, f := range d.Form.Fields {
		question := event.Question{ID: f.Key, Text: f.Title}
		if f.Description != "" {
			// The description is what is asked; the title then heads it.
			question.Text, question.Header = f.Description, f.Title
		}
		// Only a string field was measured; an array field is the one that takes several values.
		question.MultiSelect = f.Type == "array"
		for _, o := range f.Options {
			question.Options = append(question.Options, event.QuestionOption{
				ID: o.Value, Label: o.Label, Description: o.Description})
		}
		asked.Questions = append(asked.Questions, question)
		req.fields = append(req.fields, questionField{key: f.Key, multiSelect: question.MultiSelect})
	}
	req.draft = adapterkit.Draft(event.KindQuestionAsked, asked)
	return q.add(ctx, req, live)
}

// add shows the request when nothing is shown and lets it wait otherwise; without a live turn it is answered at once,
// since nothing could show it. A request that arrives while a reply settles waits too: the server's answered frames
// come before it, and it takes the place of whatever they settled.
func (q *requests) add(ctx context.Context, req *entry, live bool) []event.EventDraft {
	if !live {
		q.log.Warn("opencode request outside a turn refused", "request", req.id)
		q.refuse(ctx, req)
		return nil
	}
	if q.shown != nil || q.settling {
		q.queue = append(q.queue, req)
		return nil
	}
	q.shown = req
	return []event.EventDraft{req.draft}
}

// permissionReply answers the owner's decision on a permission prompt. The request leaves here, so the server's own
// reply frame can tell it apart from one something else settled.
func (q *requests) permissionReply(ctx context.Context, p event.PermissionReply) []event.EventDraft {
	req := q.take(p.RequestID, permissionRequest)
	if req == nil {
		q.log.Warn("opencode permission.reply not shown", "request", p.RequestID)
		return nil
	}
	decision, message := "once", ""
	switch p.Decision {
	case event.ReplyDecisionAllowAlways:
		decision = "always"
	case event.ReplyDecisionDeny:
		// The owner's note is what tells the agent why, so it goes with the rejection.
		decision, message = "reject", p.Message
	}
	return q.answer(req, func() error {
		return q.r.ReplyPermission(ctx, q.sid, req.id, decision, message)
	})
}

// questionReply answers a question form: each field with the option the owner picked or the text they typed, a
// field that takes several values with the list. No answer at all is the host's refusal, and the form is withdrawn.
func (q *requests) questionReply(ctx context.Context, p event.QuestionReply) []event.EventDraft {
	req := q.take(p.RequestID, questionRequest)
	if req == nil {
		q.log.Warn("opencode question.reply not shown", "request", p.RequestID)
		return nil
	}
	if len(p.Answers) == 0 {
		return q.answer(req, func() error { return q.r.WithdrawForm(ctx, q.sid, req.id) })
	}
	multi := map[string]bool{}
	for _, f := range req.fields {
		multi[f.key] = f.multiSelect
	}
	answer := map[string]any{}
	for _, a := range p.Answers {
		switch {
		case multi[a.QuestionID]:
			values := append([]string{}, a.OptionIds...)
			if a.Text != "" {
				values = append(values, a.Text)
			}
			answer[a.QuestionID] = values
		case len(a.OptionIds) > 0:
			answer[a.QuestionID] = a.OptionIds[0]
		case a.Text != "":
			answer[a.QuestionID] = a.Text
		}
	}
	return q.answer(req, func() error { return q.r.ReplyForm(ctx, q.sid, req.id, answer) })
}

// settled handles the server's own reply frame: for a request this code answered it is the echo of that call, for
// one still waiting it means a rule or another request's "always" answered it first. A shown request is then closed
// as expired, which is the only resolution an adapter may write: the true one is the host's.
func (q *requests) settled(data json.RawMessage, key string) []event.EventDraft {
	var d map[string]json.RawMessage
	if json.Unmarshal(data, &d) != nil {
		return nil
	}
	var id string
	if raw, ok := d[key]; ok {
		_ = json.Unmarshal(raw, &id)
	}
	if id == "" {
		return nil
	}
	if q.replied[id] {
		delete(q.replied, id)
		return nil
	}
	if q.shown != nil && q.shown.id == id {
		req := q.shown
		q.shown = nil
		return q.next([]event.EventDraft{expired(req)})
	}
	// A request still waiting settled before it was shown; it leaves without a draft.
	for i, req := range q.queue {
		if req.id == id {
			q.queue = append(q.queue[:i], q.queue[i+1:]...)
			break
		}
	}
	return nil
}

// expired is the resolution of a request the owner may no longer answer.
func expired(req *entry) event.EventDraft {
	if req.kind == questionRequest {
		return adapterkit.Draft(event.KindQuestionResolved,
			event.QuestionResolved{RequestID: req.id, Outcome: event.QuestionOutcomeExpired})
	}
	return adapterkit.Draft(event.KindPermissionResolved,
		event.PermissionResolved{RequestID: req.id, Decision: event.PermissionDecisionExpired})
}

// answer makes the call that settles a request. A failed call is tried once more: the first may have arrived without
// an answer, and the server's own frame is what says so; a second failure says the agent is still waiting, and the
// owner hears it. A call that went through keeps the next prompt back until the server has said what the reply
// settled (settle); one that failed settles nothing, so the next request shows at once.
func (q *requests) answer(req *entry, call func() error) []event.EventDraft {
	err := call()
	if err != nil {
		err = call()
	}
	if err == nil {
		q.markReplied(req.id)
		q.settling = true
		return nil
	}
	q.log.Warn("opencode request not answered", "request", req.id, "err", err)
	notice := adapterkit.Draft(event.KindNotice, event.Notice{Code: "reply_failed", Level: event.NoticeLevelError,
		Params: map[string]string{"requestId": req.id}})
	return q.next([]event.EventDraft{notice})
}

// settle ends the state a reply leaves behind and shows what waited through it. The caller runs it for every frame of
// the session that is not one of the request frames: the answered frames of everything the reply settled come first,
// and only a frame after them says the reply's reach is over.
func (q *requests) settle() []event.EventDraft {
	if !q.settling {
		return nil
	}
	q.settling = false
	return q.next(nil)
}

// next shows the request at the head of the queue after the drafts that settle the one before.
func (q *requests) next(drafts []event.EventDraft) []event.EventDraft {
	q.shown = nil
	if len(q.queue) == 0 {
		return drafts
	}
	q.shown, q.queue = q.queue[0], q.queue[1:]
	return append(drafts, q.shown.draft)
}

// take removes the request with that id and kind from the shown slot or the queue; nil when it is not held. The kind
// keeps a reply for one request from settling another one that happens to share the id.
func (q *requests) take(id string, kind requestKind) *entry {
	if q.shown != nil && q.shown.id == id && q.shown.kind == kind {
		req := q.shown
		q.shown = nil
		return req
	}
	for i, req := range q.queue {
		if req.id == id && req.kind == kind {
			q.queue = append(q.queue[:i], q.queue[i+1:]...)
			return req
		}
	}
	return nil
}

// markReplied remembers an id this code answered, so the server's own reply frame for it settles nothing.
func (q *requests) markReplied(id string) {
	if q.replied == nil {
		q.replied = map[string]bool{}
	}
	q.replied[id] = true
}

// refuse answers a request nobody can see: a permission is rejected, a form withdrawn, so the agent goes on instead
// of waiting for good.
func (q *requests) refuse(ctx context.Context, req *entry) {
	q.markReplied(req.id)
	if req.kind == questionRequest {
		q.withdraw(ctx, req.id)
		return
	}
	// A frame arrives from the stream's reader, which has no caller's context; the client bounds every call.
	if err := q.r.ReplyPermission(ctx, q.sid, req.id, "reject", ""); err != nil {
		q.log.Warn("opencode permission not refused", "request", req.id, "err", err)
	}
}

// withdraw takes a form away unanswered.
func (q *requests) withdraw(ctx context.Context, id string) {
	if err := q.r.WithdrawForm(ctx, q.sid, id); err != nil {
		q.log.Warn("opencode form not withdrawn", "form", id, "err", err)
	}
}

// clear drops everything the turn held: the host expires the request it showed when its turn ends, so nothing is
// resolved here. A reply that still arrives then names a request this code no longer holds.
func (q *requests) clear() {
	q.queue, q.shown, q.replied = nil, nil, nil
	q.settling = false
}

// formSession is the session a form frame belongs to. A form keeps its session inside itself, not in data.sessionID,
// so the envelope's SessionID is empty for these frames.
func formSession(e Envelope) string {
	var d struct {
		Form struct {
			SessionID string `json:"sessionID"`
		} `json:"form"`
	}
	_ = json.Unmarshal(e.Data, &d)
	return d.Form.SessionID
}
