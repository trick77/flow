// Package deploy registers deploy servers (Docker hosts running the deploy agent) and talks to them: what runs there,
// which of it belongs to a project, and starting and following a deploy. Flow stores nothing about what runs where;
// it asks the agents every time.
package deploy

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/trick77/flow/internal/credentials"
	"github.com/trick77/flow/internal/projects"
	"github.com/trick77/flow/internal/store"
)

// askTimeout bounds one agent's inventory in Overview and Targets.
const askTimeout = 10 * time.Second

var (
	// ErrNoServer is a server name or id that is not registered.
	ErrNoServer = errors.New("deploy: no such server")
	// ErrNameTaken is a server name already in use.
	ErrNameTaken = errors.New("deploy: server name taken")
	// ErrNotYours is a target whose image is not published from the calling project's repos.
	ErrNotYours = errors.New("deploy: target is not the project's")
	// ErrTokenUnreadable is a stored token that no longer opens with the seal key.
	ErrTokenUnreadable = errors.New("deploy: token unreadable")
)

// InvalidError is a field Add refuses.
type InvalidError struct{ Field, Reason string }

func (e *InvalidError) Error() string { return "deploy: invalid " + e.Field + ": " + e.Reason }

// Repos lists a project's GitHub repos as "owner/name".
type Repos interface {
	ProjectRepos(ctx context.Context, projectID string) ([]string, error)
}

// ProjectRepos is Repos on the projects area's Store.
type ProjectRepos struct {
	Store interface {
		Repos(ctx context.Context, projectID string) ([]projects.Repo, error)
	}
}

// ProjectRepos implements Repos.
func (p ProjectRepos) ProjectRepos(ctx context.Context, projectID string) ([]string, error) {
	rs, err := p.Store.Repos(ctx, projectID)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(rs))
	for _, r := range rs {
		out = append(out, r.FullName)
	}
	return out, nil
}

// Service keeps the deploy servers and asks them.
type Service struct {
	Store  Store
	Sealer credentials.Sealer
	Client Client
	Repos  Repos
	Log    *slog.Logger
}

// ServerInfo is a server as shown: never its token.
type ServerInfo struct {
	ID, Name, URL string
	CreatedAt     time.Time
}

// ServerView is a server with what runs there; Error is a short text when it could not be asked.
type ServerView struct {
	Server    ServerInfo
	Inventory *Inventory
	Error     string
}

// ProjectTarget is a target that belongs to a project, with its server.
type ProjectTarget struct {
	Server ServerInfo
	Target Target
}

func (s *Service) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

func info(sv Server) ServerInfo {
	return ServerInfo{ID: sv.ID, Name: sv.Name, URL: sv.URL, CreatedAt: sv.CreatedAt}
}

var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// Add registers a server.
func (s *Service) Add(ctx context.Context, name, rawURL, token string) (ServerInfo, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if !nameRE.MatchString(name) {
		return ServerInfo{}, &InvalidError{Field: "name", Reason: "1-64 characters of a-z, 0-9 and -, not starting with -"}
	}
	u, err := cleanURL(rawURL)
	if err != nil {
		return ServerInfo{}, err
	}
	token = strings.TrimSpace(token)
	if err := checkToken(token); err != nil {
		return ServerInfo{}, err
	}
	sealed, err := s.Sealer.Seal([]byte(token))
	if err != nil {
		return ServerInfo{}, errors.New("deploy: sealing failed")
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	sv := Server{ID: store.NewID(), Name: name, URL: u, Token: sealed, CreatedAt: now, UpdatedAt: now}
	if err := s.Store.Create(ctx, sv); err != nil {
		return ServerInfo{}, err
	}
	return info(sv), nil
}

func cleanURL(raw string) (string, error) {
	bad := func(reason string) error { return &InvalidError{Field: "url", Reason: reason} }
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", bad("not a URL")
	}
	switch {
	case u.Scheme != "https":
		return "", bad("must be https")
	case u.Opaque != "" || u.Host == "" || u.Hostname() == "":
		return "", bad("must be absolute with a host")
	case u.User != nil:
		return "", bad("must not carry user info")
	case u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "":
		return "", bad("must not carry a query or fragment")
	}
	return strings.TrimRight(u.String(), "/"), nil
}

// checkToken keeps the token to printable ASCII: it goes into a header as is. Its text never reaches the error.
func checkToken(token string) error {
	if n := len(token); n < 32 || n > 4096 {
		return &InvalidError{Field: "token", Reason: "must be 32-4096 bytes"}
	}
	for i := 0; i < len(token); i++ {
		if c := token[i]; c <= ' ' || c >= 0x7f {
			return &InvalidError{Field: "token", Reason: "must not contain whitespace, control or non-ASCII characters"}
		}
	}
	return nil
}

// Remove deletes a server; false when there was none.
func (s *Service) Remove(ctx context.Context, id string) (bool, error) {
	return s.Store.Delete(ctx, id)
}

// Any reports whether at least one server is registered.
func (s *Service) Any(ctx context.Context) (bool, error) {
	list, err := s.Store.List(ctx)
	return len(list) > 0, err
}

