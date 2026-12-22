package adapterkit

import (
	"slices"
	"unicode/utf8"

	"github.com/trick77/flow/internal/event"
)

// Clip bounds of the task payloads, in runes. The task fields are typed strings, not raw values, so no byte cap
// (Cap) holds them: an agent's title or summary can be a whole prompt or a whole report, and every task.updated
// would carry it again. A title, a name and an activity line are one line in the UI; a summary is a short report.
const (
	MaxTaskText    = 500
	MaxTaskSummary = 4000
)

// MaxTaskSummarySize bounds a summary once more, in the bytes it takes as JSON (jsonSize). The sidecar needs the bound:
// a task message over Cap as JSON never reaches the table, and at this size one fits with its other fields. The table
// has it too, so that a summary reads the same whatever the provider.
const MaxTaskSummarySize = 12000

// MaxEndedTasks bounds the ended tasks kept to refuse a late report of their run and to revive them on a newer
// run: a session can run tasks for days. The oldest end goes first; a task evicted is unknown again.
const MaxEndedTasks = 256

// TaskStart is a run's start as the agent reported it.
type TaskStart struct {
	ID, Run, ParentTool string // Run: the agent's run id, "" when it has none
	// Kind: "" when the agent did not say (a held task keeps its kind, Output and Name, a new task is an agent).
	Kind        event.TaskKind
	Title, Name string
	// Background: nil when the agent did not say (the held task's flag, false for a new task), else that value,
	// also false for a newer run of a task that ran in the background.
	Background     *bool
	Ambient        bool
	Output, NoStop bool
}

// TaskPatch is a change to a task: only set fields change.
type TaskPatch struct {
	ID, Run, ParentTool string
	Title, Summary      string
	Background          bool               // true: moved to the background
	Ambient             bool               // true: turned out to be housekeeping
	State               event.TaskRunState // "" = unchanged
	Usage               *event.TaskUsage
	Activity            *event.TaskActivity
}

// TaskEnd is a run's end as the agent reported it.
type TaskEnd struct {
	ID, Run, ParentTool string
	Status              event.TaskEndStatus
	Summary             string
	Ambient             bool // true: turned out to be housekeeping, a task.updated ahead of the end
	Usage               *event.TaskUsage
	Exit                int
}

// RunningTask is a task without an end: its id and the call that started it.
type RunningTask struct{ ID, ParentTool string }

// Tasks is the table of an agent's tasks: it takes the agent's task reports as neutral facts, decides which run
// counts, and returns the task.* drafts to log. A report of an older run than the one held is late and changes
// nothing; a patch or an end of a newer run runs the task again (task.started with resumed, which only marks a
// run the table revived itself); a start of a held task is a plain task.started (the reader places a started run
// by its own rule) that keeps the task in the background if it was and the start does not say otherwise; an ended
// run gets no second end. A report that names a call makes it the task's call, later reports without one go there;
// a task held without a run adopts the first run a patch or an end names. ok false
// from Start, Patch or End means the table does not know what to do with the report (an unknown task, a value
// outside the contract): the caller passes the agent's own message on unchanged. ok true with no drafts: handled,
// nothing to log.
//
// The zero value is ready. Not safe for concurrent use: each adapter calls it from its one loop.
type Tasks struct {
	byID map[string]*heldTask
	// live: ids without an end, in start order (a run again goes to the back).
	live []string
	// ended: ids whose run ended, oldest end first, at most MaxEndedTasks.
	ended []string
}

// heldTask is a task as its start, patches and end left it.
type heldTask struct {
	run, parentTool     string
	kind                event.TaskKind
	title, name         string
	background, ambient bool
	output, noStop      bool
	paused, ended       bool
	summary             string
	usage               *event.TaskUsage
	activity            *event.TaskActivity
}

// Start takes a run's start. For a task already held (a newer run, or a restart without run ids) the run's facts
// come from this start, except Background when the start leaves it out (the held flag), the call when the start names
// none (the held one), and kind, Output and Name when it does not say the kind (the held ones). The draft carries no
// resumed.
func (t *Tasks) Start(s TaskStart) (ds []event.EventDraft, ok bool) {
	if s.ID == "" || s.Kind != "" && !slices.Contains(event.TaskKindValues, s.Kind) {
		return nil, false
	}
	background, parentTool := false, s.ParentTool
	if h := t.byID[s.ID]; h != nil {
		if older(s.Run, h.run) {
			return nil, true
		}
		// The same run started again: while it runs a duplicate, once it ended a late report of that run.
		if s.Run == h.run && (!h.ended || s.Run != "") {
			return nil, true
		}
		// A further run of a background task runs in the background too unless the start says otherwise: the
		// agent's new start may leave the flag out, and the count must not drop for it.
		background = h.background
		if parentTool == "" {
			parentTool = h.parentTool
		}
		if s.Kind == "" {
			s.Kind, s.Output, s.Name = h.kind, h.output, h.name
		}
	}
	if s.Kind == "" {
		s.Kind = event.TaskKindAgent
	}
	if s.Background != nil {
		background = *s.Background
	}
	h := &heldTask{run: s.Run, parentTool: parentTool, kind: s.Kind,
		title: clipRunes(s.Title, MaxTaskText), name: clipRunes(s.Name, MaxTaskText),
		background: background, ambient: s.Ambient, output: s.Output, noStop: s.NoStop}
	t.hold(s.ID, h)
	return []event.EventDraft{t.started(s.ID, h, false)}, true
}

