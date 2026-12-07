package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/hostproto"
)

// Stop bounds. The sidecar's immediate shutdown interrupts a running turn and waits up to its own grace
// (sidecar/src/session.ts interruptGraceMs, 30 s) for the turn to end before it closes Claude Code, and its SIGTERM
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
	return &Adapter{cfg: cfg, q: adapterkit.NewQueue(), pipe: os.Pipe}
}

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
	// tasks are the sidecar's live background tasks, read from the passthrough drafts as the sidecar reads Claude
	// Code's messages: a sidecar process that dies takes them along and reports none of their ends, so ended does.
	tasks tasks
	// background is the last count of running background tasks sent to the host (session.background).
	background int
	// shells are the user's bash-mode commands (shell.go): they run beside the sidecar, not in it.
	shells shells
	// sentShell is the bash-mode context the turn's message.send carried, until the sidecar shows Claude Code took
	// it; a message that never ran gives it back.
	sentShell shellCtx
}

// task is one background task of Claude Code's: its run, the call that started it (the UI shows the task on that
// call's row) and whether it is ambient (a watcher, housekeeping: no run to end, no stop for it).
type task struct {
	id, runID, toolUseID string
	ambient              bool
}

// tasks follows the background tasks as session.ts trackTask does: each system/background_tasks_changed lists every
// live task and replaces the last list; system/task_started adds what the list does not say; a
// system/task_notification ends a task, while the list may still hold it for a while.
type tasks struct {
	live []task
	// starts: per task id what its task_started said.
	starts map[string]task
	// ended: tasks whose own end came while the list still holds them; an id leaves with the task's last entry.
	ended map[string]bool
	// runs: per task id how its messages stand, for count (the UI fold's taskRuns, ui/src/timeline/fold.ts).
	runs map[string]*taskRun
	// done: the tasks whose run ended, by task id, kept only to refuse late messages of that run; doneOrder is their
	// ids, oldest end first, at most maxDone.
	done      map[string]*taskRun
	doneOrder []string
	// output, when set, takes a task's output file as its task_notification names it (Adapter.noteOutput).
	output func(id, file string)
}

// taskRun is one task as its start, patches and end left it.
type taskRun struct {
	runID         string
	background    bool
	ambient, skip bool
	shown         bool
	// status: an end (completed, failed, stopped) or paused; "" while it runs.
	status string
}

// workflowTask is the task type of a Workflow script: it always runs in the background, also when its task_started
// does not say so.
const workflowTask = "local_workflow"

// taskMessage is the part of a passthrough's raw Claude Code message the task tracking reads.
type taskMessage struct {
	TaskID         string            `json:"task_id"`
	RunID          string            `json:"run_id"`
	ToolUseID      string            `json:"tool_use_id"`
	Ambient        bool              `json:"ambient"`
	SkipTranscript bool              `json:"skip_transcript"`
	Tasks          []json.RawMessage `json:"tasks"`
	IsBackgrounded *bool             `json:"is_backgrounded"`
	TaskType       string            `json:"task_type"`
	Status         string            `json:"status"`
	Patch          json.RawMessage   `json:"patch"`
	OutputFile     string            `json:"output_file"`
}

// taskPatch is the part of a task_updated patch the count reads.
type taskPatch struct {
	Status         *string `json:"status"`
	IsBackgrounded *bool   `json:"is_backgrounded"`
}

// taskEnds are task_notification's end states; patchStatuses maps task_updated's patch statuses to them ("" runs).
var (
	taskEnds      = map[string]bool{"completed": true, "failed": true, "stopped": true}
	patchStatuses = map[string]string{"pending": "", "running": "", "completed": "completed", "failed": "failed",
		"killed": "stopped", "paused": "paused"}
)

// see takes one draft on its way to the host.
func (ts *tasks) see(d event.EventDraft) {
	if d.Kind != event.KindProviderPassthrough {
		return
	}
	var p event.ProviderPassthrough
	if json.Unmarshal(d.Data, &p) != nil || p.RawTruncated {
		return
	}
	var m taskMessage
	if json.Unmarshal(p.Raw, &m) != nil {
		return
	}
	ts.follow(p.Name, m)
	switch p.Name {
	case "system/background_tasks_changed":
		ts.live = ts.live[:0]
		for _, raw := range m.Tasks {
			var e taskMessage
			if json.Unmarshal(raw, &e) != nil || e.TaskID == "" {
				continue
			}
			ts.live = append(ts.live, task{id: e.TaskID, runID: e.RunID, ambient: e.Ambient})
		}
		for id := range ts.ended {
			if !ts.listed(id) {
				delete(ts.ended, id)
			}
		}
	case "system/task_started":
		if m.TaskID == "" {
			return
		}
		if ts.starts == nil {
			ts.starts = map[string]task{}
		}
		// As the UI reads it: skip_transcript is ambient too.
		ts.starts[m.TaskID] = task{toolUseID: m.ToolUseID, ambient: m.Ambient || m.SkipTranscript}
	case "system/task_notification":
		if m.TaskID == "" {
			return
		}
		if m.OutputFile != "" && ts.output != nil {
			ts.output(m.TaskID, m.OutputFile)
		}
		delete(ts.starts, m.TaskID)
		if ts.listed(m.TaskID) {
			if ts.ended == nil {
				ts.ended = map[string]bool{}
			}
			ts.ended[m.TaskID] = true
		}
	}
}

