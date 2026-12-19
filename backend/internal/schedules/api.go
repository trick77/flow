package schedules

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/trick77/toolkit/cron"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/httpapi"
	"github.com/trick77/flow/internal/redact"
)

// publishTimeout bounds the read of a schedule for its schedule.updated.
const publishTimeout = 10 * time.Second

// API implements httpapi.Schedules over the Service, and turns the service's changes into app events
// (PublishUpdated, PublishRemoved: the service's Publish and Removed).
type API struct {
	Service *Service
	// Publish sends an app event (schedule.updated, schedule.removed); it must not block. nil: none.
	Publish func(apitypes.AppEvent)

	// publishing makes a schedule's read and its event one step, and orders it with the removal's event: two changes
	// that read in one order and published in the other would leave the older state shown, and an update published
	// after the removal would show a deleted schedule again.
	publishing sync.Mutex
}

var _ httpapi.Schedules = (*API)(nil)

// apiError is err as the API answers it: the service's own errors as their codes, an *apitypes.Error as it is,
// anything else internal (httpapi.WriteError). The helper model missing is provider_unavailable, as an agent without
// its credential is; the gate failing is upstream; a profile time zone that cannot be read is invalid_request with
// the field timeZone, the one thing the owner can change about it.
func apiError(err error) error {
	var ae *apitypes.Error
	switch {
	case errors.As(err, &ae):
		return err
	case errors.Is(err, ErrNotFound):
		return apitypes.Fail(apitypes.ErrorCodeNotFound, "")
	case errors.Is(err, ErrBusy):
		return apitypes.Fail(apitypes.ErrorCodeScheduleBusy, "")
	case errors.Is(err, ErrTooMany):
		return apitypes.Fail(apitypes.ErrorCodeTooManySchedules, "")
	case errors.Is(err, ErrNotUnderstood):
		return &apitypes.Error{Code: apitypes.ErrorCodeScheduleNotUnderstood, Field: "interval"}
	case errors.Is(err, cron.ErrTooOften):
		return &apitypes.Error{Code: apitypes.ErrorCodeScheduleTooOften, Field: "interval"}
	case errors.Is(err, cron.ErrNeverRuns):
		return &apitypes.Error{Code: apitypes.ErrorCodeScheduleNeverRuns, Field: "interval"}
	case errors.Is(err, ErrZone):
		return apitypes.Invalid("timeZone")
	case errors.Is(err, ErrNoGate):
		return &apitypes.Error{Code: apitypes.ErrorCodeProviderUnavailable, Field: "interval",
			Detail: "no helper model is configured"}
	case errors.Is(err, ErrGate):
		return apitypes.Fail(apitypes.ErrorCodeUpstream, "the helper model did not answer")
	}
	return err
}

// APIError is apiError for a caller outside the area that reports the service's errors by their codes (a chat
// proposal's results).
func APIError(err error) error { return apiError(err) }

func (a *API) fail(w http.ResponseWriter, err error) {
	if errors.Is(err, ErrGate) {
		a.Service.log().Warn("schedules: reading an interval", "err", err)
	}
	httpapi.WriteError(w, apiError(err))
}

func targetAPI(t TargetView) apitypes.ScheduleRunTarget {
	out := apitypes.ScheduleRunTarget{ID: t.ID, ProjectName: t.ProjectName, SessionArchived: t.SessionArchived,
		Status: apitypes.ScheduleTargetStatus(t.Status), Waiting: t.Waiting, Summary: t.Summary, Error: t.Error,
		StartedAt: t.StartedAt, FinishedAt: t.FinishedAt, CostUSD: t.CostUSD}
	if t.ProjectID != nil {
		out.ProjectID = *t.ProjectID
	}
	if t.SessionID != nil {
		out.SessionID = *t.SessionID
	}
	if t.DurationMs != nil {
		out.DurationMs = *t.DurationMs
	}
	return out
}

func runAPI(r RunView) apitypes.ScheduleRun {
	out := apitypes.ScheduleRun{ID: r.Run.ID, ScheduleID: r.Run.ScheduleID, SlotAt: r.Run.SlotAt, Manual: r.Run.Manual,
		StartedAt: r.Run.StartedAt, FinishedAt: r.Run.FinishedAt, Targets: make([]apitypes.ScheduleRunTarget, 0, len(r.Targets))}
	for _, t := range r.Targets {
		out.Targets = append(out.Targets, targetAPI(t))
	}
	return out
}

