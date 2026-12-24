// Package deploy registers deploy servers (Docker hosts running the deploy agent) and talks to them: what runs there,
// which of it belongs to a project, and starting and following a deploy. Flow stores nothing about what runs where;
// it asks the agents every time, only whether a project has a target at all is kept for a minute (Targeted).
package deploy

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/trick77/ship/kit/logging"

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
	// ErrNotAgent is a server whose URL answers the inventory with 404: no deploy agent there (a wrong URL), not a
	// missing target.
	ErrNotAgent = errors.New("deploy: no deploy agent answers at the server's URL")
	// errNewRun is the agent starting a new run for a target its inventory lacked: it 404s an unknown service, so
	// only a replay of a known request id may answer there.
	errNewRun = errors.New("deploy: the agent started a target missing from its inventory")
)

// InvalidError is a field Add refuses. Reason is a code per rule (the Reason* constants), which the API answers as
// the error's detail and the UI words.
type InvalidError struct{ Field, Reason string }

func (e *InvalidError) Error() string { return "deploy: invalid " + e.Field + ": " + e.Reason }

// Reasons Add refuses a field for.
const (
	ReasonNameFormat = "name_format" // name: not 1-64 of a-z, 0-9 and -, starting with no -
	ReasonURLFormat  = "url_format"  // url: not a URL
	ReasonURLHTTPS   = "url_https"   // url: not https
	ReasonURLHost    = "url_host"    // url: no host name
	ReasonURLPlain   = "url_plain"   // url: carries user info, a query or a fragment
	ReasonTokenLen   = "token_length"
	ReasonTokenChars = "token_chars" // token: whitespace, control or non-ASCII characters
)

// Codes a server's ServerView.Error is: why it could not be asked.
const (
	ErrorTokenUnreadable = "token_unreadable"
	ErrorTokenRefused    = "token_refused"
	ErrorUnreachable     = "unreachable"
	ErrorTimeout         = "timeout"
	ErrorBadStatus       = "bad_status"
	ErrorNotAgent        = "not_agent"
	ErrorBadAnswer       = "bad_answer"
)

// Repos lists every project's GitHub repos: project id → "owner/name". Which project an image belongs to is
// decided across all of them (Owners).
type Repos interface {
	AllRepos(ctx context.Context) (map[string][]string, error)
}

// ProjectRepos is Repos on the projects area's Store.
type ProjectRepos struct {
	Store interface {
		List(ctx context.Context) ([]projects.Project, error)
		Repos(ctx context.Context, projectID string) ([]projects.Repo, error)
	}
}

// AllRepos implements Repos.
func (p ProjectRepos) AllRepos(ctx context.Context) (map[string][]string, error) {
	list, err := p.Store.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string][]string, len(list))
	for _, pr := range list {
		rs, err := p.Store.Repos(ctx, pr.ID)
		if err != nil {
			return nil, err
		}
		names := make([]string, 0, len(rs))
		for _, r := range rs {
			names = append(names, r.FullName)
		}
		out[pr.ID] = names
	}
	return out, nil
}

// Service keeps the deploy servers and asks them.
type Service struct {
	Store  Store
	Sealer credentials.Sealer
	Client Client
	Repos  Repos
	// Releases nil: no release is known, no target reads as behind.
	Releases Releases
	Log      *slog.Logger

	targeted targeted
	releases releases
	passed   passedRequests
}

// passedTTL is how long a request id that passed Owns may be sent again for a target missing from the inventory: a
// control request's repeat comes within it; after it (or a Flow restart) the repeat is ErrNotFound.
const passedTTL = time.Hour

// passedRequests are the request ids whose first send passed Owns, per server, target and project, with when.
type passedRequests struct {
	mu sync.Mutex
	at map[string]time.Time
}

func passedKey(serverID, projectID, composeProject, service, requestID string) string {
	return strings.Join([]string{serverID, projectID, composeProject, service, requestID}, "\x00")
}

// note keeps key; expired ones go here.
func (p *passedRequests) note(key string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	for k, at := range p.at {
		if now.Sub(at) >= passedTTL {
			delete(p.at, k)
		}
	}
	if p.at == nil {
		p.at = map[string]time.Time{}
	}
	p.at[key] = now
}

func (p *passedRequests) seen(key string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	at, ok := p.at[key]
	return ok && time.Since(at) < passedTTL
}

// ServerInfo is a server as shown: never its token.
type ServerInfo struct {
	ID, Name, URL string
	CreatedAt     time.Time
}

// ServerView is a server with what runs there; Error is a code (Error*) when it could not be asked.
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
		return ServerInfo{}, &InvalidError{Field: "name", Reason: ReasonNameFormat}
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
	s.forgetTargeted()
	return info(sv), nil
}

// DefaultPath is where a server typed without a scheme is asked: the path the agent's example compose file routes.
const DefaultPath = "/ship-agent"

