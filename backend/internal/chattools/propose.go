package chattools

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/chats"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/ideas"
	"github.com/trick77/flow/internal/redact"
	"github.com/trick77/flow/internal/sessions"
	"github.com/trick77/flow/internal/store"
)

// proposalCap is the most items a propose_action answer lists; the stored proposal keeps them all.
const proposalCap = 50

// proposeNote tells the agent what its call did: nothing yet.
const proposeNote = "Nothing has been done. The owner sees this proposal as a card in the chat and applies it " +
	"with its button; never say it is done."

// Proposals stores what propose_action resolved (chats.SQL); a chat gone meanwhile is chats.ErrNotFound.
type Proposals interface {
	InsertProposal(ctx context.Context, p chats.Proposal) error
}

// Ideas reads a project's ideas (*ideas.Service).
type Ideas interface {
	List(ctx context.Context, projectID string) ([]ideas.Idea, error)
}

// The actions by what they act on.
var (
	sessionActions = []apitypes.ChatProposalAction{apitypes.ChatProposalActionArchive,
		apitypes.ChatProposalActionSettle, apitypes.ChatProposalActionUnsettle, apitypes.ChatProposalActionSeen,
		apitypes.ChatProposalActionPin, apitypes.ChatProposalActionUnpin}
	scheduleActions = []apitypes.ChatProposalAction{apitypes.ChatProposalActionScheduleRun,
		apitypes.ChatProposalActionScheduleEnable, apitypes.ChatProposalActionScheduleDisable,
		apitypes.ChatProposalActionScheduleAcknowledge}
	ideaActions = []apitypes.ChatProposalAction{apitypes.ChatProposalActionIdeaDone,
		apitypes.ChatProposalActionIdeaReopen}
)

// proposeIn is propose_action's arguments.
type proposeIn struct {
	Action      string   `json:"action"`
	IDs         []string `json:"ids"`
	Project     string   `json:"project"`
	Status      string   `json:"status"`
	Settled     *bool    `json:"settled"`
	SettledDays *int     `json:"settledDays"`
	IdleDays    *int     `json:"idleDays"`
	Texts       []string `json:"texts"`
	Kind        string   `json:"kind"`
	Title       string   `json:"title"`
	Prompt      string   `json:"prompt"`
	Repos       []string `json:"repos"`
}

// maxDays bounds settledDays and idleDays: a century, far below where the duration would overflow and wrap to match
// everything.
const maxDays = 36500

