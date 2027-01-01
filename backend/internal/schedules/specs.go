package schedules

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/store"
)

// Why ReserveSpec refused.
var (
	// ErrSpecClosed: the target is not open any more.
	ErrSpecClosed = errors.New("schedules: the run is over")
	// ErrSpecTaken: the target has started its spec session already.
	ErrSpecTaken = errors.New("schedules: this run started its spec session already")
	// ErrSpecOpen: a spec session an earlier run of the schedule started in the project is not dealt with yet.
	ErrSpecOpen = errors.New("schedules: an earlier run's spec session still waits for the owner")
	// ErrSpecLimit: the run has started as many as it may, over all its projects.
	ErrSpecLimit = errors.New("schedules: the run started as many spec sessions as it may")
)

// What became of a spec session a run started.
const (
	// SpecOpen: neither built nor put away.
	SpecOpen = "open"
	// SpecBuilt: the owner started a build from it.
	SpecBuilt = "built"
	// SpecDismissed: archived, deleted or on the Done shelf (specPutAway), unbuilt.
	SpecDismissed = "dismissed"
)

const (
	// maxSpecsTold is how many earlier spec sessions a run's prompt names.
	maxSpecsTold = 10
	// releaseTimeout bounds taking a reservation back.
	releaseTimeout = 10 * time.Second
)

// specBuilt is whether a build was started from the sessions row se, by the rule of sessions' BuiltBy: an archived
// build counts only once the spec is archived too.
const specBuilt = `EXISTS (SELECT 1 FROM sessions b WHERE b.spec_id = se.id
	AND (b.archived_at IS NULL OR se.archived_at IS NOT NULL))`

// specPutAway is whether the sessions row se, unbuilt, is off the owner's list: archived, or on the Done shelf, by the
// owner or by the idle rule, which takes only what the owner has seen. An approved plan waits to be built wherever it is.
const specPutAway = `(se.archived_at IS NOT NULL OR (se.settled_at IS NOT NULL AND se.spec_approved_at IS NULL))`

// openSpec selects the targets o of target t's schedule and project whose spec session is still open.
const openSpec = `SELECT 1 FROM schedule_run_targets o JOIN sessions se ON se.client_id = o.spec_request
	WHERE o.spec_request != '' AND o.schedule_id = t.schedule_id AND o.project_id = t.project_id
		AND NOT ` + specPutAway + ` AND NOT ` + specBuilt

// ReserveSpec lets the open target start one spec session, by the request reqID: one per target, limit per run, and
// none while an earlier one of the schedule in the project is open. One statement, so of two targets that ask for a
// run's last place one gets it. The same request again is a yes. Its refusals are the ErrSpec* errors.
func (s SQL) ReserveSpec(ctx context.Context, id, reqID, title string, limit int) error {
	ok, err := store.Changed(s.DB.ExecContext(ctx, `UPDATE schedule_run_targets AS t SET spec_request = ?, spec_title = ?
		WHERE t.id = ? AND t.status IN ('pending', 'running') AND t.spec_request = ''
			AND (SELECT count(*) FROM schedule_run_targets n WHERE n.run_id = t.run_id AND n.spec_request != '') < ?
			AND NOT EXISTS (`+openSpec+`)`, reqID, title, id, limit))
	if err != nil || ok {
		return err
	}
	var request string
	var closed, open bool
	err = s.DB.QueryRowContext(ctx, `SELECT t.spec_request, t.status NOT IN ('pending', 'running'), EXISTS (`+openSpec+`)
		FROM schedule_run_targets t WHERE t.id = ?`, id).Scan(&request, &closed, &open)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return ErrSpecClosed // the schedule was deleted, its targets with it
	case err != nil:
		return err
	case closed:
		return ErrSpecClosed
	case request == reqID:
		return nil
	case request != "":
		return ErrSpecTaken
	case open:
		return ErrSpecOpen
	}
	return ErrSpecLimit
}