func scheduleAPI(v View) apitypes.Schedule {
	s := v.Schedule
	out := apitypes.Schedule{ID: s.ID, Name: s.Name, NameSource: apitypes.ScheduleNameSource(s.NameSource), Prompt: s.Prompt, ProjectIds: s.ProjectIDs,
		Provider: apitypes.Provider(s.Provider), ClaudeAuth: apitypes.ClaudeAuth(s.ClaudeAuth), Model: s.Model,
		Effort: apitypes.Effort(s.Effort), Mode: apitypes.PermissionMode(s.Mode), Interval: s.IntervalText,
		Template: s.CronTemplate, Cron: s.Cron, TimeZone: s.TimeZone, Summary: v.Summary, Enabled: s.Enabled,
		DisabledReason: apitypes.ScheduleDisabledReason(s.DisabledReason), NextRunAt: s.NextRunAt, Running: v.Running,
		Unacknowledged: v.Unacknowledged, CreatedAt: s.CreatedAt, UpdatedAt: s.UpdatedAt}
	if out.ProjectIds == nil {
		out.ProjectIds = []string{}
	}
	if v.LastRun != nil {
		r := runAPI(*v.LastRun)
		out.LastRun = &r
	}
	return out
}

// readerAPI is scheduleAPI as its reader gets it: the prompt, and the name, which can be the prompt's first line,
// redacted for a token reader (httpapi.ViaToken), as the session log that repeats the prompt is; the signed-in owner's
// browser edits them as written.
func readerAPI(ctx context.Context, v View) apitypes.Schedule {
	out := scheduleAPI(v)
	if httpapi.ViaToken(ctx) {
		out.Prompt, out.Name = redact.String(out.Prompt), redact.String(out.Name)
	}
	return out
}

func (a *API) publish(e apitypes.AppEvent) {
	if a.Publish != nil {
		a.Publish(e)
	}
}

// PublishUpdated sends schedule.updated with the schedule as it is now (the service's Publish); one that cannot be
// read (deleted meanwhile) sends nothing. The read is bounded by publishTimeout and outlives the request that
// caused the change.
func (a *API) PublishUpdated(scheduleID string) {
	a.publishing.Lock()
	defer a.publishing.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), publishTimeout)
	defer cancel()
	v, err := a.Service.Get(ctx, scheduleID)
	if err != nil {
		if !errors.Is(err, ErrNotFound) {
			a.Service.log().Warn("schedules: a change not published", "schedule", scheduleID, "err", err)
		}
		return
	}
	sch := scheduleAPI(v)
	a.publish(apitypes.AppEvent{Kind: apitypes.AppEventKindScheduleUpdated, Schedule: &sch, ScheduleID: sch.ID})
}

// PublishRemoved sends schedule.removed (the service's Removed).
func (a *API) PublishRemoved(scheduleID string) {
	a.publishing.Lock()
	defer a.publishing.Unlock()
	a.publish(apitypes.AppEvent{Kind: apitypes.AppEventKindScheduleRemoved, ScheduleID: scheduleID})
}

// ListSchedules implements httpapi.Schedules.
func (a *API) ListSchedules(w http.ResponseWriter, r *http.Request) {
	out, err := a.List(r.Context())
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, out)
}

// List is every schedule with its last run, oldest first; its error is already mapped as the API answers it.
func (a *API) List(ctx context.Context) (apitypes.ScheduleList, error) {
	list, err := a.Service.List(ctx)
	if err != nil {
		return apitypes.ScheduleList{}, apiError(err)
	}
	out := apitypes.ScheduleList{Items: make([]apitypes.Schedule, 0, len(list))}
	for _, v := range list {
		out.Items = append(out.Items, readerAPI(ctx, v))
	}
	return out, nil
}