// proposeAction resolves an action's items and stores them as the calling chat's proposal; nothing is executed.
// Only Flow picks the items of a filter: all of them, past any list cap the agent reads (list_activity's).
func (s *Service) proposeAction(ctx context.Context, chatID string, args map[string]json.RawMessage) (string, error) {
	var in proposeIn
	if err := decodeArgs(args, []string{"action", "ids", "project", "status", "settled", "settledDays", "idleDays",
		"texts", "kind", "title", "prompt", "repos"}, &in); err != nil {
		return "", err
	}
	action := apitypes.ChatProposalAction(in.Action)
	var items []apitypes.ChatProposalItem
	var err error
	switch {
	case slices.Contains(sessionActions, action):
		if err := only(in, "ids", "project", "status", "settled", "settledDays", "idleDays"); err != nil {
			return "", err
		}
		items, err = s.proposeSessions(ctx, action, in)
	case slices.Contains(scheduleActions, action):
		if err := only(in, "ids"); err != nil {
			return "", err
		}
		items, err = s.proposeSchedules(ctx, in.IDs)
	case slices.Contains(ideaActions, action):
		if err := only(in, "ids"); err != nil {
			return "", err
		}
		items, err = s.proposeIdeas(ctx, in.IDs)
	case action == apitypes.ChatProposalActionIdeaCreate:
		if err := only(in, "project", "texts"); err != nil {
			return "", err
		}
		items, err = s.proposeNewIdeas(ctx, in.Project, in.Texts)
	case action == apitypes.ChatProposalActionSessionCreate:
		if err := only(in, "project", "kind", "title", "prompt", "repos"); err != nil {
			return "", err
		}
		items, err = s.proposeSession(ctx, in)
	default:
		return "", apitypes.Fail(apitypes.ErrorCodeInvalidRequest, "unknown action "+strconv.Quote(in.Action))
	}
	if err != nil {
		return "", err
	}
	if len(items) == 0 {
		return "", apitypes.Fail(apitypes.ErrorCodeNotFound, "nothing matches")
	}
	// Everything that can fail runs before the insert: a stored proposal always comes with an answer that names it,
	// and an agent retrying a failed call leaves no orphan behind.
	p := chats.Proposal{ID: store.NewID(), ChatID: chatID, Action: action, Items: items, CreatedAt: s.now()}
	names, err := s.projectNames(ctx)
	if err != nil {
		return "", err
	}
	type item struct {
		ID      string `json:"id"`
		Title   string `json:"title"`
		Project string `json:"project,omitempty"`
	}
	shown := make([]item, len(items))
	for i, it := range items {
		shown[i] = item{ID: it.ID, Title: it.Title, Project: names[it.ProjectID]}
	}
	text, err := fit(func(shift int) any {
		kept, omitted := cut(shown, proposalCap, shift, false)
		out := map[string]any{"proposalId": p.ID, "action": p.Action, "count": len(items), "items": kept,
			"note": proposeNote}
		if omitted > 0 {
			out["itemsOmitted"] = omitted
		}
		return out
	})
	if err != nil {
		return "", err
	}
	if err := s.Proposals.InsertProposal(ctx, p); err != nil {
		if errors.Is(err, chats.ErrNotFound) {
			return "", apitypes.Fail(apitypes.ErrorCodeForbidden, "only a live Flow chat may call this tool")
		}
		return "", err
	}
	return text, nil
}

// only refuses every argument beside the action but the named ones.
func only(in proposeIn, names ...string) error {
	set := map[string]bool{"ids": in.IDs != nil, "project": in.Project != "", "status": in.Status != "",
		"settled": in.Settled != nil, "settledDays": in.SettledDays != nil, "idleDays": in.IdleDays != nil,
		"texts": in.Texts != nil, "kind": in.Kind != "", "title": in.Title != "", "prompt": in.Prompt != "",
		"repos": in.Repos != nil}
	for _, k := range []string{"ids", "project", "status", "settled", "settledDays", "idleDays", "texts", "kind",
		"title", "prompt", "repos"} {
		if set[k] && !slices.Contains(names, k) {
			return apitypes.Invalid(k)
		}
	}
	return nil
}