// follow applies a task message to the task's run as the UI fold does (taskMessage, foldTask): a message of an
// earlier run than the one known is late and changes nothing; a new run runs again; a patch of an unknown task is
// dropped; a message the fold would not read as a task message changes nothing either.
func (ts *tasks) follow(name string, m taskMessage) {
	if m.TaskID == "" {
		return
	}
	var background *bool
	status, hasStatus := "", false
	switch name {
	case "system/task_started":
		background = m.IsBackgrounded
		if background == nil && m.TaskType == workflowTask {
			t := true
			background = &t
		}
		hasStatus = true
	case "system/task_notification":
		if !taskEnds[m.Status] {
			return
		}
		status, hasStatus = m.Status, true
	case "system/task_updated":
		var pt taskPatch
		if len(m.Patch) == 0 || m.Patch[0] != '{' || json.Unmarshal(m.Patch, &pt) != nil {
			return
		}
		if pt.Status != nil {
			s, ok := patchStatuses[*pt.Status]
			if !ok {
				return
			}
			status, hasStatus = s, true
		}
		background = pt.IsBackgrounded
	case "system/task_progress":
	default:
		return
	}
	patch := name == "system/task_updated" || name == "system/task_progress"
	r := ts.runs[m.TaskID]
	if r == nil {
		// An ended task runs again only with a newer run: a late message of the run that ended never reopens it.
		if d := ts.done[m.TaskID]; d != nil {
			if m.RunID == "" || m.RunID <= d.runID {
				return
			}
			r = d
		}
	}
	if r != nil && r.runID != "" && m.RunID != "" && m.RunID < r.runID {
		return
	}
	if r == nil {
		if patch {
			return
		}
		r = &taskRun{}
	}
	defer ts.place(m.TaskID, r)
	rerun := r.runID != "" && m.RunID != "" && m.RunID != r.runID
	if m.RunID != "" {
		r.runID = m.RunID
	}
	ambient := m.Ambient || m.SkipTranscript
	if name == "system/task_started" {
		r.skip, r.ambient = m.SkipTranscript, ambient
	} else if !m.SkipTranscript || !r.shown {
		r.skip = r.skip || m.SkipTranscript
		r.ambient = r.ambient || ambient
	}
	if background != nil {
		r.background = *background
	}
	if r.skip && !r.shown {
		return
	}
	r.shown = true
	if rerun {
		r.status = ""
	}
	if hasStatus {
		r.status = status
	}
}

// maxDone bounds the ended tasks kept to refuse their late messages: a session can run tasks for days.
const maxDone = 256

// place files a task by its status: runs while it runs or is paused, done once it ended, at most maxDone of those
// (the oldest end goes first).
func (ts *tasks) place(id string, r *taskRun) {
	if r.status == "" || r.status == "paused" {
		if ts.done[id] != nil {
			delete(ts.done, id)
			ts.doneOrder = slices.DeleteFunc(ts.doneOrder, func(x string) bool { return x == id })
		}
		if ts.runs == nil {
			ts.runs = map[string]*taskRun{}
		}
		ts.runs[id] = r
		return
	}
	delete(ts.runs, id)
	if ts.done == nil {
		ts.done = map[string]*taskRun{}
	}
	if ts.done[id] == nil {
		ts.doneOrder = append(ts.doneOrder, id)
	}
	ts.done[id] = r
	if len(ts.doneOrder) > maxDone {
		delete(ts.done, ts.doneOrder[0])
		ts.doneOrder = slices.Delete(ts.doneOrder, 0, 1)
	}
}

// count is the number of running background tasks: background, not ambient, no end (and not paused).
func (ts *tasks) count() int {
	n := 0
	for _, r := range ts.runs {
		if r.background && !r.ambient && r.status == "" {
			n++
		}
	}
	return n
}

func (ts *tasks) listed(id string) bool {
	for _, t := range ts.live {
		if t.id == id {
			return true
		}
	}
	return false
}

// unreported takes the live tasks that still owe an end and that are work, and forgets all of them.
func (ts *tasks) unreported() []task {
	var out []task
	for _, t := range ts.live {
		s := ts.starts[t.id]
		if ts.ended[t.id] || t.ambient || s.ambient {
			continue
		}
		t.toolUseID = s.toolUseID
		out = append(out, t)
	}
	*ts = tasks{output: ts.output}
	return out
}

