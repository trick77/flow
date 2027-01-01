package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/layout"
)

// replier is what a request needs from the server: the three calls that answer or withdraw one.
type replier interface {
	ReplyPermission(ctx context.Context, sessionID, requestID, decision, message string) error
	ReplyForm(ctx context.Context, sessionID, formID string, answer map[string]any) error
	WithdrawForm(ctx context.Context, sessionID, formID string) error
}

// requestKind tells a permission prompt, a question form and a proposed plan apart: they settle through different
// calls or different resolution events.
type requestKind int

const (
	permissionRequest requestKind = iota
	questionRequest
	// planRequest is a propose_plan prompt: a permission prompt to the server, a plan to the owner (planAsked).
	planRequest
)

// entry is one prompt the owner sees: the draft that shows it, and what answering it needs.
type entry struct {
	kind requestKind
	id   string
	// sid is the session the prompt came from: this one, or a subagent's (see the adapter's childCreated).
	sid   string
	draft event.EventDraft
	// secret: a request_secret prompt, which is never answered "always".
	secret bool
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
	// modes is the mode and cap in force, read at each request: a cap below auto is what the owner sees.
	modes func() (mode, cap event.PermissionMode)
	// tool is the turn's memory of a tool call: its name and the input it was called with.
	tool func(id string) (name string, input json.RawMessage, ok bool)
	log  *slog.Logger

	// leavePlan brings the server's session, still in plan, to the mode in force; it reports its own error.
	leavePlan func() error
	// answered are the plans answered in this run, by their ids (rememberPlan).
	answered map[string]planAnswer

	// queue are the prompts waiting for the shown one to settle; shown is the one the owner sees (nil: none).
	queue []*entry
	shown *entry
	// settling: this code replied, and the server sends the answered frames of everything that reply settled before
	// any other frame of the session. Nothing waiting is shown until one of those other frames arrives, or a prompt
	// the answer covered would flash up only to expire. A new request frame ends it too, since it comes after them
	// (add), and so do the pending lists read after a stream break (pendingRequests).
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
	return q.held(id) || q.replied[id]
}

// held reports whether a request with that id is shown or waiting already: a prompt that reaches this code twice — as
// its own frame and again from the server's list of pending ones — must not be shown twice.
func (q *requests) held(id string) bool {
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
	return false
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
		Metadata struct {
			Input json.RawMessage `json:"input"`
		} `json:"metadata"`
	}
	if json.Unmarshal(e.Data, &d) != nil || d.ID == "" {
		// The agent waits for an answer whatever the rest of the frame holds, so the id is read on its own and the
		// prompt refused by it: nothing of the frame is shown, and nothing but its type is logged.
		var head struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(e.Data, &head)
		q.refuseUnreadable(ctx, e, head.ID, e.SessionID, permissionRequest)
		return nil
	}
	if d.Action == planAction {
		return q.planAsked(ctx, e, d.ID, d.Metadata.Input, live)
	}
	// The turn's tool memory holds this session's own calls: a subagent's prompt names the action and carries no
	// input, so a tool id it shares with the parent turn must not resolve to the parent's tool.
	tool := q.tool
	if e.SessionID != q.sid {
		tool = nil
	}
	mode, cap := q.modes()
	if cap == "" || cap == event.PermissionModeAuto {
		// Nothing is capped below the most permissive mode, so there the frame says nothing.
		cap = ""
	}
	p := event.PermissionRequested{
		RequestID: d.ID, ToolID: d.Source.ID, Kind: kindFor(d.Action, d.Source.ID, tool), Mode: mode, ModeCap: cap,
		Cwd: q.cwd,
		// Only a rule the server offers can be remembered; without one the host remembers by tool and input.
		CanAlwaysAllow: len(d.Save) > 0,
	}
	switch p.Kind {
	case event.PermissionKindCommand:
		p.Command = resourcesText(d.Resources, q.cwd, false)
	case event.PermissionKindEdit, event.PermissionKindWrite, event.PermissionKindRead:
		p.Path = resourcesText(d.Resources, q.cwd, true)
	case event.PermissionKindWeb, event.PermissionKindOther:
		// Neither is a path, but what the prompt is about still has to reach the owner: it goes where they read it.
		p.Command = resourcesText(d.Resources, q.cwd, false)
	}
	p.Tool = d.Action
	if p.Kind == event.PermissionKindSecret {
		name, purpose, ok := secretInput(d.Metadata.Input)
		if !ok {
			q.refuseSecret(ctx, d.ID, e.SessionID)
			return nil
		}
		return q.add(ctx, secretAsked(e, p, name, purpose), live)
	}
	if tool != nil && d.Source.ID != "" {
		if name, input, ok := tool(d.Source.ID); ok {
			p.Tool = name
			if len(input) > 0 {
				p.Input, _ = adapterkit.CapJSON(input, adapterkit.Cap)
			}
		}
	}
	return q.add(ctx, &entry{kind: permissionRequest, id: d.ID, sid: e.SessionID,
		draft: adapterkit.Draft(event.KindPermissionRequested, p)}, live)
}