// proposeSessions resolves a session action's selection: the ids named, or every session the filter matches (all
// of project, status, settled, settledDays and idleDays given). Only the owner's own sessions, never archived ones and
// never one another session started (it goes with that one). status is the host's run status (done after every finished
// turn), not the sidebar's Done shelf: that shelf is the settled sessions, so "the done sessions" is settled true.
// settledDays counts the days on that shelf (a session off it never matches), idleDays those since the last activity. A
// filter's archive never takes a pinned session: the pin is the owner's keep; ids may still name one.
func (s *Service) proposeSessions(ctx context.Context, action apitypes.ChatProposalAction, in proposeIn) (
	[]apitypes.ChatProposalItem, error) {
	filter := in.Project != "" || in.Status != "" || in.Settled != nil || in.SettledDays != nil || in.IdleDays != nil
	switch {
	case in.IDs != nil && filter:
		return nil, apitypes.Fail(apitypes.ErrorCodeInvalidRequest, "ids or a filter (project, status, settled, "+
			"settledDays, idleDays), not both")
	case in.IDs == nil && !filter:
		return nil, apitypes.Fail(apitypes.ErrorCodeInvalidRequest, "ids or a filter (project, status, settled, "+
			"settledDays, idleDays)")
	}
	if in.Status != "" && !slices.Contains(apitypes.SessionStatusValues, apitypes.SessionStatus(in.Status)) {
		return nil, apitypes.Invalid("status")
	}
	if in.SettledDays != nil && (*in.SettledDays < 0 || *in.SettledDays > maxDays) {
		return nil, apitypes.Invalid("settledDays")
	}
	if in.IdleDays != nil && (*in.IdleDays < 0 || *in.IdleDays > maxDays) {
		return nil, apitypes.Invalid("idleDays")
	}
	projectID := ""
	if in.Project != "" {
		list, err := s.projectsOf(ctx, in.Project)
		if err != nil {
			return nil, err
		}
		projectID = list[0].ID
	}
	list, err := s.Sessions.List(ctx, projectID, false)
	if err != nil {
		return nil, err
	}
	item := func(se apitypes.SessionSummary) apitypes.ChatProposalItem {
		return apitypes.ChatProposalItem{ID: se.ID, Title: se.Title, ProjectID: se.ProjectID}
	}
	out := []apitypes.ChatProposalItem{}
	if in.IDs != nil {
		byID := map[string]apitypes.SessionSummary{}
		for _, se := range list.Items {
			byID[se.ID] = se
		}
		for _, id := range dedupe(in.IDs) {
			se, ok := byID[id]
			switch {
			case !ok:
				return nil, apitypes.Fail(apitypes.ErrorCodeNotFound, "no session "+id+" (archived or unknown)")
			case se.ParentID != "":
				return nil, apitypes.Fail(apitypes.ErrorCodeInvalidRequest, "session "+id+
					" was started by another session and goes with it")
			}
			out = append(out, item(se))
		}
		return out, nil
	}
	items := slices.Clone(list.Items)
	slices.SortFunc(items, func(x, y apitypes.SessionSummary) int {
		return cmp.Or(y.LastActivityAt.Compare(x.LastActivityAt), cmp.Compare(x.ID, y.ID))
	})
	var settledBefore, idleBefore time.Time
	if in.SettledDays != nil {
		settledBefore = s.now().Add(-time.Duration(*in.SettledDays) * 24 * time.Hour)
	}
	if in.IdleDays != nil {
		idleBefore = s.now().Add(-time.Duration(*in.IdleDays) * 24 * time.Hour)
	}
	for _, se := range items {
		if se.ParentID != "" || projectID != "" && se.ProjectID != projectID ||
			in.Status != "" && string(se.Status) != in.Status ||
			in.Settled != nil && se.Settled != *in.Settled ||
			action == apitypes.ChatProposalActionArchive && se.Pinned ||
			in.SettledDays != nil && (se.SettledAt == nil || !se.SettledAt.Before(settledBefore)) ||
			in.IdleDays != nil && !se.LastActivityAt.Before(idleBefore) {
			continue
		}
		out = append(out, item(se))
	}
	return out, nil
}

// proposeSchedules resolves schedule ids.
func (s *Service) proposeSchedules(ctx context.Context, ids []string) ([]apitypes.ChatProposalItem, error) {
	if len(ids) == 0 {
		return nil, apitypes.Invalid("ids")
	}
	list, err := s.Schedules.List(ctx)
	if err != nil {
		return nil, err
	}
	byID := map[string]apitypes.Schedule{}
	for _, v := range list.Items {
		byID[v.ID] = v
	}
	out := []apitypes.ChatProposalItem{}
	for _, id := range dedupe(ids) {
		v, ok := byID[id]
		if !ok {
			return nil, apitypes.Fail(apitypes.ErrorCodeNotFound, "no schedule "+id)
		}
		out = append(out, apitypes.ChatProposalItem{ID: v.ID, Title: v.Name})
	}
	return out, nil
}

