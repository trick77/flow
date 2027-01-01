package schedules

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/trick77/ship/kit/logging"
	"github.com/trick77/toolkit/cron"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/notify"
	"github.com/trick77/flow/internal/projects"
	"github.com/trick77/flow/internal/runs"
	"github.com/trick77/flow/internal/sessions"
	"github.com/trick77/flow/internal/store"
)

// The owner's limits.
const (
	// MaxSchedules is how many schedules there may be.
	MaxSchedules = 50
	// MaxProjects is how many projects one schedule may run in.
	MaxProjects = 100
	// MaxNameLength and MaxPromptLength bound a schedule's name and prompt, in characters.
	MaxNameLength   = 80
	MaxPromptLength = 4000
	// MaxSummaryLength is how many characters of a reported sentence are kept.
	MaxSummaryLength = 500
)

const (
	// DefaultRunsLimit is how many runs Runs lists when asked for none.
	DefaultRunsLimit = 20
	// MaxRunsLimit is the most Runs lists: what Prune keeps.
	MaxRunsLimit = KeepRuns
)

// ErrTooMany means Create found MaxSchedules schedules.
var ErrTooMany = errors.New("schedules: too many schedules")

// ErrNoGate means interval text cannot be read: no helper model is configured.
var ErrNoGate = errors.New("schedules: no helper model reads interval text")

// Sessions is what the schedules need of the sessions area (*sessions.Service is one).
type Sessions interface {
	runs.Sessions
	// CheckSettings checks the settings of the sessions a schedule starts and answers the effort they run at.
	CheckSettings(provider, claudeAuth, model, effort, mode string) (runsAt string, err error)
	// CreateForSchedule makes a target's session, idempotent by the target: its id.
	CreateForSchedule(ctx context.Context, in sessions.ScheduleStart) (string, error)
	// ArchiveUnlessLossIf is ArchiveUnlessLoss once may, asked of the session with its lock held, says yes;
	// sessions.ErrKept for a no, the session untouched.
	ArchiveUnlessLossIf(ctx context.Context, id string, may func(sessions.RunState) bool) error
	// RetitleForSchedule gives name to the schedule's live sessions whose title is still the schedule's.
	RetitleForSchedule(ctx context.Context, scheduleID, name string) error
}

var _ Sessions = (*sessions.Service)(nil)

// Projects is what the schedules need of the projects area (projects.Store is one): projects.ErrNotFound for none.
type Projects interface {
	Get(ctx context.Context, id string) (projects.Project, error)
}

// Service is the schedules area's core: the owner's operations on schedules, and the worker that runs them
// (worker.go).
type Service struct {
	Store    SQL
	Sessions Sessions
	Projects Projects
	// Zone reads the owner profile's time zone, the wall clock a new interval is drawn on; nil or "": UTC.
	Zone func(ctx context.Context) (string, error)
	// Gate reads interval text (helper.Service.ParseSchedule); nil: no helper model, text is refused with ErrNoGate
	// and only a template and cron handed back from an earlier preview can be saved.
	Gate Gate
	// Namer writes a schedule's name from its prompt (helper.Service.ScheduleName), ok false for none; nil: no helper
	// model, a name the owner did not type stays the prompt's first line.
	Namer func(ctx context.Context, scheduleID, prompt string) (name string, ok bool)
	// LeftOpen reads in the sentence an agent reported whether something of its run stayed undone
	// (decisions.RunLeftOpen), with the probability of that; nil: no decision model, nobody reads it.
	LeftOpen func(ctx context.Context, sessionID, projectID, summary string) (open bool, probability float64, err error)
	// Base ends at shutdown, before the database closes: the Namer's and LeftOpen's calls run on it. nil:
	// context.Background.
	Base context.Context
	// Cost is what a session cost so far (usage.SQL.SessionCost), nil when not known; nil: no cost is stored.
	Cost func(ctx context.Context, sessionID string) (*float64, error)
	// Notify sends the note of a finished target (notify.Service.Notify). Must not block. nil: nobody.
	Notify func(notify.Note)
	// Publish is told the id of a schedule after every change its page shows (an edit, a claim, a target's start or
	// end, a report, a disable); Removed the id of a deleted one. They must not block. nil: nobody.
	Publish func(scheduleID string)
	Removed func(scheduleID string)
	// Now is the clock; nil: time.Now.
	Now func() time.Time
	// Rand draws the slots of the intervals read; nil: a fresh one per draw. Used under the service's lock.
	Rand *rand.Rand
	Log  *slog.Logger
	// Tick is how often RunSchedules looks (0: DefaultTick).
	Tick time.Duration
	// Parallel is how many targets may run at once, across all schedules, those whose session waits for the owner
	// not counted (BACKEND_SCHEDULE_PARALLEL; 0: DefaultParallel).
	Parallel int
	// RunMax is how long a target may run, counted from when its session last waited for the owner, before it
	// counts as failed (BACKEND_SCHEDULE_RUN_MAX; 0: DefaultRunMax).
	RunMax time.Duration
	// MaxSpecs is how many spec sessions the agents of one run may start for what they leave open, over all its
	// projects (BACKEND_SCHEDULE_SPECS); 0: none, and no agent is told of them.
	MaxSpecs int

	// working holds RunSchedules started by GoSchedules and the background calls (WaitSchedules waits for them).
	working sync.WaitGroup
	// closing: WaitSchedules began, no background call is started any more. Under mu.
	closing bool
	// loop is when RunSchedules looks, woken before its tick by a run the owner asked for.
	loop runs.Loop
	// prunedAt is the last prune (zero: none yet), owned by the pass.
	prunedAt time.Time

	// mu guards Rand and closing.
	mu sync.Mutex
	// ending lets one run's end happen at a time (the failures count is read, then written); replacing one look at
	// the sessions a later run replaces at a time; titling one syncTitles at a time; editing one Update at a time, from
	// its read of the row to its last write.
	ending, replacing, titling, editing sync.Mutex
}