// secretAsked is the request for a request_secret prompt (see withSecretAsk). Measured on opencode 2.4.4, the frame is
// {id, sessionID, action: "flow_request_secret", resources: ["*"], save: ["*"], metadata: {input: {name, purpose}},
// source: {type: "tool", messageID, id}}; a subagent's call carries the child's session id, and its reply goes to that
// session like any child's prompt. The prompt stays open at least 20 minutes, time enough for the owner to type. The
// tool is the action, whatever the turn holds for the call, and the input is built from the frame's own
// metadata.input: the validated name and purpose the owner decides on, nothing else. Never "always", whatever save
// offers: a secret is granted by typing it, each time. A frame without a valid name and purpose never gets here:
// permissionAsked refuses it (refuseSecret).
func secretAsked(e Envelope, p event.PermissionRequested, name, purpose string) *entry {
	p.CanAlwaysAllow = false
	p.Input, _ = json.Marshal(struct {
		Name    string `json:"name"`
		Purpose string `json:"purpose"`
	}{name, purpose})
	return &entry{kind: permissionRequest, id: p.RequestID, sid: e.SessionID, secret: true,
		draft: adapterkit.Draft(event.KindPermissionRequested, p)}
}

// badSecretRequest is what the agent hears for a request_secret call refused by refuseSecret; the sidecar's
// BAD_SECRET_REQUEST says the same.
const badSecretRequest = "request_secret needs a name (lowercase letters, digits, `.`, `_`, `-`) and a purpose of " +
	"at most 1000 characters. Load the tool's schema and call it again with both."

// secretDeclined is what the agent hears when a request_secret prompt ends without a value: the tool never runs then.
// The sidecar's SECRET_DECLINED is the same text.
const secretDeclined = "The secret request was declined. Continue without it or stop; do not ask for it in chat." //nolint:gosec // a message, not a credential

// secretRejection is the message of a rejected request_secret prompt: the owner's note, if any, then secretDeclined.
// The sidecar's secretRejection builds the same.
func secretRejection(note string) string {
	if note == "" {
		return secretDeclined
	}
	return note + "\n\n" + secretDeclined
}

// maxSecretPurpose bounds a request_secret call's purpose, in characters: one sentence for the owner. The sidecar
// holds the same bound.
const maxSecretPurpose = 1000

// secretInput is a request_secret call's name and purpose; ok when the name is one the server can store a secret
// under (a layout.ValidName) and the purpose says what for (non-empty, at most maxSecretPurpose characters).
func secretInput(input json.RawMessage) (name, purpose string, ok bool) {
	var in struct {
		Name    any `json:"name"`
		Purpose any `json:"purpose"`
	}
	if json.Unmarshal(input, &in) != nil {
		return "", "", false
	}
	name, _ = in.Name.(string)
	purpose, _ = in.Purpose.(string)
	ok = layout.ValidName(name) && purpose != "" && utf8.RuneCountInString(purpose) <= maxSecretPurpose
	return name, purpose, ok
}

// refuseSecret rejects a request_secret prompt without a valid name or a purpose at once, on the session it came from
// (a child's included), with a note telling the agent how to call it: a model that calls the deferred tool before
// loading its schema sends {}, and the owner could not hand a value over for it. Nothing is shown.
func (q *requests) refuseSecret(ctx context.Context, id, sid string) {
	_ = q.reject(ctx, id, sid, badSecretRequest, "opencode secret request without a valid name or purpose refused")
}