// proposeIdeas resolves idea ids over every project's ideas.
func (s *Service) proposeIdeas(ctx context.Context, ids []string) ([]apitypes.ChatProposalItem, error) {
	if len(ids) == 0 {
		return nil, apitypes.Invalid("ids")
	}
	all, err := s.Projects.List(ctx)
	if err != nil {
		return nil, err
	}
	byID := map[string]ideas.Idea{}
	for _, p := range all {
		list, err := s.Ideas.List(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		for _, i := range list {
			byID[i.ID] = i
		}
	}
	out := []apitypes.ChatProposalItem{}
	for _, id := range dedupe(ids) {
		i, ok := byID[id]
		if !ok {
			return nil, apitypes.Fail(apitypes.ErrorCodeNotFound, "no idea "+id)
		}
		out = append(out, apitypes.ChatProposalItem{ID: i.ID, Title: i.Text, ProjectID: i.ProjectID})
	}
	return out, nil
}

// proposeNewIdeas checks idea_create's texts as ideas.Service keeps them: trimmed, 1 to ideas.MaxText characters,
// for one project. An item's id is its index.
func (s *Service) proposeNewIdeas(ctx context.Context, project string, texts []string) ([]apitypes.ChatProposalItem,
	error) {
	if project == "" {
		return nil, apitypes.Invalid("project")
	}
	if len(texts) == 0 {
		return nil, apitypes.Invalid("texts")
	}
	list, err := s.projectsOf(ctx, project)
	if err != nil {
		return nil, err
	}
	out := make([]apitypes.ChatProposalItem, 0, len(texts))
	for i, t := range texts {
		t, err := ideas.Clean(t)
		if err != nil {
			return nil, apitypes.Fail(apitypes.ErrorCodeInvalidRequest, "texts: each 1 to "+
				strconv.Itoa(ideas.MaxText)+" characters")
		}
		out = append(out, apitypes.ChatProposalItem{ID: strconv.Itoa(i), Title: t, ProjectID: list[0].ID})
	}
	return out, nil
}

// proposeSession checks session_create's arguments as the start will (sessions.Service.StartFromChat), so the agent
// hears of a mistake while it can still correct it. The one item holds all the start needs: the title as the session
// will have it, the prompt as given, secrets in both masked, and the repositories' ids, every one of the project when
// none is named.
func (s *Service) proposeSession(ctx context.Context, in proposeIn) ([]apitypes.ChatProposalItem, error) {
	refuse := func(detail string) error { return apitypes.Fail(apitypes.ErrorCodeInvalidRequest, detail) }
	if in.Project == "" {
		return nil, refuse("session_create needs a project, by name or id")
	}
	kind := apitypes.SessionKind(in.Kind)
	if kind != apitypes.SessionKindSpec && kind != apitypes.SessionKindBuild {
		return nil, refuse("kind must be spec or build")
	}
	// Masked before OwnerTitle cuts it: a token cut short may no longer be recognised.
	title, ok := sessions.OwnerTitle(redact.String(in.Title))
	if !ok {
		return nil, refuse("title must be one line of plain text, not blank")
	}
	prompt := redact.String(in.Prompt)
	// Any valid client id: the start's own is made from the proposal's id.
	if _, ok := sessions.ValidMessage("proposal", prompt); !ok {
		return nil, refuse("prompt must not be blank and at most " + strconv.Itoa(event.MaxText>>10) +
			" KiB as a JSON string")
	}
	list, err := s.projectsOf(ctx, in.Project)
	if err != nil {
		return nil, err
	}
	repos, err := s.Projects.Repos(ctx, list[0].ID)
	if err != nil {
		return nil, err
	}
	ids, err := sessions.ResolveRepos(repos, in.Repos)
	if err != nil {
		return nil, err
	}
	if len(in.Repos) == 0 {
		for _, r := range repos {
			ids = append(ids, r.ID)
		}
	}
	return []apitypes.ChatProposalItem{{ID: "0", Title: title, ProjectID: list[0].ID, Kind: kind, Prompt: prompt,
		RepoIds: ids}}, nil
}

// projectNames maps every project's id to its name.
func (s *Service) projectNames(ctx context.Context) (map[string]string, error) {
	all, err := s.Projects.List(ctx)
	if err != nil {
		return nil, err
	}
	names := make(map[string]string, len(all))
	for _, p := range all {
		names[p.ID] = p.Name
	}
	return names, nil
}

// dedupe is the ids in their order, each once.
func dedupe(ids []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}