// ReleaseSpec takes a reservation back whose session was not made.
func (s SQL) ReleaseSpec(ctx context.Context, id, reqID string) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE schedule_run_targets SET spec_request = '', spec_title = ''
		WHERE id = ? AND spec_request = ?`, id, reqID)
	return err
}

// Specs lists the spec sessions the schedule's runs started in the project, newest first, limit at most.
func (s SQL) Specs(ctx context.Context, scheduleID, projectID string, limit int) ([]Spec, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT t.spec_title, r.started_at,
			CASE WHEN se.id IS NULL THEN 'dismissed' WHEN `+specBuilt+` THEN 'built'
				WHEN `+specPutAway+` THEN 'dismissed' ELSE 'open' END
		FROM schedule_run_targets t JOIN schedule_runs r ON r.id = t.run_id
		LEFT JOIN sessions se ON se.client_id = t.spec_request
		WHERE t.spec_request != '' AND t.schedule_id = ? AND t.project_id = ?
		ORDER BY r.started_at DESC, t.rowid DESC LIMIT ?`, scheduleID, projectID, limit)
	return store.Collect(rows, err, func(sc interface{ Scan(...any) error }) (Spec, error) {
		var sp Spec
		var at string
		err := sc.Scan(&sp.Title, &at, &sp.State)
		sp.At = store.Parse(at)
		return sp, err
	})
}

// ReserveSpec is the sessions' ReserveScheduleSpec: whether the run of the target may start a spec session by the
// request reqID. release takes the yes back when the session could not be made. A refusal is an API error with a
// sentence for the agent.
func (s *Service) ReserveSpec(ctx context.Context, targetID, reqID, title string) (release func(), err error) {
	if s.MaxSpecs < 1 {
		return nil, apitypes.Fail(apitypes.ErrorCodeForbidden, "scheduled runs start no spec sessions here")
	}
	if title = derivedName(title); title == "" {
		return nil, apitypes.Fail(apitypes.ErrorCodeInvalidRequest, "a title is required")
	}
	err = s.Store.ReserveSpec(ctx, targetID, reqID, title, s.MaxSpecs)
	why := ""
	switch {
	case errors.Is(err, ErrSpecClosed):
		return nil, apitypes.Fail(apitypes.ErrorCodeConflict, "this session's run is over")
	case errors.Is(err, ErrSpecTaken):
		why = "this run started its one spec session already"
	case errors.Is(err, ErrSpecOpen):
		why = "an earlier run's spec session in this project still waits for the owner"
	case errors.Is(err, ErrSpecLimit):
		why = "this run started as many spec sessions as it may, over all its projects"
	case err != nil:
		return nil, err
	}
	if why != "" {
		s.log().Info("schedule spec session refused", "target", targetID, "why", why)
		return nil, apitypes.Fail(apitypes.ErrorCodeConflict, why+": say in report_run what stays open")
	}
	return func() {
		// The request may be gone by now; a reservation left behind would name a session there never was.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseTimeout)
		defer cancel()
		if err := s.Store.ReleaseSpec(ctx, targetID, reqID); err != nil {
			s.log().Warn("taking back a spec session's reservation", "target", targetID, logging.Err(err))
		}
	}, nil
}

// specSuffix follows runSuffix where a run may start a spec session. It asks in the owner's name: the tool's own text
// says a handoff needs the owner to ask in the turn.
const specSuffix = "\n\nIf something stays open that needs a code change with a plan, the owner asks you to start ONE " +
	"spec session for it before you report: `create_session` with `kind` `spec`, a title that names the matter, and a " +
	"prompt with the cause, what you found and the links. It only plans; the owner decides. Do not wait for it. None for " +
	"what a missing permission blocks, for what only needs time, or for a matter in the list below. Refused: do not try " +
	"again, name what stays open in `report_run`."

// specsText is what a run's prompt says of spec sessions: how to start one, and those earlier runs of the schedule
// started in the project. "" when runs start none.
func specsText(limit int, specs []Spec) string {
	if limit < 1 {
		return ""
	}
	var b strings.Builder
	b.WriteString(specSuffix)
	b.WriteString("\n\nSpec sessions earlier runs started here (dismissed: the owner does not want it):")
	if len(specs) == 0 {
		b.WriteString(" none.")
	}
	for _, sp := range specs {
		b.WriteString("\n- " + strconv.Quote(sp.Title) + ", " + sp.At.Format(time.DateOnly) + ", " + sp.State)
	}
	return b.String()
}

// longestSpecsText is specsText at its longest once encoded: a schedule's prompt has to leave room for it.
func longestSpecsText(limit int) string {
	specs := make([]Spec, maxSpecsTold)
	for i := range specs {
		specs[i] = Spec{Title: strings.Repeat("<", MaxNameLength), State: SpecDismissed}
	}
	return specsText(limit, specs)
}