// reject answers a permission prompt of the session sid that is not shown to the owner: message is what the agent
// hears, why what the log says. One already held or answered is left alone. An error says the prompt still waits.
func (q *requests) reject(ctx context.Context, id, sid, message, why string) error {
	if q.held(id) || q.replied[id] {
		return nil
	}
	q.log.Warn(why, "request", id)
	err := q.replyTwice(ctx, id, sid, "reject", message)
	if err != nil {
		q.log.Warn("opencode permission not refused", "request", id, logging.Err(err))
	}
	return err
}

// replyTwice answers a permission prompt the owner is not waiting on, with a second try as answer makes one. Only a
// reply that arrived marks the id, so a prompt that still waits can be answered when it comes again.
func (q *requests) replyTwice(ctx context.Context, id, sid, decision, message string) error {
	err := q.r.ReplyPermission(ctx, sid, id, decision, message)
	if err != nil && !gone(err) {
		err = q.r.ReplyPermission(ctx, sid, id, decision, message)
	}
	if err != nil && !gone(err) {
		return err
	}
	q.markReplied(id)
	return nil
}

// What the agent hears for a propose_plan prompt that does not end in an approval.
const (
	emptyPlan       = "Give the whole plan in `plan`."
	planNotPlanMode = "Not in plan mode: nothing to approve."
	planExpired     = "The plan request expired: propose the plan again."
	planModeFailed  = "The mode change failed: propose the plan again."
	planStays       = "The owner approved the plan. This session stays in plan mode: do not implement it, end your turn."
	planNotShown    = "Flow could not show the plan to the owner. End your turn and say so."
	planSubagent    = "Only the session itself proposes a plan, not a subagent: hand your result back."
	planNoTurn      = "No turn is open for a plan request. End your turn."
	planLeft        = "The plan is approved and the session has left plan mode: implement it."
)

// planAnswer is how a plan was answered: what the server was told, or could not be.
type planAnswer struct{ decision, message string }

// planAsked turns a propose_plan prompt (see withPlanRule) into a plan for the owner. The frame is shaped like a
// request_secret prompt's (secretAsked), the plan in metadata.input.plan. The event names no tool: the call arrives
// inside OpenCode's execute tool, whose row is not the plan's. A prompt without a plan or from a subagent (which
// inherits the session's rules at its creation, but runs its own agent) is rejected at once, and one answered before
// gets that answer again. One in a session whose mode is not plan says the server still runs the plan agent: the host
// died between the logged approval and the mode change. The change is made up for (leavePlan), and the agent told.
func (q *requests) planAsked(ctx context.Context, e Envelope, id string, input json.RawMessage,
	live bool) []event.EventDraft {
	if q.held(id) || q.replied[id] {
		return nil
	}
	if e.SessionID != q.sid {
		_ = q.reject(ctx, id, e.SessionID, planSubagent, "opencode plan of a subagent refused")
		return nil
	}
	if handled, _ := q.resendPlan(ctx, id); handled {
		return nil
	}
	if mode, _ := q.modes(); live && mode != event.PermissionModePlan {
		message := planLeft
		if q.leavePlan() != nil {
			message = planNotPlanMode
		}
		_ = q.reject(ctx, id, e.SessionID, message, "opencode plan outside plan mode refused")
		return nil
	}
	plan := planInput(input)
	if plan == "" {
		_ = q.reject(ctx, id, e.SessionID, emptyPlan, "opencode plan request without a plan refused")
		return nil
	}
	return q.add(ctx, &entry{kind: planRequest, id: id, sid: e.SessionID,
		draft: adapterkit.Draft(event.KindPlanProposed, event.PlanProposed{RequestID: id, Plan: plan})}, live)
}

// planInput is a propose_plan call's plan, "" for none.
func planInput(input json.RawMessage) string {
	var in struct {
		Plan any `json:"plan"`
	}
	if json.Unmarshal(input, &in) != nil {
		return ""
	}
	plan, _ := in.Plan.(string)
	if strings.TrimSpace(plan) == "" {
		return ""
	}
	return plan
}