// CreateSchedule implements httpapi.Schedules.
func (a *API) CreateSchedule(w http.ResponseWriter, r *http.Request) {
	var in apitypes.ScheduleCreate
	if err := httpapi.Decode(r, &in); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	v, err := a.Service.Create(r.Context(), Input{Name: in.Name, Prompt: in.Prompt, ProjectIDs: in.ProjectIds,
		Provider: string(in.Provider), Model: in.Model, Effort: string(in.Effort), ClaudeAuth: string(in.ClaudeAuth),
		Mode: string(in.Mode), Interval: in.Interval, Template: in.Template, Cron: in.Cron})
	if err != nil {
		a.fail(w, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusCreated, scheduleAPI(v))
}

// ParseSchedule implements httpapi.Schedules.
func (a *API) ParseSchedule(w http.ResponseWriter, r *http.Request) {
	var in apitypes.ScheduleParse
	if err := httpapi.Decode(r, &in); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	p, err := a.Service.Preview(r.Context(), in.Interval)
	if err != nil {
		a.fail(w, err)
		return
	}
	out := apitypes.SchedulePreview{Interval: p.Interval, Template: p.Template, Cron: p.Cron, TimeZone: p.TimeZone,
		Summary: p.Summary, NextRuns: p.NextRuns}
	if out.NextRuns == nil {
		out.NextRuns = []time.Time{}
	}
	httpapi.WriteJSON(w, http.StatusOK, out)
}

// GetSchedule implements httpapi.Schedules.
func (a *API) GetSchedule(w http.ResponseWriter, r *http.Request) {
	v, err := a.Service.Get(r.Context(), r.PathValue("scheduleId"))
	if err != nil {
		a.fail(w, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, readerAPI(r.Context(), v))
}

// UpdateSchedule implements httpapi.Schedules.
func (a *API) UpdateSchedule(w http.ResponseWriter, r *http.Request) {
	// Pointers, unlike the generated type's omitempty fields: an absent field is no change, enabled false a pause.
	var in struct {
		Name       *string  `json:"name"`
		Prompt     *string  `json:"prompt"`
		ProjectIDs []string `json:"projectIds"`
		Provider   *string  `json:"provider"`
		ClaudeAuth *string  `json:"claudeAuth"`
		Model      *string  `json:"model"`
		Effort     *string  `json:"effort"`
		Mode       *string  `json:"mode"`
		Interval   *string  `json:"interval"`
		Template   *string  `json:"template"`
		Cron       *string  `json:"cron"`
		Enabled    *bool    `json:"enabled"`
	}
	if err := httpapi.Decode(r, &in); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	v, err := a.Service.Update(r.Context(), r.PathValue("scheduleId"), Patch{Name: in.Name, Prompt: in.Prompt,
		ProjectIDs: in.ProjectIDs, Provider: in.Provider, Model: in.Model, Effort: in.Effort, ClaudeAuth: in.ClaudeAuth,
		Mode: in.Mode, Interval: in.Interval, Template: in.Template, Cron: in.Cron, Enabled: in.Enabled})
	if err != nil {
		a.fail(w, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, scheduleAPI(v))
}

// DeleteSchedule implements httpapi.Schedules.
func (a *API) DeleteSchedule(w http.ResponseWriter, r *http.Request) {
	if err := a.Service.Delete(r.Context(), r.PathValue("scheduleId")); err != nil {
		a.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// RunSchedule implements httpapi.Schedules.
func (a *API) RunSchedule(w http.ResponseWriter, r *http.Request) {
	run, err := a.Service.RunNow(r.Context(), r.PathValue("scheduleId"))
	if err != nil {
		a.fail(w, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusAccepted, runAPI(run))
}

// ListScheduleRuns implements httpapi.Schedules: it parses the limit.
func (a *API) ListScheduleRuns(w http.ResponseWriter, r *http.Request) {
	limit := DefaultRunsLimit
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			httpapi.WriteError(w, apitypes.Invalid("limit"))
			return
		}
		limit = n
	}
	out, err := a.Runs(r.Context(), r.PathValue("scheduleId"), limit)
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, out)
}

// Runs is the schedule's runs newest first, a limit outside 1 to MaxRunsLimit clamped and not refused; its error is
// already mapped as the API answers it.
func (a *API) Runs(ctx context.Context, scheduleID string, limit int) (apitypes.ScheduleRunList, error) {
	runs, err := a.Service.Runs(ctx, scheduleID, min(max(limit, 1), MaxRunsLimit))
	if err != nil {
		return apitypes.ScheduleRunList{}, apiError(err)
	}
	out := apitypes.ScheduleRunList{Items: make([]apitypes.ScheduleRun, 0, len(runs))}
	for _, run := range runs {
		out.Items = append(out.Items, runAPI(run))
	}
	return out, nil
}

// AcknowledgeSchedule implements httpapi.Schedules.
func (a *API) AcknowledgeSchedule(w http.ResponseWriter, r *http.Request) {
	if err := a.Service.Acknowledge(r.Context(), r.PathValue("scheduleId")); err != nil {
		a.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
