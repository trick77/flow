// Package hostproto is the protocol between flowd and a session host (flowd host, one systemd unit per session):
// JSON lines over the host's unix socket (layout.HostSocket). flowd and the host are both Go but not the same
// binary version: a host keeps running the release it was started from while flowd is updated, so this protocol
// is versioned on its own.
//
// One connection carries requests and their responses in order. After a subscribe request the connection carries
// only Frames until either side closes it. The event log file stays the source of truth: a Frame announces new
// durable events by seq and flowd reads them from the file; only ephemeral events travel in the Frame itself.
package hostproto

import "github.com/trick77/flow/internal/event"

// Protocol is the version this build speaks.
const Protocol = 1

// Op is a request's operation.
type Op string

// Op values.
const (
	// OpHello returns the host's Hello (protocol, version, status). Any request may come first: the host requires
	// no hello before the others.
	OpHello Op = "hello"
	// OpCommand hands the host a command; the response comes once it is accepted (logged or queued).
	OpCommand Op = "command"
	// OpSubscribe turns the connection into a Frame stream: first a live.snapshot of open blocks, then frames.
	OpSubscribe Op = "subscribe"
	// OpNotice has the host log a notice flowd raised for the session (git asked for a GitHub token that is
	// missing). Additive within protocol 1: a host from before answers invalid, and flowd drops the notice.
	OpNotice Op = "notice"
	// OpTaskOutput asks the session's adapter for a background task's output (Request.Task, Response.Task).
	// Additive within protocol 1: a host from before answers invalid.
	OpTaskOutput Op = "task_output"
	// OpCourseCheck asks the merge guard whether a shell command may run (Request.Check, Response.Check). Sent by the
	// Claude sidecar's Bash hook of the same host's session, never by flowd; the host hands the sidecar this socket
	// only when it answers the op.
	OpCourseCheck Op = "course_check"
	// OpPlanCheck asks whether a plan reviewer session call ended in the course's current cycle and which objections have
	// no verdict yet (Request.Plan, Response.Plan): the spec guard's ExitPlanMode hook of the same host's spec session
	// asks it, never flowd. Without the payload the host answers at once.
	OpPlanCheck Op = "plan_check"
	// OpDeployCheck asks whether a deploy is of a release this session made (Request.Deploy, Response.Deploy). Sent by
	// the Claude sidecar's deploy hook of the same host's session, never by flowd.
	OpDeployCheck Op = "deploy_check"
)

// Request is one line from flowd.
type Request struct {
	ID      string         `json:"id"`
	Op      Op             `json:"op"`
	Command *event.Command `json:"command,omitempty"`
	Notice  *event.Notice  `json:"notice,omitempty"`
	Task    *TaskRead      `json:"task,omitempty"`
	Check   *CourseCheck   `json:"check,omitempty"`
	Deploy  *DeployCheck   `json:"deploy,omitempty"`
	Plan    *PlanCheck     `json:"plan,omitempty"`
}

// PlanCheck is the ExitPlanMode call the agent is about to make: Tool is its tool-use id. The host answers once that
// call's tool.started is in the course, and with it the text written before the call.
type PlanCheck struct {
	Tool string `json:"tool,omitempty"`
}

// DeployCheck is a deploy the agent is about to start: its target and the version it expects.
type DeployCheck struct {
	Server  string `json:"server"`
	Project string `json:"project"`
	Service string `json:"service"`
	Version string `json:"version"`
}

// DeployFact is the host's answer to OpDeployCheck, a fact the sidecar judges: Released, a release run this session
// dispatched succeeded and made that version of the target's image (Host.DeployCheck).
type DeployFact struct {
	Released bool `json:"released"`
}

// CourseCheck is a shell command the agent is about to run.
type CourseCheck struct {
	Command string `json:"command"`
	// Cwd is the directory it starts in, as the agent's hook saw it ("": unknown, every repository's gate counts).
	Cwd string `json:"cwd,omitempty"`
}

