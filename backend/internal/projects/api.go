package projects

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/httpapi"
	"github.com/trick77/flow/internal/layout"
	"github.com/trick77/flow/internal/store"
)

var nowFunc = time.Now

// Sandboxes is what the projects area needs of the sandboxes area.
type Sandboxes interface {
	// SetupProject brings a new project into the sandbox in the background (its checkouts and setup scripts),
	// bringing the sandbox up when it is not.
	SetupProject(projectID string)
	// Delete runs rows (the project's removal) with no bring-up or setup of the project in between; an
	// *apitypes.Error (sandbox_busy) when one holds the sandbox or the project.
	// rows' error is returned as is. The sandbox stays: the other projects live in it.
	Delete(ctx context.Context, projectID string, rows func(context.Context) error) error
	// RemoveRepo runs rows (a repository's removal) with no bring-up or setup of the project in between, as Delete
	// does, and starts the repository's cleanup; rows' error is returned as is.
	RemoveRepo(ctx context.Context, projectID, repoID string, rows func(context.Context) error) error
}

// MCPServers is what the projects area needs of the mcp area.
type MCPServers interface {
	// ActiveIDs is project id → the ids of the servers active there, sorted; a project without any is absent.
	ActiveIDs(ctx context.Context) (map[string][]string, error)
}

// API implements httpapi.Projects (list, create, get, rename, delete, add and remove a repository, retry the setup;
// the rest answer not_implemented).
type API struct {
	httpapi.NotImplemented
	Store     Store
	Sandboxes Sandboxes
	// DefaultBranch finds a repository's default branch; RemoteDefaultBranch by default.
	DefaultBranch func(ctx context.Context, fullName string) (string, error)
	// ActiveSessions counts a project's sessions that are not archived: a delete is refused while one exists. nil
	// counts none.
	ActiveSessions func(ctx context.Context, projectID string) (int, error)
	// Publish sends an app event (project.updated, project.removed); nil: none.
	Publish func(apitypes.AppEvent)
	// Retry gives a project's failed setup scripts a new attempt and starts them (sandboxes.Manager.RetrySetup): an
	// *apitypes.Error conflict when none failed. nil: retrySetup answers not_implemented.
	Retry func(ctx context.Context, projectID string) error
	// MCP names the MCP servers active in each project (Project.mcpServerIds); nil: none anywhere.
	MCP MCPServers

	// mu guards writing, each project's lock (lock).
	mu      sync.Mutex
	writing map[string]*writeLock
}

// writeLock is one project's lock for its update and delete; n counts its holders and waiters.
type writeLock struct {
	mu sync.Mutex
	n  int
}

// lock serializes a project's update and delete, each from its write through its event: an update's project.updated
// must never follow the delete's project.removed (a browser would show the deleted project again). Returns the
// unlock; the last one drops the entry.
func (a *API) lock(id string) func() {
	a.mu.Lock()
	if a.writing == nil {
		a.writing = map[string]*writeLock{}
	}
	l, ok := a.writing[id]
	if !ok {
		l = &writeLock{}
		a.writing[id] = l
	}
	l.n++
	a.mu.Unlock()
	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		a.mu.Lock()
		if l.n--; l.n == 0 {
			delete(a.writing, id)
		}
		a.mu.Unlock()
	}
}

// setupStates maps a repository's SetupStatus to the API's state.
var setupStates = map[string]apitypes.SetupState{SetupNone: apitypes.SetupStateNone,
	SetupRunning: apitypes.SetupStateRunning, SetupDone: apitypes.SetupStateDone, SetupFailed: apitypes.SetupStateFailed}

// setupRank orders the states for the project's: the worst repository's.
var setupRank = map[apitypes.SetupState]int{apitypes.SetupStateNone: 0, apitypes.SetupStateDone: 1,
	apitypes.SetupStateRunning: 2, apitypes.SetupStateFailed: 3}

// projectSetup is the API's view of the repositories' setup states.
func projectSetup(repos []Repo) apitypes.ProjectSetup {
	out := apitypes.ProjectSetup{State: apitypes.SetupStateNone, Repos: []apitypes.ProjectRepoSetup{}}
	for _, r := range repos {
		st, ok := setupStates[r.SetupStatus]
		if !ok {
			st = apitypes.SetupStateNone
		}
		out.Repos = append(out.Repos, apitypes.ProjectRepoSetup{Repo: r.FullName, State: st})
		if setupRank[st] > setupRank[out.State] {
			out.State = st
		}
	}
	return out
}