// TargetView is a target as the page shows it, with what its session says now.
type TargetView struct {
	Target
	// SessionArchived: its session is archived. Waiting: the session of a running target waits for the owner, or for
	// a session it started that does.
	SessionArchived bool
	Waiting         bool
}

// RunView is a run with its targets as the page shows them; Run.Targets is nil.
type RunView struct {
	Run     Run
	Targets []TargetView
}

// View is a schedule as the page shows it.
type View struct {
	Schedule Schedule
	// Summary is the cron in words ("Daily at 07:52"); "" for a stored cron that no longer parses.
	Summary string
	// Running: one of its targets is open.
	Running bool
	// LastRun is its newest run; nil when it never ran.
	LastRun *RunView
	// Unacknowledged counts the targets that failed before they had a session and that the owner has not seen.
	Unacknowledged int
}

// Input is a new schedule. Name "" takes the prompt's first line, then the Namer's name; Mode "" is auto. Template and Cron are both empty
// (Interval is read, Gate) or both those of a preview of Interval (checked, CheckDrawn).
type Input struct {
	Name, Prompt                              string
	ProjectIDs                                []string
	Provider, Model, Effort, ClaudeAuth, Mode string
	Interval, Template, Cron                  string
}

// Patch changes the fields that are set; ProjectIDs nil keeps the projects. Interval, Template and Cron go together
// as in Input: Interval alone is read anew, all three are a preview's. Enabled is the owner's switch, written only
// when set. Name "" hands the name back to Flow (Update).
type Patch struct {
	Name, Prompt                              *string
	ProjectIDs                                []string
	Provider, Model, Effort, ClaudeAuth, Mode *string
	Interval, Template, Cron                  *string
	Enabled                                   *bool
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Service) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

func (s *Service) publish(scheduleID string) {
	if s.Publish != nil {
		s.Publish(scheduleID)
	}
}

func (s *Service) zone(ctx context.Context) (string, error) {
	if s.Zone == nil {
		return "", nil
	}
	return s.Zone(ctx)
}