// Overview asks every server what runs there, concurrently; a server that cannot be asked fills its Error.
func (s *Service) Overview(ctx context.Context) ([]ServerView, error) {
	list, err := s.Store.List(ctx)
	if err != nil {
		return nil, err
	}
	return s.ask(ctx, list), nil
}

func (s *Service) ask(ctx context.Context, list []Server) []ServerView {
	out := make([]ServerView, len(list))
	var wg sync.WaitGroup
	for i, sv := range list {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(ctx, askTimeout)
			defer cancel()
			out[i] = ServerView{Server: info(sv)}
			token, err := s.token(sv)
			if err == nil {
				var inv Inventory
				inv, err = s.Client.Inventory(ctx, sv.URL, token)
				if err == nil {
					out[i].Inventory = &inv
					return
				}
			}
			out[i].Error = short(err)
			s.log().Warn("deploy server could not be asked", "server", sv.Name, "error", out[i].Error)
		})
	}
	wg.Wait()
	return out
}

// short is an error as a server's Error text.
func short(err error) string {
	var se *StatusError
	switch {
	case errors.Is(err, ErrTokenUnreadable):
		return "token unreadable"
	case errors.Is(err, ErrUnauthorized):
		return "token refused"
	case errors.Is(err, ErrNotFound):
		return "no deploy agent API at this URL"
	case errors.Is(err, context.DeadlineExceeded):
		return "timed out"
	case errors.As(err, &se):
		return fmt.Sprintf("answered %d", se.Code)
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		return "unreachable"
	}
	return "unreadable answer"
}

func (s *Service) token(sv Server) (string, error) {
	plain, err := s.Sealer.Open(sv.Token)
	if err != nil {
		return "", ErrTokenUnreadable
	}
	return string(plain), nil
}

// Targets is what runs for a project: targets whose image Matches its repos, by server name, compose project and
// service. The second value lists the servers that could not be asked.
func (s *Service) Targets(ctx context.Context, projectID string) ([]ProjectTarget, []ServerView, error) {
	repos, err := s.Repos.ProjectRepos(ctx, projectID)
	if err != nil {
		return nil, nil, err
	}
	list, err := s.Store.List(ctx)
	if err != nil {
		return nil, nil, err
	}
	var out []ProjectTarget
	var failed []ServerView
	for _, v := range s.ask(ctx, list) {
		if v.Inventory == nil {
			failed = append(failed, v)
			continue
		}
		for _, t := range v.Inventory.Targets {
			if Matches(t.Image, repos) {
				out = append(out, ProjectTarget{Server: v.Server, Target: t})
			}
		}
	}
	slices.SortStableFunc(out, func(a, b ProjectTarget) int {
		return cmp.Or(cmp.Compare(a.Server.Name, b.Server.Name), cmp.Compare(a.Target.Project, b.Target.Project),
			cmp.Compare(a.Target.Service, b.Target.Service))
	})
	return out, failed, nil
}

// find is a server by id or name.
func (s *Service) find(ctx context.Context, server string) (Server, error) {
	if sv, ok, err := s.Store.Get(ctx, server); err != nil || ok {
		return sv, err
	}
	list, err := s.Store.List(ctx)
	if err != nil {
		return Server{}, err
	}
	name := strings.ToLower(strings.TrimSpace(server))
	for _, sv := range list {
		if sv.Name == name {
			return sv, nil
		}
	}
	return Server{}, ErrNoServer
}

// Deploy starts a deploy of a compose service on a server, by its name or id. Only a target whose image is
// published from the project's repos: a session of one project must not deploy another's containers.
func (s *Service) Deploy(ctx context.Context, projectID, server, composeProject, service, expectVersion string) (ServerInfo, Run, error) {
	sv, err := s.find(ctx, server)
	if err != nil {
		return ServerInfo{}, Run{}, err
	}
	token, err := s.token(sv)
	if err != nil {
		return info(sv), Run{}, err
	}
	inv, err := s.Client.Inventory(ctx, sv.URL, token)
	if err != nil {
		return info(sv), Run{}, err
	}
	i := slices.IndexFunc(inv.Targets, func(t Target) bool { return t.Project == composeProject && t.Service == service })
	if i < 0 {
		return info(sv), Run{}, ErrNotFound
	}
	repos, err := s.Repos.ProjectRepos(ctx, projectID)
	if err != nil {
		return info(sv), Run{}, err
	}
	if !Matches(inv.Targets[i].Image, repos) {
		return info(sv), Run{}, ErrNotYours
	}
	r, err := s.Client.Start(ctx, sv.URL, token, composeProject, service, expectVersion)
	return info(sv), r, err
}

// Status is one run on a server, by its name or id. No project check: run ids are random and it only reads.
func (s *Service) Status(ctx context.Context, server, id string) (ServerInfo, Run, error) {
	sv, err := s.find(ctx, server)
	if err != nil {
		return ServerInfo{}, Run{}, err
	}
	token, err := s.token(sv)
	if err != nil {
		return info(sv), Run{}, err
	}
	r, err := s.Client.Status(ctx, sv.URL, token, id)
	return info(sv), r, err
}
