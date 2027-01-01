// Package adapterkit is what every adapter of a session host shares: host.Adapter's contract is sidecar-marked
// commands in, drafts out, Send never blocking, and one turn.ended per message.send.
package adapterkit

import (
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/trick77/flow/internal/event"
)

// CacheLife is how long the provider's prompt cache of a conversation lives after its last request (the API's 1-hour
// cache): a fork keeps the spec session's role text, for that cache alone, only while its own can be warm
// (AgentState.CacheCold).
const CacheLife = time.Hour

// Error codes of turns the adapter ends itself (docs/ownership.md lists them as the host's, not the provider's).
const (
	// CodeExited: the agent process or its connection went away while the turn ran.
	CodeExited = "adapter_exited"
	// CodeStart: the agent could not be started for the turn.
	CodeStart = "adapter"
	// NoticeNotRun precedes a turn the adapter ends because its agent went away (params: messageId): the message
	// may not have run, or not fully, and the owner may send it again. The adapter never does that itself.
	NoticeNotRun = "message_may_not_have_run"
)

// AgentState is what the host knows about the session's agent from its log, for (re)starting it.
type AgentState struct {
	// Resume: the provider has the session already (the host's provider_session notice in the log).
	Resume bool
	// PriorCostUSD sums the costs the provider reported for its turns, rounded to 1e-9; turns without one add
	// nothing, so their spend lands in the next reported turn, as within one agent process.
	PriorCostUSD float64
	// PriorModelUsage is the provider's cumulative usage per model as the last of those turns that reported it has it
	// (turn.ended.modelTotals); nil when none did.
	PriorModelUsage []event.ModelUsage
	Model           string
	Effort          event.Effort
	// Mode is held to ModeCap.
	Mode    event.PermissionMode
	ModeCap event.PermissionMode
	// Worktrees are the session's worktrees as logged (worktree.added), in the order they were added.
	Worktrees []event.WorktreeAdded
	// CentralMCP are the names the session's last mcp.status marked central, sorted: what an earlier host may have
	// registered with the agent and left there (an OpenCode registration outlives its host), for the next host to
	// remove the ones its spec no longer names.
	CentralMCP []string
	// CacheCold: the session's last turn ended more than CacheLife ago by the host's clock, so the provider's prompt
	// cache of its conversation cannot be warm any more. False while no turn ended.
	CacheCold bool
}

// Queue holds the commands an adapter was sent and its Run has not taken yet.
type Queue struct {
	mu   sync.Mutex
	in   []event.Command
	wake chan struct{}
}

// NewQueue returns an empty Queue.
func NewQueue() *Queue {
	return &Queue{wake: make(chan struct{}, 1)}
}

// Push appends c and wakes Run. It never blocks and never drops: the host calls it under its lock, also while Run
// waits for the host to take a draft.
func (q *Queue) Push(c event.Command) {
	q.mu.Lock()
	q.in = append(q.in, c)
	q.mu.Unlock()
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// Take returns every pending command in the order it was pushed and empties the queue.
func (q *Queue) Take() []event.Command {
	q.mu.Lock()
	defer q.mu.Unlock()
	in := q.in
	q.in = nil
	return in
}

// Wake is readable once after one or more pushes: Run selects on it while it waits for the host.
func (q *Queue) Wake() <-chan struct{} { return q.wake }

// Draft builds a draft of kind from payload.
func Draft(kind event.EventKind, payload any) event.EventDraft {
	b, _ := json.Marshal(payload) // contract types always marshal
	return event.EventDraft{Kind: kind, Data: b}
}

// TurnEnded is the draft of a turn an adapter ends itself; the host adds the duration and expires the open request.
// An interrupted turn carries no error code: none made it fail.
func TurnEnded(outcome event.TurnOutcome, code string) event.EventDraft {
	t := event.TurnEnded{Outcome: outcome}
	if outcome != event.TurnOutcomeInterrupted {
		t.ErrorCode = code
	}
	return Draft(event.KindTurnEnded, t)
}

// steered is the payload of a draft about a steered message, all it carries: the host reads it and never logs it as it
// comes.
type steered struct {
	MessageID string `json:"messageId"`
}

// Steered is the draft of kind about a steered message: message.user when the agent read it, message.queued when it
// went unread and is the host's again.
func Steered(kind event.EventKind, messageID string) event.EventDraft {
	return Draft(kind, steered{MessageID: messageID})
}

// SteeredID is the messageId of a command's or draft's data, "" without one.
func SteeredID(data json.RawMessage) string {
	var s steered
	_ = json.Unmarshal(data, &s)
	return s.MessageID
}

// NotRun is the notice before a turn an adapter ends because its agent died (params: messageId): never sent again
// by itself: the message may have started work, and running it twice can repeat commands. The owner learns it may
// not have run (fully) and decides.
func NotRun(messageID string) event.EventDraft {
	return Draft(event.KindNotice, event.Notice{Code: NoticeNotRun, Level: event.NoticeLevelError,
		Params: map[string]string{"messageId": messageID}})
}

// PlanRejection is what the agent is told when the owner sends a plan back, with feedback or none: an adapter as the
// answer to the plan's call, the host as its own message for a plan whose turn has ended.
func PlanRejection(feedback string) string {
	if feedback == "" {
		return "The owner wants you to keep planning."
	}
	return "The owner sent the plan back: " + feedback
}

// QuestionAnswer is what the agent is told when the owner answered a question: one line per answered question with
// the question's text and the chosen option labels and free text behind it, then what the owner typed in the
// composer instead of the options. An adapter as the answer to the question's call, the host as its own message for
// a question whose turn has ended.
func QuestionAnswer(questions []event.Question, answers []event.Answer, text string) string {
	out := "The owner answered your question."
	for _, a := range answers {
		i := slices.IndexFunc(questions, func(q event.Question) bool { return q.ID == a.QuestionID })
		if i < 0 {
			continue // a question the request does not have: those answers are refused before this is told
		}
		var parts []string
		for _, oid := range a.OptionIds {
			for _, o := range questions[i].Options {
				if o.ID == oid {
					parts = append(parts, o.Label)
				}
			}
		}
		if t := strings.TrimSpace(a.Text); t != "" {
			parts = append(parts, t)
		}
		if len(parts) > 0 {
			out += "\n" + questions[i].Text + ": " + strings.Join(parts, ", ")
		}
	}
	if t := strings.TrimSpace(text); t != "" {
		out += "\n" + t
	}
	return out
}

// QuestionDeclined is what the agent is told when the owner declined to answer a question: an adapter as the answer
// to the question's call, the host as its own message for a question whose turn has ended.
const QuestionDeclined = "The owner declined to answer your question. Go on with your best judgement."

// Refusal answers a request of kind (permission.requested, question.asked, anything else as a plan) for an owner
// who never saw it: deny, an empty answer that says so, or reject. Host and adapter refuse alike.
func Refusal(session string, kind event.EventKind, requestID string) (event.Command, error) {
	const why = "This request could not be shown."
	id := "refuse-" + requestID
	switch kind {
	case event.KindPermissionRequested:
		return event.NewCommand(id, session, event.CmdPermissionReply,
			event.PermissionReply{RequestID: requestID, Decision: event.ReplyDecisionDeny, Message: why})
	case event.KindQuestionAsked:
		return event.NewCommand(id, session, event.CmdQuestionReply,
			event.QuestionReply{RequestID: requestID, Text: why})
	default:
		return event.NewCommand(id, session, event.CmdPlanReply,
			event.PlanReply{RequestID: requestID, Decision: event.PlanReplyDecisionRejected, Feedback: why})
	}
}
