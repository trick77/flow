package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/hostproto"
	"github.com/trick77/flow/internal/redact"
)

// Stop bounds. The sidecar's immediate shutdown interrupts a running turn and waits up to its own grace
// (sidecar/src/session.ts INTERRUPT_GRACE_MS, 30 s) for the turn to end before it closes Claude Code, and its SIGTERM
// handler awaits that same shutdown; so the host waits past that grace before SIGTERM, then KillWait before SIGKILL.
// StopLimit is the bound for a sidecar that holds nothing open, below systemd's default stop timeout (90 s). A
// process it started that holds its stdout open past the kill adds up to KillWait, one that holds its stderr open up
// to twice StderrTailWait.
const (
	SidecarInterruptGrace = 30 * time.Second
	DefaultShutdownWait   = SidecarInterruptGrace + 10*time.Second
	DefaultKillWait       = 5 * time.Second
	StopLimit             = DefaultShutdownWait + DefaultKillWait
	// DefaultStderrTailWait: the sidecar's own last stderr lines are read within milliseconds, only a process
	// holding the pipe reaches the bound.
	DefaultStderrTailWait = time.Second
)

// Config wires an Adapter.
type Config struct {
	// Argv starts the sidecar: node and <release>/sidecar/dist/main.js (a fake in tests). --record <file> is added
	// when RecordPath is set.
	Argv       []string
	RecordPath string
	// Dir is the agent's working directory (host.Spec.AgentDir), also the sidecar's.
	Dir string
	// Env is the sidecar's whole environment (see Env).
	Env     []string
	Session Session
	// State reads the host's log state at each sidecar start; it must not be called with the host's lock held, and
	// the adapter never does (it calls it from Run).
	State func() adapterkit.AgentState
	Log   *slog.Logger
	// ShutdownWait bounds the sidecar's own shutdown after a host.shutdown (DefaultShutdownWait); then SIGTERM, then
	// after KillWait (DefaultKillWait) SIGKILL to its process group. KillWait also bounds how long the adapter waits
	// for the rest of the stdout of a sidecar that exited.
	ShutdownWait, KillWait time.Duration
	// StderrTailWait (DefaultStderrTailWait) bounds how long the adapter waits for the stderr reader once the sidecar
	// exited and its stdout ended; past it the process group is killed, the read end closed, and the reader waited
	// for once more, at most StderrTailWait again.
	StderrTailWait time.Duration
	// StderrCap bounds the stderr bytes journalled per sidecar process (default 1 MiB).
	StderrCap int64
	// ShellTimeout bounds one user command of bash mode (DefaultShellTimeout).
	ShellTimeout time.Duration
	Now          func() time.Time
}

// Adapter is the Claude adapter (host.Adapter): one sidecar process at a time, started on demand.
type Adapter struct {
	cfg  Config
	q    *adapterkit.Queue
	seq  int
	pipe func() (*os.File, *os.File, error) // os.Pipe; tests make it fail
	// maskStderr blanks the secrets in a stderr line before it is logged (MaskStderr).
	maskStderr func(string) string
	// outputs are the tasks' output files by task id, as their task_notification named them (TaskOutput).
	// outputOrder is their ids, oldest first, at most maxOutputs: a task beyond is found by flowd's glob instead.
	outputsMu   sync.Mutex
	outputs     map[string]string
	outputOrder []string
}

// maxOutputs bounds the output files the adapter keeps.
const maxOutputs = 256

// noteOutput keeps a task's output file for TaskOutput.
func (a *Adapter) noteOutput(id, file string) {
	a.outputsMu.Lock()
	defer a.outputsMu.Unlock()
	if a.outputs == nil {
		a.outputs = map[string]string{}
	}
	if _, ok := a.outputs[id]; !ok {
		a.outputOrder = append(a.outputOrder, id)
	}
	a.outputs[id] = file
	if len(a.outputOrder) > maxOutputs {
		delete(a.outputs, a.outputOrder[0])
		a.outputOrder = slices.Delete(a.outputOrder, 0, 1)
	}
}

// TaskOutput implements host.TaskOutputs: the task's output file when its task_notification named one, else none.
// It never reads the file: flowd does, also while no host runs, and finds the file of a task that has not ended
// itself.
func (a *Adapter) TaskOutput(_ context.Context, r hostproto.TaskRead) (hostproto.TaskOutput, error) {
	a.outputsMu.Lock()
	defer a.outputsMu.Unlock()
	return hostproto.TaskOutput{File: a.outputs[r.ID]}, nil
}

