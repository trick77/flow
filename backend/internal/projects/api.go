package projects

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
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
	// Setup starts preparing a new project's sandbox in the background.
	Setup(projectID string)
	// Describe is the project's sandbox as the API shows it.
	Describe(ctx context.Context, projectID string) apitypes.Sandbox
	// Delete stops and deletes the project's sandbox instance and keeps anything from bringing it up again; an
	// *apitypes.Error (sandbox_busy, sandbox_unavailable) when it cannot. Then rows removes the project's rows with
	// no bring-up in between; its error is returned as is, the project left usable without an instance.
	Delete(ctx context.Context, projectID string, rows func(context.Context) error) error
}

// API implements httpapi.Projects (list, create, get, rename, delete; the rest answer not_implemented).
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

func (a *API) project(ctx context.Context, p Project) (apitypes.Project, error) {
	repos, err := a.Store.Repos(ctx, p.ID)
	if err != nil {
		return apitypes.Project{}, err
	}
	out := apitypes.Project{ID: p.ID, Name: p.Name, CreatedAt: p.CreatedAt, Repos: []apitypes.ProjectRepo{},
		Sandbox: a.Sandboxes.Describe(ctx, p.ID), DefaultModel: p.DefaultModel, Color: apitypes.ProjectColor(p.Color)}
	for _, r := range repos {
		out.Repos = append(out.Repos, apitypes.ProjectRepo{ID: r.ID, FullName: r.FullName, DefaultBranch: r.DefaultBranch})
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
	out := apitypes.ProjectList{Items: []apitypes.Project{}}
	for _, p := range ps {
		ap, err := a.project(r.Context(), p)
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

// CreateProject implements httpapi.Projects: the project, its repositories with their default branches, and the
// start of its sandbox's setup.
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
	if len(in.Repos) == 0 {
		httpapi.WriteError(w, apitypes.Invalid("repos"))
		return
	}
	p := Project{ID: store.NewID(), Name: name}
	p.Dir = layout.ProjectDir(name, p.ID)
	// Repositories become directories named after them (layout.RepoDir): a name that is no directory name, two
	// repositories that would share one, or one whose setup job id would be no name, are refused here, before
	// anything reaches a sandbox.
	dirs := map[string]bool{}
	var repos []Repo
	for _, raw := range in.Repos {
		full, ok := NormalizeRepo(raw)
		dir, valid := layout.RepoDir(full)
		if !ok || !valid || dirs[dir] || !layout.ValidName(layout.SetupJobID(p.Dir, dir)) {
			httpapi.WriteError(w, &apitypes.Error{Code: apitypes.ErrorCodeInvalidRequest, Field: "repos", Detail: raw})
			return
		}
		dirs[dir] = true
		branch, err := a.DefaultBranch(r.Context(), full)
		var ae *apitypes.Error
		if err != nil && !errors.As(err, &ae) {
			err = apitypes.Fail(apitypes.ErrorCodeUpstream, err.Error())
		}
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
	p, err := a.Store.Get(r.Context(), p.ID)
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	ap, err := a.project(r.Context(), p)
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	// The project's event goes out before its setup starts: a browser drops a sandbox.updated of a project it does
	// not know yet, and a bring-up that fails at once would otherwise be followed by this event's older state.
	a.publish(apitypes.AppEvent{Kind: apitypes.AppEventKindProjectUpdated, Project: &ap, ProjectID: ap.ID})
	a.Sandboxes.Setup(p.ID)
	ap.Sandbox = a.Sandboxes.Describe(r.Context(), p.ID)
	httpapi.WriteJSON(w, http.StatusCreated, ap)
}

// UpdateProject implements httpapi.Projects: renames the project and sets or clears its default model. In this order:
// not_found for a missing project; sandbox_busy while it is being deleted, when either field was sent; invalid_request
// for a field that is no name or default model; then both fields in one write (conflict when another project has the
// name). Absent fields leave the project as it is (with neither, the answer is the project and no event goes out). The
// name is display only: the sandbox, its directories and the sessions go by id.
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
	p, err := a.Store.Get(r.Context(), id)
	if err == nil && changed {
		// A project on its way out is not changed: the change's project.updated could follow the delete's
		// project.removed and bring the project back in every list.
		if a.Sandboxes.Describe(r.Context(), id).State == apitypes.SandboxStateDeleting {
			httpapi.WriteError(w, apitypes.Fail(apitypes.ErrorCodeSandboxBusy, ""))
			return
		}
		patch := Patch{DefaultModel: in.DefaultModel, Color: in.Color}
		if in.Name != nil {
			name, ok := validName(*in.Name)
			if !ok {
				httpapi.WriteError(w, apitypes.Invalid("name"))
				return
			}
			patch.Name = &name
		}
		if in.DefaultModel != nil && !apitypes.ValidDefaultModel(*in.DefaultModel) {
			httpapi.WriteError(w, apitypes.Invalid("defaultModel"))
			return
		}
		if in.Color != nil && !slices.Contains(apitypes.ProjectColorValues, apitypes.ProjectColor(*in.Color)) {
			httpapi.WriteError(w, apitypes.Invalid("color"))
			return
		}
		if err = a.Store.Update(r.Context(), id, patch); err != nil && strings.Contains(err.Error(), "UNIQUE") {
			httpapi.WriteError(w, &apitypes.Error{Code: apitypes.ErrorCodeConflict, Field: "name"})
			return
		}
		if err == nil {
			p, err = a.Store.Get(r.Context(), id)
		}
	}
	if errors.Is(err, ErrNotFound) {
		err = apitypes.Fail(apitypes.ErrorCodeNotFound, "")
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
	if changed {
		a.publish(apitypes.AppEvent{Kind: apitypes.AppEventKindProjectUpdated, Project: &ap, ProjectID: ap.ID})
	}
	httpapi.WriteJSON(w, http.StatusOK, ap)
}

// DeleteProject implements httpapi.Projects: refused while a session of the project is not archived (the owner
// archives first: archiving is the owner's drop of a session's work, one by one and confirmed; a delete would drop it
// unasked); then the sandbox instance goes, then the project's rows with its archived sessions.
func (a *API) DeleteProject(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("projectId")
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