// Preview reads interval text and draws a slot on the owner's wall clock, saving nothing. Its errors: ErrNoGate,
// ErrNotUnderstood, cron.ErrTooOften, cron.ErrNeverRuns, ErrZone, and the gate's own, wrapped.
func (s *Service) Preview(ctx context.Context, interval string) (Preview, error) {
	if s.Gate == nil {
		return Preview{}, ErrNoGate
	}
	zone, err := s.zone(ctx)
	if err != nil {
		return Preview{}, err
	}
	// One draw at a time: a rand.Rand is not safe for concurrent use. The gate's call is held under the lock too
	// only when a Rand is injected (tests); a fresh one per draw needs none.
	if s.Rand == nil {
		return Interpret(ctx, interval, zone, s.Gate, s.now(), nil)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return Interpret(ctx, interval, zone, s.Gate, s.now(), s.Rand)
}

// slot is an interval as a schedule stores it.
type slot struct{ text, template, cron, zone string }

// readSlot is the slot of an interval the owner saves: the preview handed back (template and cron, checked against
// each other and the gap floor), or the text read anew. Invalid for a template without its cron or the reverse, a
// cron that is no draw of its template, and text that is blank or too long beside a preview's.
func (s *Service) readSlot(ctx context.Context, interval, template, cronExpr string) (slot, error) {
	if template == "" && cronExpr == "" {
		p, err := s.Preview(ctx, interval)
		return slot{text: p.Interval, template: p.Template, cron: p.Cron, zone: p.TimeZone}, err
	}
	zone, err := s.zone(ctx)
	if err != nil {
		return slot{}, err
	}
	interval = strings.TrimSpace(interval)
	if interval == "" || len([]rune(interval)) > MaxIntervalLength {
		return slot{}, apitypes.Invalid("interval")
	}
	if template == "" {
		return slot{}, apitypes.Invalid("template")
	}
	if cronExpr == "" {
		return slot{}, apitypes.Invalid("cron")
	}
	loc, err := LoadZone(zone)
	if err != nil {
		return slot{}, err
	}
	spec, err := CheckDrawn(template, cronExpr, zone, s.now())
	if errors.Is(err, ErrSlot) {
		return slot{}, apitypes.Invalid("cron")
	}
	if err != nil {
		return slot{}, err
	}
	return slot{text: interval, template: strings.Join(strings.Fields(template), " "), cron: spec.String(),
		zone: loc.String()}, nil
}

// next is the first slot of the schedule's cron after now; nil for a cron or zone that no longer reads, or one with
// no run left.
func next(sch Schedule, now time.Time) *time.Time {
	spec, err := cron.ParseCron(sch.Cron)
	if err != nil {
		return nil
	}
	loc, err := LoadZone(sch.TimeZone)
	if err != nil {
		return nil
	}
	if t := spec.Next(now, loc); !t.IsZero() {
		return &t
	}
	return nil
}

// derivedName is a schedule's name from its prompt: the first line with anything to read, cut. The owner typed no
// name, so none is refused: what a name must not hold (apitypes.Clean: a tab, a control or an invisible character,
// all fine in a prompt) is taken out, white space as one space. The name is the title of the sessions, where an
// unclean one would fail every create. "" for a prompt with nothing to read.
func derivedName(prompt string) string {
	for line := range strings.Lines(prompt) {
		line = strings.Map(func(r rune) rune {
			switch {
			case unicode.IsSpace(r):
				return ' '
			case !apitypes.Clean(string(r)):
				return -1
			}
			return r
		}, line)
		name := strings.Join(strings.Fields(line), " ")
		if r := []rune(name); len(r) > MaxNameLength {
			name = strings.TrimSpace(string(r[:MaxNameLength]))
		}
		if name != "" {
			return name
		}
	}
	return ""
}

// syncTitles gives the schedule's name to the sessions it started: a run's session is created with the name as its
// title, and the title follows the name from then on (sessions.Service.RetitleForSchedule: live sessions the owner
// has not renamed). Every change of a name comes here after it is stored: the helper's name (askName), an update
// (Update), and a target's start (area.Start), whose create may have read the name just before another of them changed
// it. The name is read here, under a lock: of two changes one after the other, the sync that comes last gives the
// name stored last, whichever was stored first. A failure is logged, not returned: the name is stored, and the next
// change or the next start of a run brings the titles up again.
func (s *Service) syncTitles(ctx context.Context, id string) {
	s.titling.Lock()
	defer s.titling.Unlock()
	sch, err := s.Store.Get(ctx, id)
	if err == nil {
		err = s.Sessions.RetitleForSchedule(ctx, id, sch.Name)
	}
	if err != nil && !errors.Is(err, ErrNotFound) && ctx.Err() == nil {
		s.log().Warn("giving the sessions the schedule's name", "schedule", id, logging.Err(err))
	}
}

// nameTimeout bounds a Namer call with what it stores after it: the helper bounds its own call well below it.
const nameTimeout = time.Minute

// askName asks the Namer for a better name than the prompt's first line, in the background: no save waits for it or
// fails with it. The answer is cleaned and cut as a derived name is, and lands only while the row still waits for it
// (Store.HelperName): an owner's name or an edited prompt meanwhile wins. No Namer, no answer or an unusable one:
// the derived name stays. The call ends with Base and stores nothing after it.
func (s *Service) askName(id, prompt string) {
	if s.Namer == nil {
		return
	}
	s.background(nameTimeout, func(ctx context.Context) {
		name, ok := s.Namer(ctx, id, prompt)
		if ctx.Err() != nil || !ok {
			return
		}
		if name = derivedName(name); name == "" {
			return
		}
		applied, err := s.Store.HelperName(ctx, id, name, prompt, s.now())
		if err != nil {
			if ctx.Err() == nil {
				s.log().Warn("storing the helper's name", "schedule", id, logging.Err(err))
			}
			return
		}
		if applied {
			s.publish(id)
			s.syncTitles(ctx, id)
		}
	})
}

// background runs f beside the caller on a context that ends with Base and after timeout; WaitSchedules waits for it,
// and once that began nothing is started.
func (s *Service) background(timeout time.Duration, f func(ctx context.Context)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing {
		return
	}
	base := s.Base
	if base == nil {
		base = context.Background()
	}
	s.working.Go(func() {
		ctx, cancel := context.WithTimeout(base, timeout)
		defer cancel()
		f(ctx)
	})
}

// readTimeout bounds the reading of one report.
const readTimeout = time.Minute

// readReport has the decision model read in the background whether the sentence reported for t leaves something of the
// run undone. A yes lands only while the target is open and that is still its sentence: neither the report nor the
// run's end waits for it, and one that comes later is dropped, as is a failed call's. The probability is logged, to
// check the model against the sentences.
func (s *Service) readReport(sessionID string, t Target) {
	if s.LeftOpen == nil || t.Summary == "" || t.LeftOpen { // the same sentence again, read already
		return
	}
	project := ""
	if t.ProjectID != nil {
		project = *t.ProjectID
	}
	s.background(readTimeout, func(ctx context.Context) {
		open, p, err := s.LeftOpen(ctx, sessionID, project, t.Summary)
		stored := false
		if err == nil && open {
			stored, err = s.Store.LeftOpen(ctx, t.ID, t.Summary)
		}
		if err != nil {
			if ctx.Err() == nil {
				s.log().Warn("reading a run's report", "target", t.ID, logging.Err(err))
			}
			return
		}
		s.log().Info("schedule report read", "target", t.ID, "session", sessionID, "left_open", open, "probability", p,
			"stored", stored)
		if stored {
			s.publish(t.ScheduleID)
		}
	})
}

// check validates what the owner set on a schedule, the interval aside, and writes back what is stored in its
// place: the name trimmed, or derived for an empty one (NameSource then SourcePrompt), the mode's default, the effort its sessions run at, no Claude credential mode
// for another provider. The error names the field (apitypes.Invalid).
func (s *Service) check(ctx context.Context, sch *Schedule) error {
	sch.Prompt = strings.TrimSpace(sch.Prompt)
	// The prompt is a session's first message with the run's suffix after it: it has to fit a log line too.
	if n := len([]rune(sch.Prompt)); n < 1 || n > MaxPromptLength || !event.TextFits(sch.Prompt+runSuffix+longestSpecsText(s.MaxSpecs)) {
		return apitypes.Invalid("prompt")
	}
	if sch.Name = strings.TrimSpace(sch.Name); sch.Name == "" {
		sch.Name, sch.NameSource = derivedName(sch.Prompt), SourcePrompt
	}
	// A session's title: one line of clean text.
	if sch.Name == "" || len([]rune(sch.Name)) > MaxNameLength || !apitypes.Clean(sch.Name) {
		return apitypes.Invalid("name")
	}
	sch.Mode = cmp.Or(sch.Mode, string(event.PermissionModeAuto))
	// A plan waits for the owner's decision, and nobody is there.
	if sch.Mode == string(event.PermissionModePlan) {
		return apitypes.Invalid("mode")
	}
	effort, err := s.Sessions.CheckSettings(sch.Provider, sch.ClaudeAuth, sch.Model, sch.Effort, sch.Mode)
	if err != nil {
		return err
	}
	sch.Effort = effort
	if sch.Provider != string(apitypes.ProviderClaude) {
		sch.ClaudeAuth = ""
	}
	if sch.ProjectIDs == nil {
		return nil // an edit that keeps the projects
	}
	if len(sch.ProjectIDs) < 1 || len(sch.ProjectIDs) > MaxProjects {
		return apitypes.Invalid("projectIds")
	}
	for i, id := range sch.ProjectIDs {
		if slices.Contains(sch.ProjectIDs[:i], id) {
			return apitypes.Invalid("projectIds")
		}
		if _, err := s.Projects.Get(ctx, id); err != nil {
			if errors.Is(err, projects.ErrNotFound) {
				return apitypes.Invalid("projectIds")
			}
			return err
		}
	}
	return nil
}

// Create stores a new schedule, enabled, its first slot the next of its cron. Its errors: ErrTooMany, a field's
// apitypes.Invalid, and Preview's for an interval read anew.
func (s *Service) Create(ctx context.Context, in Input) (View, error) {
	n, err := s.Store.Count(ctx)
	if err != nil {
		return View{}, err
	}
	if n >= MaxSchedules {
		return View{}, ErrTooMany
	}
	if in.ProjectIDs == nil {
		in.ProjectIDs = []string{}
	}
	sch := Schedule{ID: store.NewID(), Name: in.Name, NameSource: SourceOwner, Prompt: in.Prompt, ProjectIDs: in.ProjectIDs,
		Provider: in.Provider, Model: in.Model, Effort: in.Effort, ClaudeAuth: in.ClaudeAuth, Mode: in.Mode,
		Enabled: true}
	if err := s.check(ctx, &sch); err != nil {
		return View{}, err
	}
	// Last: the one check that may ask the helper model.
	sl, err := s.readSlot(ctx, in.Interval, in.Template, in.Cron)
	if err != nil {
		return View{}, err
	}
	now := s.now()
	sch.IntervalText, sch.CronTemplate, sch.Cron, sch.TimeZone = sl.text, sl.template, sl.cron, sl.zone
	sch.NextRunAt, sch.CreatedAt = next(sch, now), now
	if err := s.Store.Create(ctx, sch); err != nil {
		return View{}, err
	}
	s.publish(sch.ID)
	if sch.NameSource == SourcePrompt {
		s.askName(sch.ID, sch.Prompt)
	}
	return s.Get(ctx, sch.ID)
}

// nameSource is who wrote the name of a stored schedule. One from before the source was recorded tells by its name:
// the prompt's first line was derived, anything else the owner typed.
func nameSource(sch Schedule) string {
	switch {
	case sch.NameSource != "":
		return sch.NameSource
	case sch.Name == derivedName(sch.Prompt):
		return SourcePrompt
	}
	return SourceOwner
}

func set(dst *string, v *string) {
	if v != nil {
		*dst = *v
	}
}

// Update changes the set fields of a schedule. The interval's slot and time zone change only with the interval.
// Enabled is written only when set, and as its own statement: an edit made from a copy older than a disable by the
// worker leaves the schedule disabled. Switching it on clears the reason and the failures of that disable and takes
// the next slot. Its errors: ErrNotFound, and Create's.
//
// The name: one given is the owner's, an empty one hands it back to Flow. A name that is not the owner's is written
// again with every update, the prompt's first line at once and the Namer's after it, except the helper's own while
// the prompt stands: a pause asks for nothing and renames nothing. An update that changes neither name nor prompt
// writes no name at all, so the helper's answer that lands while it runs stands. Once the edit is stored its name
// reaches the sessions and the Namer, also when the switch after it fails.
//
// Two edits at a time keep each other's fields: one is read, changed and written under a lock. The helper model,
// which takes seconds to read an interval, is asked before that, on a copy that is not written.
func (s *Service) Update(ctx context.Context, id string, p Patch) (View, error) {
	// A slot that stands is the row's to keep: counted from now, an edit just after a slot came due would skip that
	// run, and written back from this copy, a slot the worker claimed since the read would run again. Only a new
	// interval takes a new one, which the store takes only while the row is enabled, whatever this copy says.
	newSlot := p.Interval != nil || p.Template != nil || p.Cron != nil
	var sl slot
	if newSlot {
		sch, _, err := s.patched(ctx, id, p)
		if err != nil {
			return View{}, err
		}
		interval, template, cronExpr := sch.IntervalText, "", ""
		set(&interval, p.Interval)
		set(&template, p.Template)
		set(&cronExpr, p.Cron)
		if sl, err = s.readSlot(ctx, interval, template, cronExpr); err != nil {
			return View{}, err
		}
	}
	s.editing.Lock()
	defer s.editing.Unlock()
	sch, read, err := s.patched(ctx, id, p)
	if err != nil {
		return View{}, err
	}
	now := s.now()
	if newSlot {
		sch.IntervalText, sch.CronTemplate, sch.Cron, sch.TimeZone = sl.text, sl.template, sl.cron, sl.zone
		sch.NextRunAt = next(sch, now)
	}
	sch.UpdatedAt = now
	// The name is written only when this update changes it, who wrote it, or the prompt it stands for. Otherwise the
	// row's own stands: the helper may have named the schedule since the read above, for this very prompt, and the
	// first line read then must not go back over it.
	named := sch.Name != read.Name || sch.NameSource != read.NameSource || sch.Prompt != read.Prompt
	if err := s.Store.SaveEdit(ctx, sch, named, newSlot); err != nil {
		return View{}, err
	}
	// The edit is stored, whatever the switch below does: its name goes to the sessions (which changes nothing
	// where they have it) and to the Namer. Who wrote the name is the row's to say, as the name is; a row that
	// cannot be read is asked for by the copy, and an answer nobody waits for is dropped (HelperName).
	s.syncTitles(ctx, id)
	cur, err := s.Store.Get(ctx, id)
	if err == nil && cur.NameSource == SourcePrompt || err != nil && sch.NameSource == SourcePrompt {
		s.askName(id, sch.Prompt)
	}
	// Only a change of the switch: an edit that repeats enabled must not clear the failures counted so far.
	if err == nil && p.Enabled != nil && cur.Enabled != *p.Enabled {
		err = s.Store.SetEnabled(ctx, id, *p.Enabled, next(sch, now), now)
	}
	s.publish(id)
	if err != nil {
		return View{}, err
	}
	return s.Get(ctx, id)
}

// patched is the schedule as stored now (read) and with the set fields of p on it, checked; the interval is left as
// it is.
func (s *Service) patched(ctx context.Context, id string, p Patch) (sch, read Schedule, err error) {
	sch, err = s.Store.Get(ctx, id)
	if err != nil {
		return sch, sch, err
	}
	read = sch
	source := nameSource(sch)
	if p.Name != nil {
		source = SourcePrompt
		if strings.TrimSpace(*p.Name) != "" {
			source = SourceOwner
		} else if sch.NameSource == SourceHelper {
			source = SourceHelper // already Flow's
		}
	}
	switch {
	case source == SourceOwner:
		set(&sch.Name, p.Name)
	case source == SourceHelper && (p.Prompt == nil || strings.TrimSpace(*p.Prompt) == sch.Prompt):
	default:
		sch.Name = "" // check derives it
	}
	sch.NameSource = source
	set(&sch.Prompt, p.Prompt)
	set(&sch.Provider, p.Provider)
	set(&sch.Model, p.Model)
	set(&sch.Effort, p.Effort)
	set(&sch.ClaudeAuth, p.ClaudeAuth)
	set(&sch.Mode, p.Mode)
	sch.ProjectIDs = p.ProjectIDs
	err = s.check(ctx, &sch)
	return sch, read, err
}

// Delete removes the schedule with its runs. Its sessions stay as they are, a running one too.
func (s *Service) Delete(ctx context.Context, id string) error {
	if err := s.Store.Delete(ctx, id); err != nil {
		return err
	}
	if s.Removed != nil {
		s.Removed(id)
	}
	return nil
}

// Get is one schedule as the page shows it; ErrNotFound for none.
func (s *Service) Get(ctx context.Context, id string) (View, error) {
	sch, err := s.Store.Get(ctx, id)
	if err != nil {
		return View{}, err
	}
	return s.view(ctx, sch)
}

// List is every schedule as the page shows it, oldest first.
func (s *Service) List(ctx context.Context) ([]View, error) {
	list, err := s.Store.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]View, 0, len(list))
	for _, sch := range list {
		v, err := s.view(ctx, sch)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

func (s *Service) view(ctx context.Context, sch Schedule) (View, error) {
	v := View{Schedule: sch}
	if spec, err := cron.ParseCron(sch.Cron); err == nil {
		v.Summary = spec.Describe()
	}
	open, err := s.Store.OpenTargets(ctx, sch.ID)
	if err != nil {
		return View{}, err
	}
	v.Running = open > 0
	if v.Unacknowledged, err = s.Store.Unacknowledged(ctx, sch.ID); err != nil {
		return View{}, err
	}
	last, err := s.Store.LastRun(ctx, sch.ID)
	if err != nil || last == nil {
		return v, err
	}
	rv := s.runView(ctx, *last)
	v.LastRun = &rv
	return v, nil
}

// runView adds to a run's targets what their sessions say now. A session that cannot be read shows as neither
// archived nor waiting: the list is still worth showing.
func (s *Service) runView(ctx context.Context, run Run) RunView {
	out := RunView{Run: run, Targets: make([]TargetView, 0, len(run.Targets))}
	out.Run.Targets = nil
	for _, t := range run.Targets {
		tv := TargetView{Target: t}
		if t.SessionID != nil {
			st, err := s.Sessions.RunState(ctx, *t.SessionID)
			switch {
			case err == nil:
				tv.SessionArchived, tv.Waiting = st.Archived, t.Status == StatusRunning && runs.Waits(st)
			case !errors.Is(err, sessions.ErrNotFound) && ctx.Err() == nil:
				s.log().Warn("reading a target's session", "session", *t.SessionID, logging.Err(err))
			}
		}
		out.Targets = append(out.Targets, tv)
	}
	return out
}

// Runs lists the schedule's runs, newest first: limit at most, DefaultRunsLimit for 0, never more than MaxRunsLimit.
// ErrNotFound for no such schedule.
func (s *Service) Runs(ctx context.Context, id string, limit int) ([]RunView, error) {
	if _, err := s.Store.Get(ctx, id); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = DefaultRunsLimit
	}
	runs, err := s.Store.Runs(ctx, id, min(limit, MaxRunsLimit))
	if err != nil {
		return nil, err
	}
	out := make([]RunView, 0, len(runs))
	for _, r := range runs {
		out = append(out, s.runView(ctx, r))
	}
	return out, nil
}