// New returns an Adapter; nothing starts before the first message.
func New(cfg Config) *Adapter {
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	if cfg.ShutdownWait == 0 {
		cfg.ShutdownWait = DefaultShutdownWait
	}
	if cfg.KillWait == 0 {
		cfg.KillWait = DefaultKillWait
	}
	if cfg.StderrTailWait == 0 {
		cfg.StderrTailWait = DefaultStderrTailWait
	}
	if cfg.StderrCap == 0 {
		cfg.StderrCap = 1 << 20
	}
	if cfg.ShellTimeout == 0 {
		cfg.ShellTimeout = DefaultShellTimeout
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Adapter{cfg: cfg, q: adapterkit.NewQueue(), pipe: os.Pipe, maskStderr: redact.String}
}

// MaskStderr sets what masks the sidecar's stderr lines, by default redact.String, which knows token shapes only. The
// host that holds the secret values is built after its adapter, so this is no part of Config. Call it before Run; mask
// is called from the stderr reader's goroutine.
func (a *Adapter) MaskStderr(mask func(string) string) { a.maskStderr = mask }

// Config is the adapter's configuration, defaults filled in.
func (a *Adapter) Config() Config { return a.cfg }

// Send implements host.Adapter: it hands the command to the queue, which never blocks.
func (a *Adapter) Send(c event.Command) error {
	a.q.Push(c)
	return nil
}

// run is the state of Run: the sidecar and the turn it was given.
type run struct {
	a   *Adapter
	ctx context.Context
	out chan<- event.EventDraft
	p   *proc
	// turn: a message.send went to the sidecar and its turn.ended has not come back; interrupted: a turn.interrupt
	// followed it.
	turn, interrupted bool
	// provider: the open turn is one the sidecar announced (Claude Code began it by itself): no message.send to
	// report as not run.
	provider bool
	// sent is the turn's message.send.
	sent event.Command
	// steered are the message.sends handed into the turn (whenBusy steer) whose fate the sidecar has not told yet.
	steered []steeredSend
	// tasks is the table of Claude Code's tasks, fed from the task messages the sidecar passes through: a sidecar
	// process that dies takes its tasks along and reports none of their ends, so ended does.
	tasks adapterkit.Tasks
	// tools are the names of the calls seen, by tool id; toolOrder is their ids, oldest first, at most maxTools. A
	// local_bash task that a Monitor call launched is a monitor, not a shell.
	tools     map[string]string
	toolOrder []string
	// output, when set, takes a task's output file as its task_notification names it (Adapter.noteOutput).
	output func(id, file string)
	// background is the last count of running background tasks sent to the host (session.background).
	background int
	// scheduled: the last schedule.updated sent to the host lists something, which goes with the sidecar process.
	scheduled bool
	// shells are the user's bash-mode commands (shell.go): they run beside the sidecar, not in it.
	shells shells
	// sentShell is the bash-mode context the turn's message.send carried, until the sidecar shows Claude Code took
	// it; a message that never ran gives it back.
	sentShell shellCtx
}

// steeredSend is a message.send handed into the open turn, with the bash-mode context it carries.
type steeredSend struct {
	c     event.Command
	shell shellCtx
}

// maxTools bounds the call names the adapter keeps to tell a task's kind.
const maxTools = 256

// Claude Code's task types the kind is read from; any other is a subagent's.
const (
	// workflowTask is the task type of a Workflow script: it always runs in the background, also when its
	// task_started does not say so.
	workflowTask = "local_workflow"
	// bashTask is a background command's: a shell's, or a Monitor's watcher.
	bashTask = "local_bash"
)

// monitorTool is the tool whose local_bash task is a monitor.
const monitorTool = "Monitor"

// taskMessage is the part of a passthrough's raw Claude Code task message the table is fed from. The ids and the
// status decide what the message is and stay strict; a field of another type there leaves the message unread. The
// optional fields read leniently: one of an unexpected type is absent, it never costs the message, least of all an
// end.
type taskMessage struct {
	TaskID         string     `json:"task_id"`
	RunID          string     `json:"run_id"`
	ToolUseID      taskText   `json:"tool_use_id"`
	Ambient        taskFlag   `json:"ambient"`
	SkipTranscript taskFlag   `json:"skip_transcript"`
	IsBackgrounded taskFlag   `json:"is_backgrounded"`
	TaskType       taskText   `json:"task_type"`
	Description    taskText   `json:"description"`
	WorkflowName   taskText   `json:"workflow_name"`
	Status         string     `json:"status"`
	Summary        taskText   `json:"summary"`
	LastToolName   taskText   `json:"last_tool_name"`
	Usage          *taskUsage `json:"usage"`
	Patch          *taskPatch `json:"patch"`
	OutputFile     taskText   `json:"output_file"`
}

// taskPatch is the part of a task_updated patch the table is fed from. A patch that is no object reads as none
// (object false).
type taskPatch struct {
	Status         *string  `json:"status"`
	IsBackgrounded taskFlag `json:"is_backgrounded"`
	Description    taskText `json:"description"`
	Error          taskText `json:"error"`
	object         bool
}

func (p *taskPatch) UnmarshalJSON(b []byte) error {
	*p = taskPatch{}
	if !isObject(b) {
		return nil
	}
	type plain taskPatch
	if err := json.Unmarshal(b, (*plain)(p)); err != nil {
		return err
	}
	p.object = true
	return nil
}

// taskUsage is a task message's usage. A usage that is no object reads as empty.
type taskUsage struct {
	TotalTokens taskCount `json:"total_tokens"`
	ToolUses    taskCount `json:"tool_uses"`
	DurationMs  taskCount `json:"duration_ms"`
}

func (u *taskUsage) UnmarshalJSON(b []byte) error {
	type plain taskUsage
	if !isObject(b) || json.Unmarshal(b, (*plain)(u)) != nil {
		*u = taskUsage{}
	}
	return nil
}

// usage is u as the contract has it; nil when the message has none.
func (u *taskUsage) usage() *event.TaskUsage {
	if u == nil {
		return nil
	}
	return &event.TaskUsage{Tokens: int64(u.TotalTokens), ToolUses: int64(u.ToolUses),
		DurationMs: int64(u.DurationMs)}
}

// taskText is an optional text: anything but a string reads as "".
type taskText string

func (s *taskText) UnmarshalJSON(b []byte) error {
	var v string
	if json.Unmarshal(b, &v) != nil {
		v = ""
	}
	*s = taskText(v)
	return nil
}

// taskFlag is an optional boolean: set only when the field is a boolean.
type taskFlag struct{ set, v bool }

func (f *taskFlag) UnmarshalJSON(b []byte) error {
	var v bool
	*f = taskFlag{}
	if string(bytes.TrimSpace(b)) != "null" && json.Unmarshal(b, &v) == nil {
		*f = taskFlag{set: true, v: v}
	}
	return nil
}

// ptr is f as the table takes a flag the agent may leave out: nil when unset.
func (f taskFlag) ptr() *bool {
	if !f.set {
		return nil
	}
	v := f.v
	return &v
}

// taskCount is an optional usage number: a number (or a numeric string) rounded to an integer; negative, too large
// or anything else reads as 0, which the contract leaves out.
type taskCount int64

func (c *taskCount) UnmarshalJSON(b []byte) error {
	*c = 0
	var n json.Number
	if json.Unmarshal(b, &n) != nil {
		return nil //nolint:nilerr // lenient: an unreadable number is absent, the message still decodes
	}
	f, err := strconv.ParseFloat(string(n), 64)
	if err != nil || math.IsNaN(f) || f < 0 || f >= math.MaxInt64 {
		return nil //nolint:nilerr // as above
	}
	*c = taskCount(math.Round(f))
	return nil
}

// isObject says whether b is a JSON object.
func isObject(b []byte) bool {
	b = bytes.TrimSpace(b)
	return len(b) > 0 && b[0] == '{'
}

// taskEnds are task_notification's end states.
var taskEnds = map[string]event.TaskEndStatus{"completed": event.TaskEndStatusCompleted,
	"failed": event.TaskEndStatusFailed, "stopped": event.TaskEndStatusStopped}

// noteTool keeps the name of a call that started, for the kind of the task it may launch.
func (r *run) noteTool(d event.EventDraft) {
	var p event.ToolStarted
	if json.Unmarshal(d.Data, &p) != nil || p.ToolID == "" {
		return
	}
	if r.tools == nil {
		r.tools = map[string]string{}
	}
	if _, ok := r.tools[p.ToolID]; !ok {
		r.toolOrder = append(r.toolOrder, p.ToolID)
	}
	r.tools[p.ToolID] = p.Name
	if len(r.toolOrder) > maxTools {
		delete(r.tools, r.toolOrder[0])
		r.toolOrder = slices.Delete(r.toolOrder, 0, 1)
	}
}

// taskDrafts feeds a task message the sidecar passes through to the table. ok: the table's drafts (possibly none)
// replace the pass-through. Not ok (another message, unreadable, truncated, or one the table does not handle): the
// pass-through goes on unchanged.
func (r *run) taskDrafts(d event.EventDraft) (ds []event.EventDraft, ok bool) {
	if d.Kind != event.KindProviderPassthrough {
		return nil, false
	}
	var p event.ProviderPassthrough
	if json.Unmarshal(d.Data, &p) != nil || p.RawTruncated {
		return nil, false
	}
	switch p.Name {
	case "system/task_started", "system/task_updated", "system/task_progress", "system/task_notification":
	default:
		return nil, false
	}
	var m taskMessage
	if json.Unmarshal(p.Raw, &m) != nil || m.TaskID == "" {
		return nil, false
	}
	parentTool := d.ParentTool
	if parentTool == "" {
		parentTool = string(m.ToolUseID)
	}
	switch p.Name {
	case "system/task_started":
		// The UI hides a task that skips the transcript: its messages stay pass-throughs, the table never holds it.
		if m.SkipTranscript.v {
			return nil, false
		}
		return r.tasks.Start(r.taskStart(m, parentTool))
	case "system/task_updated":
		return r.taskUpdated(m, parentTool)
	case "system/task_progress":
		return r.tasks.Patch(adapterkit.TaskPatch{ID: m.TaskID, Run: m.RunID, ParentTool: parentTool,
			Ambient: m.quiet(), Usage: m.Usage.usage(),
			Activity: &event.TaskActivity{Tool: string(m.LastToolName), Text: string(m.Summary)}})
	default: // system/task_notification
		if m.OutputFile != "" && r.output != nil {
			r.output(m.TaskID, string(m.OutputFile))
		}
		status, known := taskEnds[m.Status]
		if !known {
			return nil, false
		}
		return r.tasks.End(adapterkit.TaskEnd{ID: m.TaskID, Run: m.RunID, ParentTool: parentTool, Status: status,
			Ambient: m.quiet(), Summary: string(m.Summary), Usage: m.Usage.usage()})
	}
}

// quiet: the message says its task is housekeeping.
func (m taskMessage) quiet() bool { return m.Ambient.v || m.SkipTranscript.v }

// taskStart is a task_started as the table takes it. Without is_backgrounded the table keeps a held task's flag,
// except for a workflow: that always runs in the background. Without task_type it keeps what a held task is.
func (r *run) taskStart(m taskMessage, parentTool string) adapterkit.TaskStart {
	s := adapterkit.TaskStart{ID: m.TaskID, Run: m.RunID, ParentTool: parentTool, Title: string(m.Description),
		Ambient: m.Ambient.v, Background: m.IsBackgrounded.ptr()}
	if s.Background == nil && m.TaskType == workflowTask {
		background := true
		s.Background = &background
	}
	switch m.TaskType {
	case "":
	case workflowTask:
		s.Kind, s.Name = event.TaskKindWorkflow, string(m.Description)
		if m.WorkflowName != "" {
			s.Name = string(m.WorkflowName)
		}
	case bashTask:
		s.Kind, s.Output = event.TaskKindShell, true
		if r.tools[parentTool] == monitorTool {
			s.Kind = event.TaskKindMonitor
		}
	default:
		s.Kind = event.TaskKindAgent
	}
	return s
}

// taskUpdated feeds a task_updated to the table: a patch that ends the run is the run's end.
func (r *run) taskUpdated(m taskMessage, parentTool string) ([]event.EventDraft, bool) {
	pt := m.Patch
	if pt == nil || !pt.object {
		return nil, false
	}
	end := func(status event.TaskEndStatus) ([]event.EventDraft, bool) {
		return r.tasks.End(adapterkit.TaskEnd{ID: m.TaskID, Run: m.RunID, ParentTool: parentTool, Status: status,
			Ambient: m.quiet(), Summary: string(pt.Error)})
	}
	patch := adapterkit.TaskPatch{ID: m.TaskID, Run: m.RunID, ParentTool: parentTool, Title: string(pt.Description),
		Summary: string(pt.Error), Background: pt.IsBackgrounded.v, Ambient: m.quiet()}
	if pt.Status != nil {
		switch *pt.Status {
		case "pending", "running":
			patch.State = event.TaskRunStateRunning
		case "paused":
			patch.State = event.TaskRunStatePaused
		case "completed":
			return end(event.TaskEndStatusCompleted)
		case "failed":
			return end(event.TaskEndStatusFailed)
		case "killed":
			return end(event.TaskEndStatusStopped)
		default:
			return nil, false
		}
	}
	return r.tasks.Patch(patch)
}

// endTasks ends the tasks that went with the sidecar process: each one that is work and has no end yet gets a
// stopped one, on the row of the call that started it, or the UI shows it running with nothing behind it. Then the
// table and the call names are forgotten and the host hears that none runs any more.
func (r *run) endTasks() {
	for _, t := range r.tasks.Running() {
		ds, _ := r.tasks.End(adapterkit.TaskEnd{ID: t.ID, ParentTool: t.ParentTool,
			Status: event.TaskEndStatusStopped})
		for _, d := range ds {
			r.send(d)
		}
	}
	r.tasks.Reset()
	r.tools, r.toolOrder = nil, nil
	r.syncBackground()
}

// Run implements host.Adapter: it relays commands and drafts, restarts the sidecar on the next message after it
// ended, and stops it when ctx ends. It returns only then.
func (a *Adapter) Run(ctx context.Context, out chan<- event.EventDraft) error {
	r := &run{a: a, ctx: ctx, out: out}
	r.output = a.noteOutput
	for {
		for _, c := range a.q.Take() {
			r.command(c)
		}
		var drafts <-chan event.EventDraft
		var exited <-chan struct{}
		if r.p != nil {
			drafts, exited = r.p.drafts, r.p.exited
		}
		select {
		case <-ctx.Done():
			r.stop()
			return nil
		case <-a.q.Wake():
		case d, ok := <-drafts:
			if !ok {
				r.ended()
				continue
			}
			r.draft(d)
		case <-exited:
			r.ended()
		}
	}
}

func (r *run) command(c event.Command) {
	switch c.Kind {
	case event.CmdShellRun:
		// The adapter runs it itself; the sidecar never hears of it.
		r.shell(c)
		return
	case event.CmdMessageRemove:
		// Only a steered message is still the sidecar's to take back; any other is the host's own.
		var p event.MessageRemove
		if json.Unmarshal(c.Data, &p) != nil || r.steeredAt(p.MessageID) < 0 {
			return
		}
	case event.CmdMessageSend:
		var m event.MessageSend
		_ = json.Unmarshal(c.Data, &m)
		if m.WhenBusy == event.WhenBusySteer {
			r.steer(c, m.MessageID)
			return
		}
		r.unreadSteered(m.MessageID)
		if r.p != nil && !r.turn && r.p.gone() {
			r.ended() // Run has not taken its exit yet: the message goes to a new one, not to the dead one
		}
		if r.p == nil {
			p, err := r.a.spawn()
			if err != nil {
				r.a.cfg.Log.Error("sidecar did not start", logging.Err(err))
				r.endTurn(event.TurnOutcomeError, adapterkit.CodeStart)
				return
			}
			r.p = p
		}
		r.turn, r.interrupted, r.provider = true, false, false
		// What the user ran in bash mode since the last message goes to Claude Code ahead of this one; the log
		// keeps the message as the user wrote it.
		var pending shellCtx
		if c, pending = r.withShellContext(c); !pending.empty() {
			r.sentShell = pending
		}
		r.sent = c
	case event.CmdTurnInterrupt:
		var p event.TurnInterrupt
		bad := json.Unmarshal(c.Data, &p) != nil
		// Only a stop of the shells ends the user's shell commands, and it is the adapter's alone: the turn and the
		// background tasks go on, the sidecar never hears of it. A plain stop (also the host's own, for a message
		// sent with interrupt) leaves them running: a user's dev server outlives the turn. The stop also ends what a
		// finished command left running in its process group; with a run id only that run's.
		if !bad && p.Shells {
			if p.RunID != "" {
				r.shells.kill(p.RunID)
			} else {
				r.shells.killAll()
			}
			return
		}
		// A stop of the background work interrupts no turn: the sidecar ignores it while one is open. Nor does the
		// stop of one task (taskId): the sidecar stops that task alone.
		if r.turn && (bad || !p.Background && p.TaskID == "") {
			r.interrupted = true
		}
	case event.CmdHostShutdown:
		r.shells.killAll()
		if r.p != nil {
			r.p.shutdown = true
		}
	}
	// Without a sidecar there is nothing to tell: no turn runs, and settings go into the next start line.
	if r.p != nil {
		r.p.write(c)
	}
}

// steer hands a message into the open turn, with the bash-mode context that waits for the next message. The turn may
// have ended, or Claude Code begun one by itself, while the message was on its way: there is none to hand it into, and
// it goes back at once, as the sidecar would hand it back too.
func (r *run) steer(c event.Command, messageID string) {
	if r.p == nil || !r.turn || r.provider {
		r.handBack(messageID)
		return
	}
	c, pending := r.withShellContext(c)
	r.steered = append(r.steered, steeredSend{c: c, shell: pending})
	r.p.write(c)
}

// steeredMessage is the payload of a draft about a steered message, all it carries.
type steeredMessage struct {
	MessageID string `json:"messageId"`
}

// messageIDOf is the messageId of a command's or draft's data.
func messageIDOf(data json.RawMessage) string {
	var m steeredMessage
	_ = json.Unmarshal(data, &m)
	return m.MessageID
}

// handBack tells the host a steered message went unread.
func (r *run) handBack(messageID string) {
	r.send(adapterkit.Draft(event.KindMessageQueued, steeredMessage{MessageID: messageID}))
}

// steeredAt is the index of a message in r.steered, -1 without.
func (r *run) steeredAt(messageID string) int {
	return slices.IndexFunc(r.steered, func(s steeredSend) bool { return messageIDOf(s.c.Data) == messageID })
}

// settleSteered forgets a steered message whose fate is known and returns it.
func (r *run) settleSteered(messageID string) (s steeredSend, ok bool) {
	i := r.steeredAt(messageID)
	if i < 0 {
		return s, false
	}
	s = r.steered[i]
	r.steered = slices.Delete(r.steered, i, i+1)
	return s, true
}

// unreadSteered forgets a steered message Claude Code never read: the bash-mode context it carried waits for the next
// message again.
func (r *run) unreadSteered(messageID string) {
	if s, ok := r.settleSteered(messageID); ok {
		r.shells.restore(s.shell)
	}
}

func (r *run) draft(d event.EventDraft) {
	if d.Kind == event.KindNotice && d.Cmd == r.p.startID {
		// The sidecar refused its start line: it would never run a turn. Stop it; the turn fails as an exit.
		r.a.cfg.Log.Error("sidecar refused its start line")
		r.p.kill()
	} else if r.turn {
		r.sentShellReached(d)
	}
	r.forward(d)
}

func (r *run) forward(d event.EventDraft) {
	switch d.Kind {
	case event.KindMessageUser:
		r.settleSteered(messageIDOf(d.Data))
	case event.KindMessageQueued:
		r.unreadSteered(messageIDOf(d.Data))
	case event.KindTurnStarted:
		// The sidecar announces a turn Claude Code began by itself; with a turn open the host drops the
		// announcement, and so does this state. One begun for a steered message is the owner's turn like any other.
		if s, ok := r.settleSteered(messageIDOf(d.Data)); ok && !r.turn {
			r.turn, r.interrupted, r.provider, r.sent, r.sentShell = true, false, false, s.c, s.shell
		} else if !r.turn {
			r.turn, r.interrupted, r.provider = true, false, true
		}
	case event.KindTurnEnded:
		// The end of a provider turn while the owner's message opened the turn (the host dropped the
		// announcement): the host drops this end too (strayEnd), so the owner's turn stays open here as well, and a
		// sidecar that dies in it still ends it.
		var t event.TurnEnded
		stray := r.turn && !r.provider && json.Unmarshal(d.Data, &t) == nil && t.Origin == event.TurnOriginProvider
		if !stray {
			r.turn, r.provider = false, false
		}
	case event.KindToolStarted:
		r.noteTool(d)
	case event.KindScheduleUpdated:
		var s event.ScheduleUpdated
		r.scheduled = json.Unmarshal(d.Data, &s) == nil && len(s.Items) > 0
	}
	// A task message the table handles goes to the host as the table's drafts, where the pass-through was.
	ds, ok := r.taskDrafts(d)
	if !ok {
		ds = []event.EventDraft{d}
	}
	for _, x := range ds {
		if !r.send(x) {
			return
		}
	}
	r.syncBackground()
}

// send hands a draft to the host; false when the host stops: it writes nothing more.
func (r *run) send(d event.EventDraft) bool {
	select {
	case r.out <- d:
		return true
	case <-r.ctx.Done():
		return false
	}
}

// syncBackground tells the host the number of running background tasks when it changed since the last time.
func (r *run) syncBackground() {
	if n := r.tasks.Count(); n != r.background {
		if r.send(adapterkit.Draft(event.KindSessionBackground, event.SessionBackground{Count: n})) {
			r.background = n
		}
	}
}

// endTurn ends the turn the sidecar can no longer end. The end of a turn the sidecar announced is marked as such, as
// the sidecar marks its own: the host may have dropped the announcement for a turn of the owner's that this end must
// not close.
func (r *run) endTurn(outcome event.TurnOutcome, code string) {
	provider := r.provider
	r.turn, r.interrupted, r.provider = false, false, false
	d := adapterkit.TurnEnded(outcome, code)
	if provider {
		var t event.TurnEnded
		if json.Unmarshal(d.Data, &t) == nil {
			t.Origin = event.TurnOriginProvider
			d = adapterkit.Draft(event.KindTurnEnded, t)
		}
	}
	r.forward(d)
}

// ended takes the rest of a sidecar's output once it exited or closed its stdout, makes sure it is gone and ends
// its turn. The next message starts a new one.
func (r *run) ended() {
	p := r.p
	p.reap(r.a.cfg.KillWait, func(d event.EventDraft) {
		if r.turn {
			r.sentShellReached(d)
		}
		r.forward(d)
	})
	r.p = nil
	// The sidecar died before Claude Code showed it took the message, or read the steered ones: their bash-mode
	// context goes with the next one, the oldest first.
	for _, s := range slices.Backward(r.steered) {
		r.shells.restore(s.shell)
	}
	r.sentShellLost()
	r.a.cfg.Log.Warn("sidecar ended", "exit", p.exitText(), "turn_open", r.turn)
	// The background tasks went with the process. A sidecar that ended its query cleanly reported them itself, and
	// those ends passed above; the rest get theirs here. Before the turn's end, so they land inside a turn still
	// open, as the sidecar's own do.
	r.endTasks()
	// So did what the agent had scheduled: Flow keeps the host for it as long as the list is not empty, and the next
	// sidecar reports only changes to its own.
	if r.scheduled {
		r.forward(adapterkit.Draft(event.KindScheduleUpdated, event.ScheduleUpdated{Items: []event.ScheduleItem{}}))
	}
	// So did the steered messages the agent had not read: they are the host's to send again.
	for _, s := range r.steered {
		r.handBack(messageIDOf(s.c.Data))
	}
	r.steered = nil
	if !r.turn {
		return
	}
	if r.interrupted {
		r.endTurn(event.TurnOutcomeInterrupted, "")
		return
	}
	if r.provider {
		// Claude Code began the turn itself: no message of the owner's went unanswered.
		r.endTurn(event.TurnOutcomeError, adapterkit.CodeExited)
		return
	}
	var m event.MessageSend
	_ = json.Unmarshal(r.sent.Data, &m)
	r.forward(adapterkit.NotRun(m.MessageID))
	r.endTurn(event.TurnOutcomeError, adapterkit.CodeExited)
}

// stop ends the sidecar with the host: a host.shutdown (now, unless the host already sent its own), stdin closed,
// a bounded wait, then signals.
func (r *run) stop() {
	// The user's shell commands and what finished ones left running end with the host; their goroutines are gone
	// before Run returns.
	r.shells.killAll()
	defer r.shells.wg.Wait()
	// The background tasks go with the sidecar: none runs any more.
	defer r.endTasks()
	p := r.p
	if p == nil {
		return
	}
	if !p.shutdown {
		if c, err := event.NewCommand("host-stop", r.a.cfg.Session.ID, event.CmdHostShutdown,
			event.HostShutdown{Reason: event.ShutdownReasonStop}); err == nil {
			p.write(c)
		}
	}
	p.closeIn()
	discard := func(event.EventDraft) {}
	if !p.waitFor(r.a.cfg.ShutdownWait, discard) {
		r.a.cfg.Log.Warn("sidecar did not stop in time, terminating")
		_ = p.cmd.Process.Signal(syscall.SIGTERM)
		if !p.waitFor(r.a.cfg.KillWait, discard) {
			p.kill()
		}
	}
	p.reap(r.a.cfg.KillWait, discard)
	r.p = nil
}

// spawn starts a sidecar and queues its start line.
func (a *Adapter) spawn() (*proc, error) {
	st := a.cfg.State()
	a.seq++
	id := "sidecar-start-" + strconv.FormatInt(a.cfg.Now().UnixNano(), 36) + "-" + strconv.Itoa(a.seq)
	spec := NewStartSpec(a.cfg.Session, st)
	line, err := StartLine(id, spec)
	if err != nil {
		return nil, err
	}
	argv := a.cfg.Argv
	if a.cfg.RecordPath != "" {
		argv = append(append([]string{}, argv...), "--record", a.cfg.RecordPath)
	}
	if len(argv) == 0 {
		return nil, errors.New("no sidecar command")
	}
	// The command is the host's own configuration (layout.NodeBin and the release's sidecar), never input.
	cmd := exec.Command(argv[0], argv[1:]...) //nolint:gosec // see above
	cmd.Dir, cmd.Env = a.cfg.Dir, a.cfg.Env
	if cmd.Env == nil {
		cmd.Env = []string{} // never the host's own environment
	}
	// Its own process group: a kill reaches Claude Code and what it runs, not only node.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// Files, not exec's copying pipes: Wait then returns when the sidecar exits even if a process it started still
	// holds its stdout or stderr. Every end opened is closed on every error path.
	var opened []*os.File
	closeAll := func() {
		for _, f := range opened {
			_ = f.Close()
		}
	}
	var pairs [3][2]*os.File // stdin, stdout, stderr: read end, write end
	for i := range pairs {
		r, w, err := a.pipe()
		if err != nil {
			closeAll()
			return nil, err
		}
		pairs[i] = [2]*os.File{r, w}
		opened = append(opened, r, w)
	}
	inR, inW, outR, outW, errR, errW := pairs[0][0], pairs[0][1], pairs[1][0], pairs[1][1], pairs[2][0], pairs[2][1]
	cmd.Stdin, cmd.Stdout, cmd.Stderr = inR, outW, errW
	if err := cmd.Start(); err != nil {
		closeAll()
		return nil, err
	}
	// The child's ends are its own now.
	_ = inR.Close()
	_ = outW.Close()
	_ = errW.Close()
	stdin := inW
	a.cfg.Log.Info("sidecar started", "pid", cmd.Process.Pid, "resume", st.Resume, "record", a.cfg.RecordPath != "",
		"fork_of", spec.ForkOf, "role", startRole(spec, a.cfg.Session), "cache_cold", st.CacheCold)
	p := &proc{cmd: cmd, stdin: stdin, stdout: outR, stderr: errR, startID: id, session: a.cfg.Session.ID, drafts: make(chan event.EventDraft, 64),
		exited: make(chan struct{}), quit: make(chan struct{}), inWake: make(chan struct{}, 1),
		stderrDone: make(chan struct{}), tailWait: a.cfg.StderrTailWait, log: a.cfg.Log}
	p.queue = append(p.queue, line)
	go p.writeLoop()
	go p.readLoop()
	go func() {
		logStderr(errR, a.cfg.StderrCap, a.maskStderr, a.cfg.Log)
		close(p.stderrDone)
	}()
	go func() {
		p.waitErr = cmd.Wait()
		close(p.exited)
		// Its last words may still be in the pipe: the reader reads them to the end (reap bounds that and closes the
		// read end when a process it started holds the pipe); then the read end is closed on every path.
		<-p.stderrDone
		_ = errR.Close()
	}()
	return p, nil
}

// proc is one running sidecar.
type proc struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout *os.File
	stderr *os.File // read end; reap closes it when a process the sidecar started holds the pipe
	// tailWait bounds reap's wait for the stderr reader (Config.StderrTailWait).
	tailWait time.Duration
	startID  string
	session  string
	log      *slog.Logger
	// shutdown: a host.shutdown went to it.
	shutdown bool
	drafts   chan event.EventDraft // closed at the end of stdout
	exited   chan struct{}         // closed once it exited; waitErr is set then
	waitErr  error
	// stderrDone is closed once the stderr reader returned (EOF, or the read end closed).
	stderrDone chan struct{}
	quit       chan struct{} // closed when nobody takes drafts any more
	quitOnce   sync.Once
	killOnce   sync.Once

	mu      sync.Mutex
	queue   [][]byte
	closing bool
	inWake  chan struct{}
}