// CourseVerdict is the merge guard's answer: Deny with Reason, the sentence the agent gets, or let it run.
type CourseVerdict struct {
	Deny   bool   `json:"deny,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// Response is the host's answer to the request with the same ID.
type Response struct {
	ID string `json:"id"`
	// Error is empty on success, else one of the Code* values.
	Error     string `json:"error,omitempty"`
	Hello     *Hello `json:"hello,omitempty"`
	Duplicate bool   `json:"duplicate,omitempty"`
	// Queued: the command was a message.send that waits in the queue behind the running turn.
	Queued bool `json:"queued,omitempty"`
	// Steered: the command was a message.send handed into the running turn; the agent has not read it yet.
	Steered bool           `json:"steered,omitempty"`
	Task    *TaskOutput    `json:"task,omitempty"`
	Check   *CourseVerdict `json:"check,omitempty"`
	Plan    *PlanFact      `json:"plan,omitempty"`
	Deploy  *DeployFact    `json:"deploy,omitempty"`
}

// PlanFact is the course's answer to OpPlanCheck, a fact the sidecar judges: Checked, a plan reviewer session call
// ended in the current cycle, whatever its outcome (course.Fold.PlanChecked); Unrated, the objections still without a
// verdict (course.Fold.Unrated). Unrated is always sent, [] when none: the sidecar takes an answer without it for a
// host that does not know it, and denies.
type PlanFact struct {
	Checked bool     `json:"checked"`
	Unrated []string `json:"unrated"`
}

// TaskRead names a read of a background task's output: at most Limit bytes from Offset; a negative Offset is the
// last Limit bytes.
type TaskRead struct {
	ID     string `json:"id"`
	Offset int64  `json:"offset"`
	Limit  int64  `json:"limit"`
}

// TaskOutput is an adapter's answer to a TaskRead: either File, the task's output file, which flowd reads itself
// (Claude Code's tasks write one below the agent's /tmp, readable while no host runs too), or the bytes read, Data
// starting at Offset of Size bytes so far; Truncated: bytes before Offset were skipped.
type TaskOutput struct {
	File      string `json:"file,omitempty"`
	Data      []byte `json:"data,omitempty"`
	Offset    int64  `json:"offset"`
	Size      int64  `json:"size"`
	Truncated bool   `json:"truncated,omitempty"`
}

// Error codes.
const (
	CodeInvalid  = "invalid"
	CodeUnknown  = "unknown_kind"
	CodeShutdown = "shutting_down"
	// CodeNotPending: a reply names a permission, question or plan request that is not open (answered, expired,
	// or never asked).
	CodeNotPending = "not_pending"
	// CodeNotFound: a task output read names no task the adapter has output of.
	CodeNotFound = "not_found"
	// CodeFailed: the adapter could not read the task's output (its provider did not answer).
	CodeFailed = "failed"
)

// Hello describes a running host.
type Hello struct {
	Protocol int    `json:"protocol"`
	Version  string `json:"version"`
	Session  string `json:"session"`
	PID      int    `json:"pid"`
	// LastSeq is the last durable seq written.
	LastSeq int64               `json:"lastSeq"`
	Status  event.SessionStatus `json:"status"`
	// Busy: a turn runs; flowd upgrades an old host only when it is not.
	Busy bool `json:"busy"`
	// PeerMessages: the host heads and masks a message of origin peer_session. Absent from a host from before.
	PeerMessages bool `json:"peerMessages,omitempty"`
	// UserRuns counts the owner's bash-mode runs (shell.run) still running or detached (their leftovers run on). nil
	// from a host from before.
	UserRuns *int `json:"userRuns,omitempty"`
}

// Frame is one item of a subscription.
type Frame struct {
	// Appended: durable events up to this seq are in the log.
	Appended int64 `json:"appended,omitempty"`
	// Live is an ephemeral event (text delta, tool progress, live snapshot).
	Live *event.Event `json:"live,omitempty"`
}