// PublishProject sends project.updated with the project as it is now (its setup state changed); a project that cannot
// be read (deleted meanwhile) sends nothing.
func (a *API) PublishProject(ctx context.Context, projectID string) {
	p, err := a.Store.Get(ctx, projectID)
	if err != nil {
		return
	}
	ap, err := a.project(ctx, p)
	if err != nil {
		return
	}
	a.publish(apitypes.AppEvent{Kind: apitypes.AppEventKindProjectUpdated, Project: &ap, ProjectID: ap.ID})
}

// RetrySetup implements httpapi.Projects: the failed setup scripts run again as a new attempt, in the background.
func (a *API) RetrySetup(w http.ResponseWriter, r *http.Request) {
	if a.Retry == nil {
		a.NotImplemented.RetrySetup(w, r)
		return
	}
	id := r.PathValue("projectId")
	if _, err := a.Store.Get(r.Context(), id); err != nil {
		if errors.Is(err, ErrNotFound) {
			err = apitypes.Fail(apitypes.ErrorCodeNotFound, "")
		}
		httpapi.WriteError(w, err)
		return
	}
	if err := a.Retry(r.Context(), id); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	p, err := a.Store.Get(r.Context(), id)
	if err == nil {
		var ap apitypes.Project
		if ap, err = a.project(r.Context(), p); err == nil {
			httpapi.WriteJSON(w, http.StatusAccepted, ap)
			return
		}
	}
	httpapi.WriteError(w, err)
}

func (a *API) publish(e apitypes.AppEvent) {
	if a.Publish != nil {
		a.Publish(e)
	}
}

var repoRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}/[A-Za-z0-9._-]{1,100}$`)

// NormalizeRepo turns owner/name or an https clone URL of github.com into owner/name. Private repositories need the
// GitHub connection: flowd clones through git's credential helper, which serves the connection's token.
func NormalizeRepo(s string) (string, bool) {
	s = strings.TrimSpace(s)
	for _, p := range []string{"https://github.com/", "http://github.com/", "github.com/"} {
		s = strings.TrimPrefix(s, p)
	}
	s = strings.TrimSuffix(strings.TrimSuffix(s, "/"), ".git")
	if !repoRE.MatchString(s) || strings.HasSuffix(s, ".") {
		return "", false
	}
	return s, true
}

// StatusError is RemoteDefaultBranch's answer for a refused lookup: GitHub answers 401 for a private repository
// (or none) asked anonymously.
type StatusError struct {
	Repo   string
	Status int
}

func (e *StatusError) Error() string { return fmt.Sprintf("%s: status %d", e.Repo, e.Status) }

// HTTPStatus is the status GitHub answered.
func (e *StatusError) HTTPStatus() int { return e.Status }

// RemoteDefaultBranch asks github.com anonymously (git's smart HTTP ref advertisement) which branch HEAD names: the
// lookup for public repositories, and for every one while GitHub is not connected (github.Service.DefaultBranch).
func RemoteDefaultBranch(base string, client *http.Client) func(ctx context.Context, fullName string) (string, error) {
	return func(ctx context.Context, fullName string) (string, error) {
		ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+fullName+".git/info/refs?service=git-upload-pack", nil)
		if err != nil {
			return "", err
		}
		resp, err := client.Do(req)
		if err != nil {
			return "", err
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			return "", &StatusError{Repo: fullName, Status: resp.StatusCode}
		}
		br := bufio.NewReader(io.LimitReader(resp.Body, 1<<20))
		for {
			line, err := br.ReadString('\n')
			if _, ref, ok := strings.Cut(line, "symref=HEAD:refs/heads/"); ok {
				// The branch ends at the next capability (space), the capability list's NUL or the line's end.
				if i := strings.IndexAny(ref, " \x00\r\n"); i >= 0 {
					ref = ref[:i]
				}
				if ref != "" {
					return ref, nil
				}
				return "", fmt.Errorf("%s: no HEAD in the ref advertisement", fullName)
			}
			if err != nil {
				return "", fmt.Errorf("%s: no HEAD in the ref advertisement", fullName)
			}
		}
	}
}

// activeMCP is project id → its active MCP server ids, read once for a whole list.
func (a *API) activeMCP(ctx context.Context) (map[string][]string, error) {
	if a.MCP == nil {
		return nil, nil
	}
	return a.MCP.ActiveIDs(ctx)
}

func (a *API) project(ctx context.Context, p Project) (apitypes.Project, error) {
	mcp, err := a.activeMCP(ctx)
	if err != nil {
		return apitypes.Project{}, err
	}
	return a.projectWith(ctx, p, mcp)
}

func (a *API) projectWith(ctx context.Context, p Project, mcp map[string][]string) (apitypes.Project, error) {
	repos, err := a.Store.Repos(ctx, p.ID)
	if err != nil {
		return apitypes.Project{}, err
	}
	archived, err := a.Store.ArchivedSessions(ctx, p.ID)
	if err != nil {
		return apitypes.Project{}, err
	}
	out := apitypes.Project{ID: p.ID, Name: p.Name, CreatedAt: p.CreatedAt, Repos: []apitypes.ProjectRepo{},
		Setup: projectSetup(repos), DefaultModel: p.DefaultModel,
		Color: apitypes.ProjectColor(p.Color), Kind: apitypes.ProjectKind(p.Kind),
		MCPServerIds: slices.Clone(mcp[p.ID])}
	if out.MCPServerIds == nil {
		out.MCPServerIds = []string{}
	}
	for _, r := range repos {
		out.Repos = append(out.Repos, apitypes.ProjectRepo{ID: r.ID, FullName: r.FullName, DefaultBranch: r.DefaultBranch,
			ArchivedSessions: archived[r.ID]})
	}
	return out, nil
}

// ListProjects implements httpapi.Projects.
func (a *API) ListProjects(w http.ResponseWriter, r *http.Request) {
	ps, err := a.Store.List(r.Context())
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	mcp, err := a.activeMCP(r.Context())
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	out := apitypes.ProjectList{Items: []apitypes.Project{}}
	for _, p := range ps {
		ap, err := a.projectWith(r.Context(), p, mcp)
		if err != nil {
			httpapi.WriteError(w, err)
			return
		}
		out.Items = append(out.Items, ap)
	}
	httpapi.WriteJSON(w, http.StatusOK, out)
}

// GetProject implements httpapi.Projects.
func (a *API) GetProject(w http.ResponseWriter, r *http.Request) {
	p, err := a.Store.Get(r.Context(), r.PathValue("projectId"))
	if errors.Is(err, ErrNotFound) {
		httpapi.WriteError(w, apitypes.Fail(apitypes.ErrorCodeNotFound, ""))
		return
	}
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	ap, err := a.project(r.Context(), p)
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, ap)
}

// validName is a project's name trimmed, and whether it is one: not empty, at most 64 characters (as the forms and
// their messages count).
func validName(s string) (string, bool) {
	s = strings.TrimSpace(s)
	return s, s != "" && utf8.RuneCountInString(s) <= 64
}

// checkRepo is raw as a repository of a project whose other repositories use the directories in dirs: its owner/name
// and default branch; its directory joins dirs. Repositories become directories named after them (layout.RepoDir): a
// name that is no directory name or a directory another repository uses (the same repository again included) is
// refused here, before anything reaches a sandbox, as invalid_request on field with raw as detail. Setup job ids are
// short whatever the names (layout.SetupJobID). The lookup's own *apitypes.Error comes back on field, any other
// lookup failure as upstream.
func (a *API) checkRepo(ctx context.Context, raw, field string, dirs map[string]bool) (full, branch string, err error) {
	full, ok := NormalizeRepo(raw)
	dir, valid := layout.RepoDir(full)
	if !ok || !valid || dirs[dir] {
		return "", "", &apitypes.Error{Code: apitypes.ErrorCodeInvalidRequest, Field: field, Detail: raw}
	}
	dirs[dir] = true
	branch, err = a.DefaultBranch(ctx, full)
	var ae *apitypes.Error
	switch {
	case err != nil && !errors.As(err, &ae):
		err = apitypes.Fail(apitypes.ErrorCodeUpstream, err.Error())
	case err != nil && ae.Field != "":
		// The lookup names the field of a new project's repositories; the request's own field is answered.
		cp := *ae
		cp.Field = field
		err = &cp
	}
	if err != nil {
		return "", "", err
	}
	return full, branch, nil
}

// CreateProject implements httpapi.Projects: the project, its repositories with their default branches, and the
// start of its setup in the sandbox when it has any.
func (a *API) CreateProject(w http.ResponseWriter, r *http.Request) {
	var in apitypes.ProjectCreate
	if err := httpapi.Decode(r, &in); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	name, ok := validName(in.Name)
	if !ok {
		httpapi.WriteError(w, apitypes.Invalid("name"))
		return
	}
	// A scratch project is made without a repository; both refusals come before any repository lookup.
	kind := in.Kind
	if kind == "" {
		kind = apitypes.ProjectKindStandard
	}
	if !slices.Contains(apitypes.ProjectKindValues, kind) {
		httpapi.WriteError(w, apitypes.Invalid("kind"))
		return
	}
	if kind == apitypes.ProjectKindScratch && len(in.Repos) > 0 {
		httpapi.WriteError(w, apitypes.Invalid("repos"))
		return
	}
	p := Project{ID: store.NewID(), Name: name, Kind: string(kind)}
	p.Dir = layout.ProjectDir(name, p.ID)
	// The delete's cleanup job is named after the directory (layout.CleanupJobID): one flowd would refuse would leave
	// the project's work behind for good, so such a project is never made.
	if _, _, ok := layout.ParseCleanupJobID(layout.CleanupJobID(p.Dir, math.MaxInt32)); !ok {
		httpapi.WriteError(w, apitypes.Invalid("name"))
		return
	}
	dirs := map[string]bool{}
	var repos []Repo
	for _, raw := range in.Repos {
		full, branch, err := a.checkRepo(r.Context(), raw, "repos", dirs)
		if err != nil {
			httpapi.WriteError(w, err)
			return
		}
		repos = append(repos, Repo{ID: store.NewID(), ProjectID: p.ID, FullName: full, DefaultBranch: branch})
	}
	if err := a.Store.Create(r.Context(), p, repos); err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			httpapi.WriteError(w, &apitypes.Error{Code: apitypes.ErrorCodeConflict, Field: "name"})
			return
		}
		httpapi.WriteError(w, err)
		return
	}
	// The rows are written: their event and setup follow even when the client went away meanwhile.
	ctx, cancel := afterWrite(r)
	defer cancel()
	id := p.ID
	p, err := a.Store.Get(ctx, id)
	var ap apitypes.Project
	if err == nil {
		ap, err = a.project(ctx, p)
	}
	// Without a repository there is nothing to clone or run: the sandbox is not brought up for it.
	if err != nil {
		if len(repos) > 0 {
			a.Sandboxes.SetupProject(id)
		}
		httpapi.WriteError(w, err)
		return
	}
	// The project's event goes out before its setup starts: a setup that fails at once would otherwise be followed by
	// this event's older state.
	a.publish(apitypes.AppEvent{Kind: apitypes.AppEventKindProjectUpdated, Project: &ap, ProjectID: ap.ID})
	if len(repos) > 0 {
		a.Sandboxes.SetupProject(id)
	}
	httpapi.WriteJSON(w, http.StatusCreated, ap)
}

// AddProjectRepo implements httpapi.Projects: one more repository for an existing project, and the start of its setup in
// the sandbox (the project's other repositories, set up already, are left as they are). In this order: not_found for a
// missing project; invalid_request on fullName for a name that is no repository, one the project has or one whose
// directory another of its repositories uses (checkRepo); the default branch's lookup errors as CreateProject
// answers them; then the repository's row, the project's event and its setup. A stopped sandbox is brought up, as for
// a new project. A repository removed before is added again at once: its setup finishes the earlier removal's cleanup
// before it clones (sandboxes.Manager.syncProject).
func (a *API) AddProjectRepo(w http.ResponseWriter, r *http.Request) {
	var in apitypes.ProjectRepoAdd
	if err := httpapi.Decode(r, &in); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	id := r.PathValue("projectId")
	defer a.lock(id)()
	if _, err := a.Store.Get(r.Context(), id); err != nil {
		if errors.Is(err, ErrNotFound) {
			err = apitypes.Fail(apitypes.ErrorCodeNotFound, "")
		}
		httpapi.WriteError(w, err)
		return
	}
	repos, err := a.Store.Repos(r.Context(), id)
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	dirs := map[string]bool{}
	for _, repo := range repos {
		if dir, ok := layout.RepoDir(repo.FullName); ok {
			dirs[dir] = true
		}
	}
	full, branch, err := a.checkRepo(r.Context(), in.FullName, "fullName", dirs)
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	if err := a.Store.AddRepo(r.Context(), Repo{ID: store.NewID(), ProjectID: id, FullName: full,
		DefaultBranch: branch}); err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			err = &apitypes.Error{Code: apitypes.ErrorCodeInvalidRequest, Field: "fullName", Detail: in.FullName}
		}
		httpapi.WriteError(w, err)
		return
	}
	// The row is written: its event and setup follow even when the client went away meanwhile.
	ctx, cancel := afterWrite(r)
	defer cancel()
	// Read again: the add made a scratch project standard.
	p, err := a.Store.Get(ctx, id)
	var ap apitypes.Project
	if err == nil {
		ap, err = a.project(ctx, p)
	}
	if err != nil {
		a.Sandboxes.SetupProject(id)
		httpapi.WriteError(w, err)
		return
	}
	// The event goes out before the setup starts, as for a new project (CreateProject).
	a.publish(apitypes.AppEvent{Kind: apitypes.AppEventKindProjectUpdated, Project: &ap, ProjectID: ap.ID})
	a.Sandboxes.SetupProject(p.ID)
	httpapi.WriteJSON(w, http.StatusOK, ap)
}

// afterWriteWait bounds the reads for a write's event once the write committed.
const afterWriteWait = 5 * time.Second

// afterWrite is the context for what follows a committed write (its event): the request's values without its
// cancellation, so a client that disconnects does not lose the event, bounded by afterWriteWait.
func afterWrite(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(r.Context()), afterWriteWait)
}

// UpdateProject implements httpapi.Projects: renames the project, sets or clears its default model and sets its badge
// colour. In this order: not_found for a missing project; invalid_request for a field that is no name, default model
// or colour; then the set fields in one write (conflict when another project has the name). Renaming a scratch project
// makes it standard, in the same write. Absent fields leave the project as it is (with none, the answer is the project
// and no event goes out). The name is display only: the sandbox, its directories and the sessions go by id.
func (a *API) UpdateProject(w http.ResponseWriter, r *http.Request) {
	// Pointers, unlike the generated type's omitempty strings: an absent field is no change, an empty name refused,
	// an empty default model cleared.
	var in struct {
		Name         *string `json:"name"`
		DefaultModel *string `json:"defaultModel"`
		Color        *string `json:"color"`
	}
	if err := httpapi.Decode(r, &in); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	id := r.PathValue("projectId")
	changed := in.Name != nil || in.DefaultModel != nil || in.Color != nil
	defer a.lock(id)()
	ctx := r.Context()
	p, err := a.Store.Get(ctx, id)
	if err == nil && changed {
		patch := Patch{DefaultModel: in.DefaultModel, Color: in.Color}
		if in.Name != nil {
			name, ok := validName(*in.Name)
			if !ok {
				httpapi.WriteError(w, apitypes.Invalid("name"))
				return
			}
			patch.Name = &name
			// A scratch project the owner renames is one to keep, no longer a throwaway.
			if p.Kind == string(apitypes.ProjectKindScratch) && name != p.Name {
				standard := string(apitypes.ProjectKindStandard)
				patch.Kind = &standard
			}
		}
		if in.DefaultModel != nil && !apitypes.ValidDefaultModel(*in.DefaultModel) {
			httpapi.WriteError(w, apitypes.Invalid("defaultModel"))
			return
		}
		if in.Color != nil && !slices.Contains(apitypes.ProjectColorValues, apitypes.ProjectColor(*in.Color)) {
			httpapi.WriteError(w, apitypes.Invalid("color"))
			return
		}
		if err = a.Store.Update(ctx, id, patch); err != nil && strings.Contains(err.Error(), "UNIQUE") {
			httpapi.WriteError(w, &apitypes.Error{Code: apitypes.ErrorCodeConflict, Field: "name"})
			return
		}
		if err == nil {
			// The row is written: its event follows even when the client went away meanwhile.
			var cancel context.CancelFunc
			ctx, cancel = afterWrite(r)
			defer cancel()
			p, err = a.Store.Get(ctx, id)
		}
	}
	if errors.Is(err, ErrNotFound) {
		err = apitypes.Fail(apitypes.ErrorCodeNotFound, "")
	}
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	ap, err := a.project(ctx, p)
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	if changed {
		a.publish(apitypes.AppEvent{Kind: apitypes.AppEventKindProjectUpdated, Project: &ap, ProjectID: ap.ID})
	}
	httpapi.WriteJSON(w, http.StatusOK, ap)
}

// DeleteProject implements httpapi.Projects: refused while a session of the project is not archived (the owner
// archives first: archiving is the owner's drop of a session's work, one by one and confirmed; a delete would drop it
// unasked); then the project's rows go with its archived sessions, while no bring-up runs. The sandbox stays.
func (a *API) DeleteProject(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("projectId")
	defer a.lock(id)()
	if _, err := a.Store.Get(r.Context(), id); err != nil {
		if errors.Is(err, ErrNotFound) {
			err = apitypes.Fail(apitypes.ErrorCodeNotFound, "")
		}
		httpapi.WriteError(w, err)
		return
	}
	if a.ActiveSessions != nil {
		n, err := a.ActiveSessions(r.Context(), id)
		if err != nil {
			httpapi.WriteError(w, err)
			return
		}
		if n > 0 {
			httpapi.WriteError(w, apitypes.Fail(apitypes.ErrorCodeProjectHasSessions, ""))
			return
		}
	}
	rows := func(ctx context.Context) error {
		if err := a.Store.Delete(ctx, id); err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		return nil
	}
	if err := a.Sandboxes.Delete(r.Context(), id, rows); err != nil {
		if errors.Is(err, ErrHasSessions) {
			err = apitypes.Fail(apitypes.ErrorCodeProjectHasSessions, "")
		}
		httpapi.WriteError(w, err)
		return
	}
	a.publish(apitypes.AppEvent{Kind: apitypes.AppEventKindProjectRemoved, ProjectID: id})
	w.WriteHeader(http.StatusNoContent)
}

// RemoveProjectRepo implements httpapi.Projects: refused while a session that is not archived has a worktree of the
// repository (the owner archives first, as for a project's delete); then the repository's row goes with the archived
// sessions that had a worktree of it, while no bring-up or setup of the project runs, and its checkout is removed in
// the background (sandboxes.Manager.RemoveRepo). In this order: not_found for a project without such a repository,
// read before the sandbox is asked (no lock is taken for it);
// then sandbox_busy while a bring-up or a setup of the project holds a lock; then repo_in_use, decided in the
// removal's transaction, which checks not_found again (a race). sandbox_busy is not answered while only a
// repository cleanup of the project holds its lock: the removal waits for it. After the commit, session.removed for
// each deleted archived session, then project.updated.
func (a *API) RemoveProjectRepo(w http.ResponseWriter, r *http.Request) {
	id, repoID := r.PathValue("projectId"), r.PathValue("repoId")
	defer a.lock(id)()
	if err := a.checkRemoval(r.Context(), id, repoID); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	var removed []string
	rows := func(ctx context.Context) error {
		ids, err := a.Store.RemoveRepo(ctx, id, repoID)
		removed = ids
		return err
	}
	if err := a.Sandboxes.RemoveRepo(r.Context(), id, repoID, rows); err != nil {
		switch {
		case errors.Is(err, ErrNotFound):
			err = apitypes.Fail(apitypes.ErrorCodeNotFound, "")
		case errors.Is(err, ErrRepoInUse):
			err = apitypes.Fail(apitypes.ErrorCodeRepoInUse, "")
		}
		httpapi.WriteError(w, err)
		return
	}
	// The rows are gone: the events follow even when the client went away meanwhile. The deleted archived sessions
	// first, as an archive's session.removed: another client's archived list drops them.
	for _, sid := range removed {
		a.publish(apitypes.AppEvent{Kind: apitypes.AppEventKindSessionRemoved, SessionID: sid})
	}
	ctx, cancel := afterWrite(r)
	defer cancel()
	a.PublishProject(ctx, id)
	w.WriteHeader(http.StatusNoContent)
}

// checkRemoval is RemoveProjectRepo's refusals that need no lock: not_found for a missing project or a repository it
// does not have.
func (a *API) checkRemoval(ctx context.Context, projectID, repoID string) error {
	if _, err := a.Store.Get(ctx, projectID); err != nil {
		if errors.Is(err, ErrNotFound) {
			err = apitypes.Fail(apitypes.ErrorCodeNotFound, "")
		}
		return err
	}
	repo, err := a.Store.Repo(ctx, repoID)
	if errors.Is(err, ErrNotFound) || (err == nil && repo.ProjectID != projectID) {
		return apitypes.Fail(apitypes.ErrorCodeNotFound, "")
	}
	return err
}