// gone reports whether the sidecar exited.
func (p *proc) gone() bool {
	select {
	case <-p.exited:
		return true
	default:
		return false
	}
}

// write queues a command for stdin; it never blocks.
func (p *proc) write(c event.Command) {
	b, err := json.Marshal(c)
	if err != nil {
		return
	}
	p.mu.Lock()
	if !p.closing {
		p.queue = append(p.queue, append(b, '\n'))
	}
	p.mu.Unlock()
	p.signal()
}

func (p *proc) closeIn() {
	p.mu.Lock()
	p.closing = true
	p.mu.Unlock()
	p.signal()
}

func (p *proc) signal() {
	select {
	case p.inWake <- struct{}{}:
	default:
	}
}

// writeLoop writes queued lines to stdin in order; a broken pipe ends the sidecar (it is gone or deaf).
func (p *proc) writeLoop() {
	defer func() { _ = p.stdin.Close() }()
	for {
		p.mu.Lock()
		q, closing := p.queue, p.closing
		p.queue = nil
		p.mu.Unlock()
		for _, line := range q {
			if _, err := p.stdin.Write(line); err != nil {
				p.log.Warn("sidecar stdin broken", logging.Err(err))
				p.kill()
				return
			}
		}
		if closing && len(q) == 0 {
			_ = p.stdin.Close()
			return
		}
		if len(q) > 0 {
			continue
		}
		select {
		case <-p.inWake:
		case <-p.exited:
			return
		}
	}
}