// pendingPlan answers a pending prompt of the session sid that is a propose_plan prompt not to be shown: one answered
// before, whose answer did not arrive, gets it again. expire: the caller knows that an earlier host may have shown the
// plan. The host that died with it kept it open for the owner, and closes it when this life's turn starts (expired, or
// answered when the owner's answer started the turn), and an id already resolved cannot be shown again; it is
// rejected, and the agent proposes the plan anew: after an approval into a session that has left plan mode, where
// planAsked tells it to implement. handled when the prompt was one; err when it still waits for the answer.
func (q *requests) pendingPlan(ctx context.Context, sid string, data json.RawMessage, expire bool) (handled bool, err error) {
	var d struct {
		ID     string `json:"id"`
		Action string `json:"action"`
	}
	_ = json.Unmarshal(data, &d) // a frame that does not parse names no plan
	if d.ID == "" || d.Action != planAction {
		return false, nil
	}
	if handled, err := q.resendPlan(ctx, d.ID); handled {
		return true, err
	}
	if !expire {
		return false, nil
	}
	return true, q.reject(ctx, d.ID, sid, planExpired, "opencode plan request of an earlier host refused")
}

// pendingForm answers a pending form of the session sid that is a question form not to be shown (expire: the caller
// knows that this life posted nothing, so an earlier host may have shown it): a question a stop left open outlives
// the host, and its owner's answer may have started the turn this life runs already; an id already answered cannot be
// shown again. The form is taken away unseen (refuse's way), and the agent hears the answer from the turn the host
// starts for it (question_reply). handled when the form was one; err when it still waits for one.
func (q *requests) pendingForm(ctx context.Context, sid string, data json.RawMessage, expire bool) (bool, error) {
	var d struct {
		ID       string `json:"id"`
		Metadata struct {
			Kind string `json:"kind"`
		} `json:"metadata"`
	}
	_ = json.Unmarshal(data, &d) // a frame that does not parse names no question
	if d.ID == "" || d.Metadata.Kind != "question" || !expire {
		return false, nil
	}
	if q.held(d.ID) {
		return false, nil // this life shows it already: form.created adds no second card
	}
	if q.replied[d.ID] {
		return true, nil // settled here already: nothing to take away
	}
	q.log.Warn("opencode question form of an earlier host refused", "request", d.ID)
	return true, q.withdrawSettled(ctx, sid, d.ID)
}

// rememberPlan keeps how the plan with that id was answered, for the run's life: the log has it resolved, so it is
// never proposed again.
func (q *requests) rememberPlan(id, decision, message string) {
	if q.answered == nil {
		q.answered = map[string]planAnswer{}
	}
	q.answered[id] = planAnswer{decision, message}
}

// resendPlan gives a plan that comes again the answer it had; handled is false for one that had none.
func (q *requests) resendPlan(ctx context.Context, id string) (handled bool, err error) {
	a, ok := q.answered[id]
	if !ok {
		return false, nil
	}
	if q.replied[id] {
		return true, nil
	}
	if err := q.replyTwice(ctx, id, q.sid, a.decision, a.message); err != nil {
		q.log.Warn("opencode plan not answered again", "request", id, logging.Err(err))
		return true, err
	}
	return true, nil
}

// planRejection is the message of a rejected plan: the owner's, or the host's own refusal (adapterkit.Refusal) of a plan
// the owner never saw, told apart by its command's id.
func planRejection(c event.Command, p event.PlanReply) string {
	if own, err := adapterkit.Refusal(c.Session, event.KindPlanProposed, p.RequestID); err == nil && c.ID == own.ID {
		return planNotShown
	}
	return adapterkit.PlanRejection(p.Feedback)
}

// takePlan removes the plan with that id, nil when it is not held: the caller settles it with answerPrompt.
func (q *requests) takePlan(id string) *entry {
	req := q.take(id, planRequest)
	if req == nil {
		q.log.Warn("opencode plan.reply not shown", "request", id)
	}
	return req
}

