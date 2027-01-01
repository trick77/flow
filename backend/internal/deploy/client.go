package deploy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// maxBody bounds every answer read from an agent.
const maxBody = 1 << 20

// maxMessage caps the agent's error text carried in a StatusError.
const maxMessage = 200

// Errors for the agent's answers 401, 404 and 409.
var (
	ErrUnauthorized = errors.New("deploy: agent refused the token")
	ErrNotFound     = errors.New("deploy: not found")
	ErrBusy         = errors.New("deploy: a deploy of this compose project is in progress")
	// ErrRequestIDTaken is the agent's 409 for a request_id it saw with another target.
	ErrRequestIDTaken = errors.New("deploy: request id used for another target")
)

// requestIDTaken is the agent's error text for ErrRequestIDTaken.
const requestIDTaken = "request_id was used for another target"

// NotDeployableError is the agent's 422: the target exists but the agent will not deploy it.
type NotDeployableError struct{ Reason string }

func (e *NotDeployableError) Error() string { return "deploy: not deployable: " + e.Reason }

// StatusError is any other non-2xx answer.
type StatusError struct {
	Code    int
	Message string
}

func (e *StatusError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("deploy: agent answered %d", e.Code)
	}
	return fmt.Sprintf("deploy: agent answered %d: %s", e.Code, e.Message)
}

// Target is one compose service on an agent's host.
type Target struct {
	Project    string      `json:"project"`
	Service    string      `json:"service"`
	Container  string      `json:"container"`
	Replicas   int         `json:"replicas"`
	Image      string      `json:"image"`
	ImageID    string      `json:"image_id"`
	Digest     string      `json:"digest,omitempty"`
	Version    string      `json:"version,omitempty"`
	Revision   string      `json:"revision,omitempty"`
	State      string      `json:"state"`
	Health     string      `json:"health,omitempty"`
	StartedAt  time.Time   `json:"started_at"`
	Deployable bool        `json:"deployable"`
	Reason     string      `json:"reason,omitempty"`
	LastDeploy *LastDeploy `json:"last_deploy,omitempty"`
}

// Labelled reports whether the target is known to carry ship.deploy=true, as the settings page tells it (labeled in
// DeployServers.tsx). The agent checks self and not_running before the label, so a stopped service counts only once
// it was deployed, the agent itself never.
func (t Target) Labelled() bool {
	switch t.Reason {
	case "self", "no_label":
		return false
	case "not_running":
		return t.LastDeploy != nil
	}
	return true
}

// LastDeploy is the agent's latest run for a target.
type LastDeploy struct {
	ID      string     `json:"id"`
	State   string     `json:"state"`
	EndedAt *time.Time `json:"ended_at,omitempty"`
}

// Inventory is what runs on an agent's host.
type Inventory struct {
	Version string   `json:"version"`
	Host    string   `json:"host"`
	Targets []Target `json:"targets"`
}

// Snapshot is a target's image before or after a run.
type Snapshot struct {
	ImageID string `json:"image_id"`
	Digest  string `json:"digest,omitempty"`
	Version string `json:"version,omitempty"`
}

// Run states.
const (
	StateQueued   = "queued"
	StatePulling  = "pulling"
	StateStarting = "starting"
	StateDone     = "done"
	StateFailed   = "failed"
)

// Run is one deploy on an agent.
type Run struct {
	ID      string     `json:"id"`
	Project string     `json:"project"`
	Service string     `json:"service"`
	State   string     `json:"state"`
	Error   string     `json:"error,omitempty"`
	Before  Snapshot   `json:"before"`
	After   Snapshot   `json:"after"`
	Log     string     `json:"log,omitempty"`
	EndedAt *time.Time `json:"ended_at,omitempty"`
}

// Ended reports whether the run is over: it has an end time, or a state that is none of the running ones (an agent
// newer than Flow may end a run in a state Flow does not know).
func (r Run) Ended() bool {
	switch {
	case r.EndedAt != nil:
		return true
	case r.State == StateQueued, r.State == StatePulling, r.State == StateStarting:
		return false
	}
	return true
}

// Client talks to deploy agents. The token travels only in the Authorization header; no error carries it.
type Client struct {
	// HTTP nil is a client with a 30 s timeout. Redirects are never followed, whichever client: the bearer token
	// is meant for the agent only.
	HTTP *http.Client
}

var defaultHTTP = &http.Client{Timeout: 30 * time.Second}

func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

func (c Client) http() *http.Client {
	h := defaultHTTP
	if c.HTTP != nil {
		h = c.HTTP
	}
	cp := *h
	cp.CheckRedirect = noRedirect
	return &cp
}

// Inventory asks the agent what runs on its host.
func (c Client) Inventory(ctx context.Context, baseURL, token string) (Inventory, error) {
	var inv Inventory
	_, err := c.do(ctx, http.MethodGet, baseURL, token, nil, &inv, "v1", "inventory")
	inv.blank(token)
	return inv, err
}