// readLoop turns stdout lines into drafts. A line that is no draft of a contract kind, or too long, is refused and
// journalled without its content: it never reaches the log.
func (p *proc) readLoop() {
	defer close(p.drafts)
	err := readLines(p.stdout, event.MaxLine, func(line []byte) {
		if len(line) == 0 {
			return
		}
		d, why := parseDraft(line)
		if why != "" {
			p.log.Warn("sidecar draft refused", "reason", why, "kind", short(string(d.Kind)), "size_bytes", len(line))
			if d = p.refused(d); d.Kind == "" {
				return
			}
		}
		select {
		case p.drafts <- d:
		case <-p.quit:
		}
	}, func(n int) {
		p.log.Warn("sidecar draft refused", "reason", "too_long", "size_bytes", n)
	})
	if err != nil && !errors.Is(err, os.ErrClosed) {
		p.log.Warn("sidecar stdout broken", logging.Err(err))
	}
	_ = p.stdout.Close()
}

// refused handles a refused draft whose loss would leave the session waiting: an unreadable turn.ended still ends
// the turn (error, errorCode adapter, as the host fails one it cannot read), and a request the owner can never see
// is answered no, as the host answers requests it cannot show. Anything else is dropped (zero draft).
func (p *proc) refused(d event.EventDraft) event.EventDraft {
	var req struct {
		RequestID string `json:"requestId"`
	}
	_ = json.Unmarshal(d.Data, &req)
	switch d.Kind {
	case event.KindTurnEnded:
		return adapterkit.TurnEnded(event.TurnOutcomeError, adapterkit.CodeStart)
	case event.KindPermissionRequested, event.KindQuestionAsked, event.KindPlanProposed:
		if c, err := adapterkit.Refusal(p.session, d.Kind, req.RequestID); err == nil && req.RequestID != "" {
			p.write(c)
		}
	}
	return event.EventDraft{}
}