// Patch takes a change to a task.
func (t *Tasks) Patch(p TaskPatch) (ds []event.EventDraft, ok bool) {
	if p.State != "" && !slices.Contains(event.TaskRunStateValues, p.State) {
		return nil, false
	}
	h := t.byID[p.ID]
	if h == nil {
		return nil, false
	}
	if older(p.Run, h.run) {
		return nil, true
	}
	h.take(p.Run, p.ParentTool)
	if newer(p.Run, h.run) {
		ds = append(ds, t.revive(p.ID, h, p.Run))
	} else if h.ended {
		if d, ok := t.more(p.ID, h, p.Ambient, p.Summary, p.Usage); ok {
			ds = append(ds, d)
		}
		return ds, true
	}
	u := event.TaskUpdated{TaskID: p.ID}
	changed := false
	if title := clipRunes(p.Title, MaxTaskText); title != "" && title != h.title {
		h.title, u.Title, changed = title, title, true
	}
	if p.Background && !h.background {
		h.background, u.Background, changed = true, true, true
	}
	if p.Ambient && !h.ambient {
		h.ambient, u.Ambient, changed = true, true, true
	}
	if p.State != "" && (p.State == event.TaskRunStatePaused) != h.paused {
		h.paused, u.State, changed = p.State == event.TaskRunStatePaused, p.State, true
	}
	if summary := clipSummary(p.Summary); summary != "" && summary != h.summary {
		h.summary, u.Summary, changed = summary, summary, true
	}
	if usage := newUsage(p.Usage, h.usage); usage != nil {
		h.usage, u.Usage, changed = usage, usage, true
	}
	if a := newActivity(p.Activity, h.activity); a != nil {
		h.activity, u.Activity, changed = a, a, true
	}
	if changed {
		ds = append(ds, taskDraft(event.KindTaskUpdated, u, h.parentTool))
	}
	return ds, true
}

// End takes a run's end.
func (t *Tasks) End(e TaskEnd) (ds []event.EventDraft, ok bool) {
	if !slices.Contains(event.TaskEndStatusValues, e.Status) {
		return nil, false
	}
	h := t.byID[e.ID]
	if h == nil {
		return nil, false
	}
	if older(e.Run, h.run) {
		return nil, true
	}
	h.take(e.Run, e.ParentTool)
	if newer(e.Run, h.run) {
		ds = append(ds, t.revive(e.ID, h, e.Run))
	} else if h.ended {
		if d, ok := t.more(e.ID, h, e.Ambient, e.Summary, e.Usage); ok {
			ds = append(ds, d)
		}
		return ds, true
	}
	if e.Ambient && !h.ambient {
		h.ambient = true
		ds = append(ds, taskDraft(event.KindTaskUpdated, event.TaskUpdated{TaskID: e.ID, Ambient: true}, h.parentTool))
	}
	d := event.TaskEnded{TaskID: e.ID, Status: e.Status, Summary: clipSummary(e.Summary)}
	if d.Summary != "" {
		h.summary = d.Summary
	}
	if !zeroUsage(e.Usage) {
		u := *e.Usage
		d.Usage, h.usage = &u, &u
	}
	if e.Exit != 0 {
		d.Exit = e.Exit
	}
	ds = append(ds, taskDraft(event.KindTaskEnded, d, h.parentTool))
	t.end(e.ID, h)
	return ds, true
}

// Count is the number of running background tasks: background, not ambient, not paused, no end yet.
func (t *Tasks) Count() int {
	n := 0
	for _, id := range t.live {
		if h := t.byID[id]; h.background && !h.ambient && !h.paused {
			n++
		}
	}
	return n
}

// Running lists the tasks that are not ambient and have no end yet, paused ones included, in start order.
func (t *Tasks) Running() []RunningTask {
	var out []RunningTask
	for _, id := range t.live {
		if h := t.byID[id]; !h.ambient {
			out = append(out, RunningTask{ID: id, ParentTool: h.parentTool})
		}
	}
	return out
}

// Known says whether id was started and is still held: running, or among the kept ends.
func (t *Tasks) Known(id string) bool {
	return t.byID[id] != nil
}

// Live says whether id was started and has not ended, an ambient or paused task included.
func (t *Tasks) Live(id string) bool {
	h := t.byID[id]
	return h != nil && !h.ended
}

// Reset forgets every task: the agent's process is gone.
func (t *Tasks) Reset() {
	*t = Tasks{}
}