// kindFor is the Flow kind of a permission's action: a shell command, a file edit, a write, a read, a fetch or a
// secret. The edit action covers OpenCode's write tool too, which the owner sees as a write.
func kindFor(action, toolID string, tool func(string) (string, json.RawMessage, bool)) event.PermissionKind {
	switch action {
	case secretAction:
		return event.PermissionKindSecret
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

// resourcesText is everything one prompt covers: every resource, a path as the owner's view has it, one ", " between
// them, shortened to what a draft field may carry. The owner decides on all of it, so none of it may be left out.
func resourcesText(resources []string, cwd string, display bool) string {
	parts := make([]string, 0, len(resources))
	for _, r := range resources {
		if display {
			r = adapterkit.DisplayPath(r, cwd)
		}
		parts = append(parts, r)
	}
	text, _ := adapterkit.CutHeadTail(strings.Join(parts, ", "), adapterkit.Cap)
	return text
}

// formCreated turns a question form into a request. A form of another kind is nothing the owner is shown here, and
// leaving it open would wait for an answer that cannot come, so it is withdrawn. Forms of other sessions never get
// here: the adapter drops them (requestFrame).
func (q *requests) formCreated(ctx context.Context, e Envelope, live bool) []event.EventDraft {
	var d struct {
		Form struct {
			ID        string `json:"id"`
			SessionID string `json:"sessionID"`
			Metadata  struct {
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
		// A form the agent waits on too: its id and session are read on their own and it is withdrawn by them rather
		// than left open for good.
		var head struct {
			Form struct {
				ID        string `json:"id"`
				SessionID string `json:"sessionID"`
			} `json:"form"`
		}
		_ = json.Unmarshal(e.Data, &head)
		sid := head.Form.SessionID
		if sid == "" {
			sid = q.sid
		}
		q.refuseUnreadable(ctx, e, head.Form.ID, sid, questionRequest)
		return nil
	}
	// The form names its session itself; a frame without one is this session's.
	sid := d.Form.SessionID
	if sid == "" {
		sid = q.sid
	}
	if d.Form.Metadata.Kind != "question" {
		q.log.Warn("opencode form withdrawn", "kind", d.Form.Metadata.Kind)
		_ = q.withdraw(ctx, sid, d.Form.ID)
		return nil
	}
	if q.held(d.Form.ID) || q.replied[d.Form.ID] {
		// Shown already or settled here: the same form arriving again adds no card (as a plan's call).
		return nil
	}
	req := &entry{kind: questionRequest, id: d.Form.ID, sid: sid}
	// Both lists start empty: the contract requires arrays, and the UI maps over them, so a form without fields or a
	// field without options must not encode null.
	asked := event.QuestionAsked{RequestID: d.Form.ID, ToolID: d.Form.Metadata.Tool.ID,
		Questions: []event.Question{}}
	for _, f := range d.Form.Fields {
		question := event.Question{ID: f.Key, Text: f.Title, Options: []event.QuestionOption{}}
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
// since nothing could show it. A request that arrives while a reply settles ends that state and is shown like one that
// arrives with nothing waiting: the server sends the answered frames of everything a reply settled before a new
// prompt, so none of them can still be waiting, and a prompt the tool now waits on must not stay unseen until the
// next frame of the session happens to come.
func (q *requests) add(ctx context.Context, req *entry, live bool) []event.EventDraft {
	if q.held(req.id) {
		// The prompt is shown or waiting already; the same request arriving again adds nothing, and the agent waits
		// on the one the owner sees.
		return nil
	}
	if !live {
		q.log.Warn("opencode request outside a turn refused", "request", req.id)
		q.refuse(ctx, req)
		return nil
	}
	q.queue = append(q.queue, req)
	if q.shown != nil {
		return nil
	}
	q.settling = false
	return q.next(nil)
}

// permissionReply answers the owner's decision on a permission prompt. The request leaves here, so the server's own
// reply frame can tell it apart from one something else settled.
func (q *requests) permissionReply(ctx context.Context, p event.PermissionReply) []event.EventDraft {
	req := q.take(p.RequestID, permissionRequest)
	if req == nil {
		q.log.Warn("opencode permission.reply not shown", "request", p.RequestID)
		return nil
	}
	decision, message := "reject", ""
	switch p.Decision {
	case event.ReplyDecisionAllowOnce:
		decision = "once"
	case event.ReplyDecisionAllowAlways:
		decision = "always"
		if req.secret {
			// No rule is saved for a secret: the next call asks again.
			decision = "once"
		}
	case event.ReplyDecisionDeny:
		// The owner's note is what tells the agent why, so it goes with the rejection.
		message = p.Message
	default:
		// Only an explicit allow may approve: a decision this code does not know rejects, so a broken or newer
		// host cannot grant anything the owner did not ask for.
		q.log.Warn("opencode permission.reply unknown decision", "decision", string(p.Decision))
		if req.secret {
			// The same rejection as the sidecar builds for a secret: the note, then the guidance.
			message = p.Message
		}
	}
	if decision == "reject" && req.secret {
		message = secretRejection(message)
	}
	return q.answerPrompt(ctx, req, decision, message)
}

// answerPrompt settles a prompt already taken, with the decision and the message the agent reads.
func (q *requests) answerPrompt(ctx context.Context, req *entry, decision, message string) []event.EventDraft {
	return q.answer(req, func() error {
		return q.r.ReplyPermission(ctx, req.sid, req.id, decision, message)
	})
}

// questionReply answers a question form: each field with the option the owner picked or the text they typed, and a
// field that takes several values with the list. An option the owner added to goes with the addition in the one value
// a single field takes, so the agent gets both. The text typed in the composer instead of the options answers every
// field left empty. The owner's decline withdraws the form, whatever answers or text the command carries: the host
// logs it as declined, so the agent must not hear an answer. A form left with nothing to answer is withdrawn too.
// Withdrawing ends the run (the question tool ends interrupted): on OpenCode a decline ends the turn, by the owner's
// decision.
func (q *requests) questionReply(ctx context.Context, p event.QuestionReply) []event.EventDraft {
	req := q.take(p.RequestID, questionRequest)
	if req == nil {
		q.log.Warn("opencode question.reply not shown", "request", p.RequestID)
		return nil
	}
	if p.Declined {
		return q.answer(req, func() error { return q.r.WithdrawForm(ctx, req.sid, req.id) })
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
			if len(values) > 0 {
				answer[a.QuestionID] = values
			}
		case len(a.OptionIds) > 0:
			value := a.OptionIds[0]
			if a.Text != "" {
				// The addition belongs to the option: the field takes one value, and the agent must see both.
				value += ": " + a.Text
			}
			answer[a.QuestionID] = value
		case a.Text != "":
			answer[a.QuestionID] = a.Text
		}
	}
	if p.Text != "" {
		// The composer text is a whole answer to the form, not a note on it: every field the owner did not fill
		// with an option or its own text takes it.
		for _, f := range req.fields {
			if _, ok := answer[f.key]; !ok {
				answer[f.key] = p.Text
			}
		}
	}
	if len(answer) == 0 {
		return q.answer(req, func() error { return q.r.WithdrawForm(ctx, req.sid, req.id) })
	}
	return q.answer(req, func() error { return q.r.ReplyForm(ctx, req.sid, req.id, answer) })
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

// reconcile drops what the session sid no longer waits on: pending are the ids of all its requests the server still
// holds, read after a stream break, which may have taken the reply frame of any other (settled). A waiting one leaves
// without a draft, a shown one is closed as expired and the next takes its place. The waiting ones go first, or a
// stale one would be shown in the shown one's place. While a reply settles nothing is shown, so nothing is promoted
// here either (settle).
func (q *requests) reconcile(sid string, pending map[string]bool) []event.EventDraft {
	stale := func(req *entry) bool { return req.sid == sid && !pending[req.id] }
	q.queue = slices.DeleteFunc(q.queue, stale)
	if q.shown == nil || !stale(q.shown) {
		return nil
	}
	return q.next([]event.EventDraft{expired(q.shown)})
}

// sessions are the sessions with a request held here, each once: the shown one's last, so that a reconcile in this
// order has dropped every stale waiting request before it shows the next.
func (q *requests) sessions() []string {
	var ids []string
	for _, req := range q.queue {
		if (q.shown == nil || req.sid != q.shown.sid) && !slices.Contains(ids, req.sid) {
			ids = append(ids, req.sid)
		}
	}
	if q.shown != nil {
		ids = append(ids, q.shown.sid)
	}
	return ids
}

// expired is the resolution of a request the owner may no longer answer.
func expired(req *entry) event.EventDraft {
	switch req.kind {
	case questionRequest:
		return adapterkit.Draft(event.KindQuestionResolved,
			event.QuestionResolved{RequestID: req.id, Outcome: event.QuestionOutcomeExpired})
	case planRequest:
		return adapterkit.Draft(event.KindPlanResolved,
			event.PlanResolved{RequestID: req.id, Decision: event.PlanDecisionExpired})
	default:
		return adapterkit.Draft(event.KindPermissionResolved,
			event.PermissionResolved{RequestID: req.id, Decision: event.PermissionDecisionExpired})
	}
}

// answer makes the call that settles a request. A failed call is tried once more: the first may have arrived without
// an answer, and the server's own frame is what says so; a second failure says the agent is still waiting, and the
// owner hears it. A second answer that the request is gone counts as delivered: the first attempt reached the server
// and only its answer was lost, so the owner's decision did arrive. A call that went through keeps the next prompt
// back until the server has said what the reply settled (settle); one that failed settles nothing, so the next
// request shows at once.
func (q *requests) answer(req *entry, call func() error) []event.EventDraft {
	err := call()
	if err != nil {
		err = call()
		if err != nil && gone(err) {
			// Never a failure notice for this: the agent is not waiting for an answer it already has.
			err = nil
		}
	}
	if err == nil {
		q.markReplied(req.id)
		q.settling = true
		return nil
	}
	q.log.Warn("opencode request not answered", "request", req.id, logging.Err(err))
	notice := adapterkit.Draft(event.KindNotice, event.Notice{Code: "reply_failed", Level: event.NoticeLevelError,
		Params: map[string]string{"requestId": req.id}})
	return q.next([]event.EventDraft{notice})
}

// gone reports whether the server answered that the request is no longer there: 404 without it, 409 with it already
// settled.
func gone(err error) bool {
	var e *APIError
	return errors.As(err, &e) &&
		(e.Status == http.StatusNotFound || e.Status == http.StatusConflict)
}

// settle ends the state a reply leaves behind and shows what waited through it. The caller runs it for every frame of
// the session that is not one of the request frames: the answered frames of everything the reply settled come first,
// and only a frame after them says the reply's reach is over. Pending lists read after the reply say the same
// (pendingRequests).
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
	if req.kind == planRequest {
		_ = q.reject(ctx, req.id, req.sid, planNoTurn, "opencode plan outside a turn refused")
		return
	}
	if req.kind == questionRequest {
		_ = q.withdrawSettled(ctx, req.sid, req.id)
		return
	}
	// A frame arrives from the stream's reader, which has no caller's context; the client bounds every call.
	if err := q.replyTwice(ctx, req.id, req.sid, "reject", ""); err != nil {
		q.log.Warn("opencode permission not refused", "request", req.id, logging.Err(err))
	}
}

// withdrawSettled withdraws a question form nobody is shown. Only a withdrawal that arrived marks the id, as in
// replyTwice: a form marked while the agent still waits on it would be taken for settled when it comes again.
func (q *requests) withdrawSettled(ctx context.Context, sid, id string) error {
	err := q.withdraw(ctx, sid, id)
	if err == nil {
		q.markReplied(id)
	}
	return err
}

// refuseUnreadable answers a request frame the rest of which did not decode: the agent waits for an answer either
// way, so the id alone is enough to refuse it by (see refuse) instead of leaving the turn hanging. A frame without a
// readable id cannot be answered at all and is dropped. Only the frame type is logged: what such a frame carries is
// exactly what the owner would have decided on, and none of it may end up in a log.
func (q *requests) refuseUnreadable(ctx context.Context, e Envelope, id, sid string, kind requestKind) {
	if id == "" {
		q.log.Warn("opencode request frame without a request id", "type", e.Type)
		return
	}
	q.log.Warn("opencode request frame refused", "type", e.Type)
	q.refuse(ctx, &entry{kind: kind, id: id, sid: sid})
}

// withdraw takes a form of the session sid away unanswered; an error other than its being gone says it still waits
// for one.
func (q *requests) withdraw(ctx context.Context, sid, id string) error {
	err := q.r.WithdrawForm(ctx, sid, id)
	if gone(err) {
		return nil // already gone: what took it away did what this would
	}
	if err != nil {
		q.log.Warn("opencode form not withdrawn", "form", id, logging.Err(err))
	}
	return err
}

// clear drops everything the turn held: the host expires the request it showed when its turn ends, so nothing is
// resolved here. A reply that still arrives then names a request this code no longer holds.
func (q *requests) clear() {
	q.queue, q.shown, q.replied = nil, nil, nil
	q.settling = false
}

// expire drops everything the turn held, like clear, for an end the host never sees as the end of the turn that showed
// the request (a run's marked end the host drops): the shown request is closed as expired here, since nothing else
// would close it.
func (q *requests) expire() []event.EventDraft {
	var drafts []event.EventDraft
	if q.shown != nil {
		drafts = append(drafts, expired(q.shown))
	}
	q.clear()
	return drafts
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