func short(s string) string {
	if len(s) > 64 {
		return s[:64]
	}
	return s
}

// kill ends the sidecar's whole process group and stops reading it.
func (p *proc) kill() {
	p.killOnce.Do(func() {
		select {
		case <-p.exited:
			return // reaped: its group id may belong to someone else by now
		default:
		}
		if p.cmd.Process != nil {
			_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
			_ = p.cmd.Process.Kill()
		}
	})
}

// waitFor passes drafts on until the sidecar exited, at most d; false when it did not.
func (p *proc) waitFor(d time.Duration, forward func(event.EventDraft)) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	drafts := (<-chan event.EventDraft)(p.drafts)
	for {
		select {
		case <-p.exited:
			return true
		case dr, ok := <-drafts:
			if !ok {
				drafts = nil
				continue
			}
			forward(dr)
		case <-t.C:
			return false
		}
	}
}

// reap passes on the rest of the output and returns once the sidecar exited, its stdout ended and its stderr reader
// returned; after wait it kills the group and closes stdout (a process it started may hold the pipe open). Then it
// waits for the stderr reader at most the tail wait; past that (a process it started holds stderr open) it kills the
// group, closes the read end and waits for the reader once more, at most the tail wait again (a reader stuck in a
// blocked log sink must not hang a stop or the Run loop). Its last stderr lines are thus journalled before a stop
// or a turn's end returns, even when the host exits right after.
func (p *proc) reap(wait time.Duration, forward func(event.EventDraft)) {
	defer p.quitOnce.Do(func() { close(p.quit) })
	t := time.NewTimer(wait)
	defer t.Stop()
	drafts := (<-chan event.EventDraft)(p.drafts)
	exited := (<-chan struct{})(p.exited)
	for drafts != nil || exited != nil {
		select {
		case d, ok := <-drafts:
			if !ok {
				drafts = nil
				continue
			}
			forward(d)
		case <-exited:
			exited = nil
		case <-t.C:
			p.kill()
			if exited == nil {
				// It exited, yet its stdout is still open: a process of its group holds it, so the group exists
				// and its id is still its own.
				_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
			}
			_ = p.stdout.Close()
		}
	}
	st := time.NewTimer(p.tailWait)
	defer st.Stop()
	select {
	case <-p.stderrDone:
		return
	case <-st.C:
	}
	p.log.Warn("sidecar stderr still open, closed", "wait", p.tailWait)
	// It exited, yet its stderr is still open: a process of its group holds it, so the group exists and its id is
	// still its own.
	_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
	_ = p.stderr.Close()
	st.Reset(p.tailWait)
	select {
	case <-p.stderrDone:
	case <-st.C:
	}
}

func (p *proc) exitText() string {
	var ee *exec.ExitError
	switch {
	case p.waitErr == nil:
		return "0"
	case errors.As(p.waitErr, &ee):
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return "signal " + ws.Signal().String()
		}
		return strconv.Itoa(ee.ExitCode())
	}
	return fmt.Sprint(p.waitErr)
}