// RunNow starts a run the owner asked for, in every project of the schedule without an open target, whether the
// schedule is enabled or not; its slot stays as it is. The sessions start with the worker's next pass, which it
// wakes. ErrBusy when no project is free, ErrNotFound for no such schedule.
func (s *Service) RunNow(ctx context.Context, id string) (RunView, error) {
	now := s.now()
	run, err := s.Store.Claim(ctx, id, now, nil, now, true)
	if err != nil {
		return RunView{}, err
	}
	s.publish(id)
	s.loop.Wake()
	return s.runView(ctx, run), nil
}

// Acknowledge marks the schedule's targets that failed before they had a session as seen by the owner. ErrNotFound
// for no such schedule.
func (s *Service) Acknowledge(ctx context.Context, id string) error {
	if _, err := s.Store.Get(ctx, id); err != nil {
		return err
	}
	if err := s.Store.Acknowledge(ctx, id, s.now()); err != nil {
		return err
	}
	s.publish(id)
	return nil
}

// Report stores what the agent of a schedule's session reports of its run (report_run): outcome is OutcomeChanged or
// OutcomeNothing (else invalid, field outcome), summary one sentence, cut to MaxSummaryLength. A later report
// replaces an earlier one. ErrNotFound when the session has no open target: no schedule started it, or its run is
// over.
//
// The target is the one on the session's row, as for SessionEnded: an agent can report before the create that
// started it has answered, and its target, still pending then, names no session yet.
func (s *Service) Report(ctx context.Context, sessionID, outcome, summary string) error {
	if outcome != OutcomeChanged && outcome != OutcomeNothing {
		return apitypes.Invalid("outcome")
	}
	summary = strings.Join(strings.Fields(summary), " ")
	if r := []rune(summary); len(r) > MaxSummaryLength {
		summary = string(r[:MaxSummaryLength])
	}
	st, err := s.Sessions.RunState(ctx, sessionID)
	if errors.Is(err, sessions.ErrNotFound) || err == nil && st.ScheduleTargetID == nil {
		return fmt.Errorf("%w: schedule target of session %s", ErrNotFound, sessionID)
	}
	if err != nil {
		return err
	}
	if err := s.Store.Report(ctx, *st.ScheduleTargetID, outcome, summary); err != nil {
		return err
	}
	if t, err := s.Store.Target(ctx, *st.ScheduleTargetID); err == nil {
		s.publish(t.ScheduleID)
		s.readReport(sessionID, t)
	}
	return nil
}