// validRequestID is the agent's rule for a request_id: 1-128 printable ASCII characters, no space.
func validRequestID(id string) bool {
	if id == "" || len(id) > 128 {
		return false
	}
	for i := 0; i < len(id); i++ {
		if c := id[i]; c <= ' ' || c >= 0x7f {
			return false
		}
	}
	return true
}

// Start asks the agent to deploy a compose service. requestID, when not empty, makes the start idempotent: the agent
// answers a repeat with the same id with the run it started for it (200: replayed true; a new run 202), and refuses
// the id for another target (ErrRequestIDTaken).
func (c Client) Start(ctx context.Context, baseURL, token, project, service, expectVersion, requestID string) (
	r Run, replayed bool, err error) {
	in := map[string]string{"project": project, "service": service, "expect_version": expectVersion}
	if requestID != "" {
		if !validRequestID(requestID) {
			return Run{}, false, errors.New("deploy: invalid request id")
		}
		in["request_id"] = requestID
	}
	body, err := json.Marshal(in)
	if err != nil {
		return Run{}, false, err
	}
	code, err := c.do(ctx, http.MethodPost, baseURL, token, body, &r, "v1", "deploys")
	r.blank(token)
	return r, err == nil && code == http.StatusOK, err
}

// Status asks the agent for one run.
func (c Client) Status(ctx context.Context, baseURL, token, id string) (Run, error) {
	if id == "" || id == "." || id == ".." || strings.ContainsAny(id, "/?#") {
		return Run{}, ErrNotFound
	}
	var r Run
	_, err := c.do(ctx, http.MethodGet, baseURL, token, nil, &r, "v1", "deploys", id)
	r.blank(token)
	return r, err
}

// blankToken takes the token out of text from the agent: an agent echoing the request must not put it into Flow's
// answers, errors and logs.
func blankToken(token string, texts ...*string) {
	if token == "" {
		return
	}
	for _, s := range texts {
		*s = strings.ReplaceAll(*s, token, "…")
	}
}

// blank covers every text field: an answer that failed to decode is filled in part, so callers run it on errors too.
func (inv *Inventory) blank(token string) {
	blankToken(token, &inv.Version, &inv.Host)
	for i := range inv.Targets {
		t := &inv.Targets[i]
		blankToken(token, &t.Project, &t.Service, &t.Container, &t.Image, &t.ImageID, &t.Digest, &t.Version,
			&t.Revision, &t.State, &t.Health, &t.Reason)
		if t.LastDeploy != nil {
			blankToken(token, &t.LastDeploy.ID, &t.LastDeploy.State)
		}
	}
}

// blank covers every text field, as Inventory's does.
func (r *Run) blank(token string) {
	blankToken(token, &r.ID, &r.Project, &r.Service, &r.State, &r.Error, &r.Log, &r.Before.ImageID, &r.Before.Digest,
		&r.Before.Version, &r.After.ImageID, &r.After.Digest, &r.After.Version)
}

// do sends one request and reads its 2xx answer into out; the code is the answer's (0: none read). Each element of
// path is one segment, escaped here: a "/" in it stays inside its segment.
func (c Client) do(ctx context.Context, method, baseURL, token string, body []byte, out any, path ...string) (int,
	error) {
	u, err := url.Parse(baseURL)
	if err != nil || u.Host == "" {
		return 0, errors.New("deploy: invalid server URL")
	}
	for _, seg := range path {
		if seg == "" || seg == "." || seg == ".." {
			return 0, fmt.Errorf("deploy: invalid path segment %q", seg)
		}
		u = u.JoinPath(url.PathEscape(seg))
	}
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), rd) //nolint:gosec // the owner's registered server; a run id is one escaped segment
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http().Do(req) //nolint:gosec // as above; no redirect is followed
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return resp.StatusCode, err
	}
	if len(data) > maxBody {
		return resp.StatusCode, fmt.Errorf("deploy: %s: answer over %d bytes", u.Path, maxBody)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return resp.StatusCode, statusErr(resp.StatusCode, data, token)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return resp.StatusCode, fmt.Errorf("deploy: %s: unreadable answer", u.Path)
	}
	return resp.StatusCode, nil
}

// statusErr maps a non-2xx answer, the agent's text without the token.
func statusErr(code int, data []byte, token string) error {
	var e struct {
		Error  string `json:"error"`
		Reason string `json:"reason"`
	}
	_ = json.Unmarshal(data, &e)
	blankToken(token, &e.Error, &e.Reason)
	switch code {
	case http.StatusUnauthorized:
		return ErrUnauthorized
	case http.StatusNotFound:
		return ErrNotFound
	case http.StatusConflict:
		if e.Error == requestIDTaken {
			return ErrRequestIDTaken
		}
		return ErrBusy
	case http.StatusUnprocessableEntity:
		return &NotDeployableError{Reason: e.Reason}
	}
	msg := e.Error
	if len(msg) > maxMessage {
		msg = strings.ToValidUTF8(msg[:maxMessage], "")
	}
	return &StatusError{Code: code, Message: msg}
}