// schemeRE tells a typed URL from a bare host. It needs ":/", so host:port is no scheme and the typo https:/x is one.
var schemeRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*:/`)

// cleanURL takes input without a scheme as an https host, at DefaultPath when it has no path; a URL stays as typed.
func cleanURL(raw string) (string, error) {
	bad := func(reason string) error { return &InvalidError{Field: "url", Reason: reason} }
	raw = strings.TrimSpace(raw)
	bare := !schemeRE.MatchString(raw)
	if bare {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", bad(ReasonURLFormat)
	}
	switch {
	case u.Scheme != "https":
		return "", bad(ReasonURLHTTPS)
	case u.Opaque != "" || u.Host == "" || u.Hostname() == "":
		return "", bad(ReasonURLHost)
	case u.User != nil, u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "":
		return "", bad(ReasonURLPlain)
	}
	if bare && strings.Trim(u.Path, "/") == "" {
		u.Path, u.RawPath = DefaultPath, ""
	}
	return strings.TrimRight(u.String(), "/"), nil
}

// checkToken keeps the token to printable ASCII: it goes into a header as is. Its text never reaches the error.
func checkToken(token string) error {
	if n := len(token); n < 32 || n > 4096 {
		return &InvalidError{Field: "token", Reason: ReasonTokenLen}
	}
	for i := 0; i < len(token); i++ {
		if c := token[i]; c <= ' ' || c >= 0x7f {
			return &InvalidError{Field: "token", Reason: ReasonTokenChars}
		}
	}
	return nil
}

// Remove deletes a server; false when there was none.
func (s *Service) Remove(ctx context.Context, id string) (bool, error) {
	defer s.forgetTargeted()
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
				inv, err = s.inventory(ctx, sv, token)
				if err == nil {
					out[i].Inventory = &inv
					return
				}
			}
			out[i].Error = short(err)
			s.log().Warn("deploy server could not be asked", "server", sv.Name, "code", out[i].Error,
				logging.Err(err))
		})
	}
	wg.Wait()
	return out
}

// short is an error as a server's Error code (the Error* constants); the UI words it.
func short(err error) string {
	var se *StatusError
	var ue *url.Error
	switch {
	case errors.Is(err, ErrTokenUnreadable):
		return ErrorTokenUnreadable
	case errors.Is(err, ErrUnauthorized):
		return ErrorTokenRefused
	case errors.Is(err, ErrNotAgent), errors.Is(err, ErrNotFound):
		return ErrorNotAgent
	case errors.Is(err, context.DeadlineExceeded):
		return ErrorTimeout
	case errors.As(err, &se), errors.Is(err, ErrBusy), errors.Is(err, ErrRequestIDTaken):
		return ErrorBadStatus
	case errors.As(err, &ue):
		return ErrorUnreachable
	}
	return ErrorBadAnswer
}

// inventory asks a server's agent what runs there; a 404 is ErrNotAgent.
func (s *Service) inventory(ctx context.Context, sv Server, token string) (Inventory, error) {
	inv, err := s.Client.Inventory(ctx, sv.URL, token)
	if errors.Is(err, ErrNotFound) {
		err = ErrNotAgent
	}
	return inv, err
}

func (s *Service) token(sv Server) (string, error) {
	plain, err := s.Sealer.Open(sv.Token)
	if err != nil {
		return "", ErrTokenUnreadable
	}
	return string(plain), nil
}

// Targets is what runs for a project: targets whose image it Owns, by server name, compose project and service. The
// second value lists the servers that could not be asked.
func (s *Service) Targets(ctx context.Context, projectID string) ([]ProjectTarget, []ServerView, error) {
	repos, err := s.Repos.AllRepos(ctx)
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
			if Owns(t.Image, projectID, repos) {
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

// Deploy starts a deploy of a compose service on a server, by its name or id. Only a target whose image the project
// Owns: a session of one project must not deploy another's containers. requestID makes the start idempotent: the
// agent answers a repeat with the same id (the control request sent again) with the run it started for it.
//
// A target missing from the inventory (compose recreating its container, a repeat arriving meanwhile) is still asked
// with a request id whose first send passed the check here (passedTTL): the agent answers the run it started for it
// or 404s the unknown service. Any other id is ErrNotFound unsent. Only a replay is taken there: a new run would
// deploy a target unchecked.
func (s *Service) Deploy(ctx context.Context, projectID, server, composeProject, service, expectVersion,
	requestID string) (ServerInfo, Run, error) {
	sv, err := s.find(ctx, server)
	if err != nil {
		return ServerInfo{}, Run{}, err
	}
	token, err := s.token(sv)
	if err != nil {
		return info(sv), Run{}, err
	}
	inv, err := s.inventory(ctx, sv, token)
	if err != nil {
		return info(sv), Run{}, err
	}
	i := slices.IndexFunc(inv.Targets, func(t Target) bool { return t.Project == composeProject && t.Service == service })
	key := passedKey(sv.ID, projectID, composeProject, service, requestID)
	if i < 0 {
		// Only a request id whose first send passed Owns here is sent: the agent may start a new run for any other
		// before its answer says so.
		if requestID == "" || !s.passed.seen(key) {
			return info(sv), Run{}, ErrNotFound
		}
		r, replayed, err := s.Client.Start(ctx, sv.URL, token, composeProject, service, expectVersion, requestID)
		switch {
		case err != nil:
			return info(sv), Run{}, err
		case !replayed:
			s.log().Error("a new run for a target missing from the inventory", "server", sv.Name,
				"project", composeProject, "service", service, "run_id", r.ID)
			return info(sv), Run{}, errNewRun
		}
		return info(sv), r, nil
	}
	repos, err := s.Repos.AllRepos(ctx)
	if err != nil {
		return info(sv), Run{}, err
	}
	if !Owns(inv.Targets[i].Image, projectID, repos) {
		return info(sv), Run{}, ErrNotYours
	}
	if requestID != "" {
		s.passed.note(key)
	}
	r, _, err := s.Client.Start(ctx, sv.URL, token, composeProject, service, expectVersion, requestID)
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