// taskStopped is the end of a task that died with its process, in the shape the sidecar gives the ends it writes
// for the tasks of a query that ended (session.ts consume): a system/task_notification passthrough, stopped, marked
// synthetic, on the row of the call that started the task.
func taskStopped(t task) event.EventDraft {
	raw := struct {
		Type      string `json:"type"`
		Subtype   string `json:"subtype"`
		TaskID    string `json:"task_id"`
		RunID     string `json:"run_id,omitempty"`
		ToolUseID string `json:"tool_use_id,omitempty"`
		Status    string `json:"status"`
		Summary   string `json:"summary"`
		Synthetic bool   `json:"synthetic"`
	}{"system", "task_notification", t.id, t.runID, t.toolUseID, "stopped", "", true}
	b, _ := json.Marshal(raw) // a struct of strings always marshals
	d := adapterkit.Draft(event.KindProviderPassthrough, event.ProviderPassthrough{Provider: event.ProviderClaude,
		Name: "system/task_notification", Raw: b})
	d.ParentTool = t.toolUseID
	return d
}

// Run implements host.Adapter: it relays commands and drafts, restarts the sidecar on the next message after it
// ended, and stops it when ctx ends. It returns only then.
func (a *Adapter) Run(ctx context.Context, out chan<- event.EventDraft) error {
	r := &run{a: a, ctx: ctx, out: out}
	r.tasks.output = a.noteOutput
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
	case event.CmdMessageSend:
		if r.p == nil {
			p, err := r.a.spawn()
			if err != nil {
				r.a.cfg.Log.Error("sidecar did not start", "err", err)
				r.endTurn(event.TurnOutcomeError, adapterkit.CodeStart)
				return
			}
			r.p = p
		}
		r.turn, r.interrupted, r.provider = true, false, false
		// What the user ran in bash mode since the last message goes to Claude Code ahead of this one; the log
		// keeps the message as the user wrote it.
		c = r.withShellContext(c)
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
		// A shutdown when idle waits for the user's shell commands as for the turn (the host stops once they
		// ended), not for what finished ones left running; stop() ends whatever still runs when the host goes.
		var p event.HostShutdown
		if json.Unmarshal(c.Data, &p) != nil || !p.WhenIdle {
			r.shells.killAll()
		}
		if r.p != nil {
			r.p.shutdown = true
		}
	}
	// Without a sidecar there is nothing to tell: no turn runs, and settings go into the next start line.
	if r.p != nil {
		r.p.write(c)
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
	case event.KindTurnStarted:
		// The sidecar announces a turn Claude Code began by itself; with a turn open the host drops the
		// announcement, and so does this state.
		if !r.turn {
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
	}
	r.tasks.see(d)
	if r.send(d) {
		r.syncBackground()
	}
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
	if n := r.tasks.count(); n != r.background {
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
	// The sidecar died before Claude Code showed it took the message: its bash-mode context goes with the next one.
	r.sentShellLost()
	r.a.cfg.Log.Warn("sidecar ended", "exit", p.exitText(), "turnOpen", r.turn)
	// The background tasks went with the process. A sidecar that ended its query cleanly reported them itself, and
	// those ends passed above; the rest get theirs here, or the UI shows them running with nothing behind them.
	// Before the turn's end, so they land inside a turn still open, as the sidecar's own do.
	for _, t := range r.tasks.unreported() {
		r.forward(taskStopped(t))
	}
	r.syncBackground() // none runs any more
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
	defer func() {
		r.tasks = tasks{output: r.tasks.output}
		r.syncBackground()
	}()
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
	line, err := StartLine(id, NewStartSpec(a.cfg.Session, st))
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
	a.cfg.Log.Info("sidecar started", "pid", cmd.Process.Pid, "resume", st.Resume, "record", a.cfg.RecordPath != "")
	p := &proc{cmd: cmd, stdin: stdin, stdout: outR, stderr: errR, startID: id, session: a.cfg.Session.ID, drafts: make(chan event.EventDraft, 64),
		exited: make(chan struct{}), quit: make(chan struct{}), inWake: make(chan struct{}, 1),
		stderrDone: make(chan struct{}), tailWait: a.cfg.StderrTailWait, log: a.cfg.Log}
	p.queue = append(p.queue, line)
	go p.writeLoop()
	go p.readLoop()
	go func() {
		logStderr(errR, a.cfg.StderrCap, a.cfg.Log)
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
				p.log.Warn("sidecar stdin broken", "err", err)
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
			p.log.Warn("sidecar draft refused", "reason", why, "kind", short(string(d.Kind)), "bytes", len(line))
			if d = p.refused(d); d.Kind == "" {
				return
			}
		}
		select {
		case p.drafts <- d:
		case <-p.quit:
		}
	}, func(n int) {
		p.log.Warn("sidecar draft refused", "reason", "too_long", "bytes", n)
	})
	if err != nil && !errors.Is(err, os.ErrClosed) {
		p.log.Warn("sidecar stdout", "err", err)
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