// hold files h as id's running task, at the back of the start order.
func (t *Tasks) hold(id string, h *heldTask) {
	if t.byID == nil {
		t.byID = map[string]*heldTask{}
	}
	t.byID[id] = h
	t.live = slices.DeleteFunc(t.live, func(x string) bool { return x == id })
	t.ended = slices.DeleteFunc(t.ended, func(x string) bool { return x == id })
	t.live = append(t.live, id)
}

// end files id's task as ended, evicting the oldest end beyond MaxEndedTasks.
func (t *Tasks) end(id string, h *heldTask) {
	h.ended, h.paused = true, false
	t.live = slices.DeleteFunc(t.live, func(x string) bool { return x == id })
	t.ended = append(t.ended, id)
	if len(t.ended) > MaxEndedTasks {
		delete(t.byID, t.ended[0])
		t.ended = slices.Delete(t.ended, 0, 1)
	}
}

// revive runs id's task again as run: the held facts stay, what the last run reported goes.
func (t *Tasks) revive(id string, h *heldTask, run string) event.EventDraft {
	h.run, h.ended, h.paused = run, false, false
	h.summary, h.usage, h.activity = "", nil, nil
	t.hold(id, h)
	return t.started(id, h, true)
}

// more is what a report on a run that ended adds: ambient, summary and usage when they are new, as a task.updated.
func (t *Tasks) more(id string, h *heldTask, ambient bool, summary string, usage *event.TaskUsage) (event.EventDraft,
	bool) {
	u := event.TaskUpdated{TaskID: id}
	changed := false
	if ambient && !h.ambient {
		h.ambient, u.Ambient, changed = true, true, true
	}
	if s := clipSummary(summary); s != "" && s != h.summary {
		h.summary, u.Summary, changed = s, s, true
	}
	if nu := newUsage(usage, h.usage); nu != nil {
		h.usage, u.Usage, changed = nu, nu, true
	}
	if !changed {
		return event.EventDraft{}, false
	}
	return taskDraft(event.KindTaskUpdated, u, h.parentTool), true
}

func (t *Tasks) started(id string, h *heldTask, resumed bool) event.EventDraft {
	return taskDraft(event.KindTaskStarted, event.TaskStarted{TaskID: id, Kind: h.kind, Background: h.background,
		Output: h.output, Title: h.title, Name: h.name, Ambient: h.ambient, Resumed: resumed, NoStop: h.noStop},
		h.parentTool)
}

func taskDraft(kind event.EventKind, payload any, parentTool string) event.EventDraft {
	d := Draft(kind, payload)
	d.ParentTool = parentTool
	return d
}

// take files what a patch or an end of a run that is not older says about the task: the call it names becomes the
// task's call, and a task held without a run adopts the run it names.
func (h *heldTask) take(run, parentTool string) {
	if parentTool != "" {
		h.parentTool = parentTool
	}
	if h.run == "" {
		h.run = run
	}
}

// older: run is an earlier run than held; without a run on either side nothing is older.
func older(run, held string) bool { return run != "" && held != "" && run < held }

// newer: run is a later run than held; without a run on either side nothing is newer.
func newer(run, held string) bool { return run != "" && held != "" && run > held }

func zeroUsage(u *event.TaskUsage) bool { return u == nil || *u == event.TaskUsage{} }

// newUsage is a copy of u when it says something and differs from held, else nil.
func newUsage(u, held *event.TaskUsage) *event.TaskUsage {
	if zeroUsage(u) || (held != nil && *u == *held) {
		return nil
	}
	c := *u
	return &c
}

// newActivity is a clipped copy of a when it says something and differs from held, else nil.
func newActivity(a, held *event.TaskActivity) *event.TaskActivity {
	if a == nil {
		return nil
	}
	c := event.TaskActivity{Tool: clipRunes(a.Tool, MaxTaskText), Text: clipRunes(a.Text, MaxTaskText)}
	if c == (event.TaskActivity{}) || (held != nil && c == *held) {
		return nil
	}
	return &c
}

// clipSummary is s cut to its first MaxTaskSummary runes, and to the first MaxTaskSummarySize bytes of JSON.
func clipSummary(s string) string {
	s = clipRunes(s, MaxTaskSummary)
	size := 0
	for i, r := range s {
		if size += jsonSize(r); size > MaxTaskSummarySize {
			return s[:i]
		}
	}
	return s
}

// jsonSize is what r takes in a JSON string, the larger of Go's and the sidecar's encoding where they differ: Go
// escapes <, >, & and U+2028/9. U+FFFD counts as the escape the sidecar writes for the lone surrogate Go reads as it.
func jsonSize(r rune) int {
	switch r {
	case '"', '\\', '\b', '\t', '\n', '\f', '\r':
		return 2
	case '<', '>', '&', 0x2028, 0x2029, utf8.RuneError:
		return 6
	}
	if r < ' ' {
		return 6
	}
	return utf8.RuneLen(r)
}

// clipRunes is s cut to its first n runes.
func clipRunes(s string, n int) string {
	i := 0
	for j := range s {
		if i == n {
			return s[:j]
		}
		i++
	}
	return s
}
