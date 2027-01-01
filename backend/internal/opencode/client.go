package opencode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/trick77/flow/internal/adapterkit"
)

// CallTimeout bounds every call but the event stream, which lives until its context ends.
const CallTimeout = 30 * time.Second

// authUser is the one HTTP Basic user opencode serve takes; the password is the caller's, from flowd.
const authUser = "opencode"

// maxMessage keeps a provider's or server's error text from filling a log line.
const maxMessage = 300

// Model is the model a session runs.
type Model struct {
	ID         string `json:"id"`
	ProviderID string `json:"providerID"`
	Variant    string `json:"variant,omitempty"`
}

// Rule is one permission decision for the session's tools: Action is what the agent does ("shell", "edit", "read"),
// Resource the pattern it matches, and Effect "allow", "deny" or "ask". Without rules everything is allowed.
type Rule struct {
	Action   string `json:"action"`
	Resource string `json:"resource"`
	Effect   string `json:"effect"`
}

// Tokens is a session's token count, as opencode serves it.
type Tokens struct {
	Input     int64 `json:"input"`
	Output    int64 `json:"output"`
	Reasoning int64 `json:"reasoning"`
	Cache     struct {
		Read  int64 `json:"read"`
		Write int64 `json:"write"`
	} `json:"cache"`
}

// Message is one entry of a session's message list, the server's record of a turn: the owner's prompt (user), an item
// the server put in the inbox by itself (synthetic: a background result, under the inbox id that delivered it), one
// model step (assistant), or the end of an execution (idle). A step the turn's interrupt cut off reports no cost and
// no tokens; a call's input, output and failure sit in its parts.
type Message struct {
	ID     string   `json:"id"`
	Type   string   `json:"type"`
	Model  Model    `json:"model"`
	Parts  []Part   `json:"content"`
	Cost   *float64 `json:"cost"`
	Tokens *Tokens  `json:"tokens"`
	// Outcome is an idle entry's: succeeded, interrupted or failed.
	Outcome string `json:"outcome"`
	// Error is the error of an assistant entry whose step failed, nil without one. Measured only for a step an
	// interrupt cut off (aborted, tool-turn fixture); how the list holds a provider's failure is unmeasured, so any
	// shape is read and none costs the page (frameError).
	Error *frameError `json:"error"`
	// Metadata is a synthetic entry's: what the background result it carries came from.
	Metadata ItemMetadata `json:"metadata"`
	// Done is the entry's time.completed: a step still streaming has none.
	Done bool `json:"-"`
}

// ItemMetadata is what a synthetic inbox item says about the background result it carries: the job it is the result
// of, the state that job ended in (completed, cancelled, …), the shell it ran and its exit code when it has one, and
// the subagent session whose result it is (source subagent). An inbox frame and the message list carry the same.
type ItemMetadata struct {
	Source  string   `json:"source"`
	JobID   string   `json:"jobID"`
	State   string   `json:"state"`
	ShellID string   `json:"shellID"`
	ChildID string   `json:"childID"`
	Exit    *float64 `json:"-"`
	// ExitUnreadable: there is an exit, but it is no code. Not the same as none, which is a success.
	ExitUnreadable bool `json:"-"`
	// OddField is the field whose type left the item empty, "metadata" when that is no object; "" for an item that
	// was read.
	OddField string `json:"-"`
}

// UnmarshalJSON never fails: odd metadata does not cost the frame or the page it is on. An item with a value of another
// type than expected is empty as a whole, since half of it reads as something else (a shell's result without its job
// is the owner's command). Only an odd exit leaves the rest: the job did end, and not as a success (jobEnded).
func (m *ItemMetadata) UnmarshalJSON(b []byte) error {
	type plain ItemMetadata // the fields without this method
	*m = ItemMetadata{}
	var p plain
	if err := json.Unmarshal(b, &p); err != nil {
		m.OddField = "metadata"
		var bad *json.UnmarshalTypeError
		if errors.As(err, &bad) && bad.Field != "" {
			m.OddField = bad.Field
		}
		return nil //nolint:nilerr // odd metadata is empty, not a failed decode (see above)
	}
	*m = ItemMetadata(p)
	exit, ok := metadataExit(b)
	m.Exit, m.ExitUnreadable = exit, !ok
	return nil
}

// UnmarshalJSON reads an entry's time the way a part's is read: the time sits in a "time" object beside the fields
// the row uses, so the decode lifts its completion onto the entry.
func (m *Message) UnmarshalJSON(b []byte) error {
	type plain Message // the fields without this method
	*m = Message{}
	v := struct {
		*plain
		Time struct {
			Completed int64 `json:"completed"`
		} `json:"time"`
	}{plain: (*plain)(m)}
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	m.Done = v.Time.Completed != 0
	return nil
}

// Part is one piece of an assistant entry: a text block, a reasoning (thinking) block, or a tool call with the state
// it reached.
type Part struct {
	Type  string     `json:"type"`
	Text  string     `json:"text"`
	ID    string     `json:"id"`
	Name  string     `json:"name"`
	State *ToolState `json:"state"`
	// CreatedMs and CompletedMs are when the part started and finished, lifted out of its "time" object.
	CreatedMs   int64 `json:"-"`
	CompletedMs int64 `json:"-"`
	// Done is the part's time.completed: a text or reasoning part that is still streaming has none, and its text is
	// only what has arrived so far.
	Done bool `json:"-"`
	// Ran is the part's time.ran: a call that still collects its input has none, a call that waits for a permission
	// or runs has one.
	Ran bool `json:"-"`
	// RanMs is that time.ran, 0 without one: when the call was made, which its duration counts from.
	RanMs int64 `json:"-"`
}

// UnmarshalJSON reads a part's times: they sit in a "time" object beside the fields the row uses, so the decode
// lifts them onto the part itself.
func (p *Part) UnmarshalJSON(b []byte) error {
	type plain Part // the fields without this method
	*p = Part{}
	v := struct {
		*plain
		Time struct {
			Created   int64 `json:"created"`
			Ran       int64 `json:"ran"`
			Completed int64 `json:"completed"`
		} `json:"time"`
	}{plain: (*plain)(p)}
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	p.CreatedMs, p.RanMs, p.CompletedMs = v.Time.Created, v.Time.Ran, v.Time.Completed
	p.Done, p.Ran = v.Time.Completed != 0, v.Time.Ran != 0
	return nil
}

// ToolState is a tool call's state as an assistant entry holds it: its status, the input it was called with, its
// output, the exit code of a command, and the shell a command that outlived its timeout went on in the background
// as. A failed call's error, that exit code and the shell sit in nested objects, so the decode lifts them out; the
// metadata stays as it came too, for the row's counts (factsOf).
type ToolState struct {
	Status       string          `json:"status"`
	Input        json.RawMessage `json:"input"`
	Content      json.RawMessage `json:"content"`
	Metadata     json.RawMessage `json:"metadata"`
	Exit         *float64        `json:"-"`
	ShellID      string          `json:"-"`
	ErrorType    string          `json:"-"`
	ErrorMessage string          `json:"-"`
	// ExitUnreadable: the metadata holds an exit, but not one that reads as a code (metadataExit).
	ExitUnreadable bool `json:"-"`
}

// UnmarshalJSON reads a state's nested values: the exit code sits in "metadata" and a failure in "error", so the
// decode lifts them onto the state. Those two may be of another type than expected, as on the stream; any other field
// that is fails the decode, and the page with it.
func (s *ToolState) UnmarshalJSON(b []byte) error {
	type plain ToolState // the fields without this method
	*s = ToolState{}
	v := struct {
		*plain
		Error frameError `json:"error"`
	}{plain: (*plain)(s)}
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	var shell struct {
		ID string `json:"shellID"`
	}
	_ = json.Unmarshal(s.Metadata, &shell)
	exit, ok := metadataExit(s.Metadata)
	s.Exit, s.ExitUnreadable, s.ShellID = exit, !ok, shell.ID
	s.ErrorType, s.ErrorMessage = v.Error.Type, v.Error.Message
	return nil
}

// NewSession asks for a session under the caller's own id: opencode serve answers a second create with the same id
// with the session it already has, which is how a restarted flowd finds its session again.
type NewSession struct {
	ID    string
	Title string
	Agent string
	Model *Model
	// Permissions replaces the session's rules when non-nil; an empty slice sends none, which allows everything.
	Permissions []Rule
	Directory   string
}

// location is where opencode serve runs things; only the workdir is of use here.
type location struct {
	Directory string `json:"directory"`
}

// Client is the sandbox's one opencode serve (V2 API under /api). It holds the password instead of putting it in
// the base URL, so no error text and no log line can carry it.
type Client struct {
	base     string
	password string
	http     *http.Client
}

// NewClient returns a Client for the opencode serve at base (http://127.0.0.1:<port>). It keeps its own connection
// pool: on the process's shared http.DefaultTransport, anyone's CloseIdleConnections (httptest.Server.Close calls
// it) breaks a call that is just taking an idle connection, and a POST is not retried.
func NewClient(base, password string) *Client {
	return &Client{base: base, password: password,
		http: &http.Client{Transport: http.DefaultTransport.(*http.Transport).Clone()}}
}

// APIError is a refusal opencode serve answered with: its _tag and message, or the status text when the body is not
// the error shape.
type APIError struct {
	Status  int
	Tag     string
	Message string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("opencode: %d %s: %s", e.Status, e.Tag, e.Message)
}

// IsNotFound reports whether opencode serve refused a call with 404.
func IsNotFound(err error) bool {
	var e *APIError
	return errors.As(err, &e) && e.Status == http.StatusNotFound
}

func decodeError(resp *http.Response) error {
	e := &APIError{Status: resp.StatusCode, Message: http.StatusText(resp.StatusCode)}
	var body struct {
		Tag     string `json:"_tag"`
		Message string `json:"message"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&body) == nil && body.Tag != "" {
		e.Tag, e.Message = body.Tag, body.Message
	}
	e.Message = strings.ToValidUTF8(adapterkit.HeadBytes(e.Message, maxMessage), "")
	return e
}

func (c *Client) request(ctx context.Context, method, path string, body any) (*http.Request, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rd)
	if err != nil {
		return nil, err
	}
	req.SetBasicAuth(authUser, c.password)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return req, nil
}

func (c *Client) call(ctx context.Context, method, path string, body, out any) error {
	ctx, cancel := context.WithTimeout(ctx, CallTimeout)
	defer cancel()
	return c.do(ctx, method, path, body, out)
}

// do is call without the call timeout: for a call that lasts as long as what it runs, bounded by the caller's ctx.
func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	req, err := c.request(ctx, method, path, body)
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		return decodeError(resp)
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// EnsureSession creates the session, or finds the one already under that id.
func (c *Client) EnsureSession(ctx context.Context, s NewSession) error {
	body := struct {
		ID          string    `json:"id"`
		Title       string    `json:"title,omitempty"`
		Agent       string    `json:"agent,omitempty"`
		Model       *Model    `json:"model,omitempty"`
		Permissions *[]Rule   `json:"permissions,omitempty"`
		Location    *location `json:"location,omitempty"`
	}{ID: s.ID, Title: s.Title, Agent: s.Agent, Model: s.Model}
	if s.Permissions != nil {
		// Through a pointer: an empty slice is "no rules" and must go out as [], not be left out.
		body.Permissions = &s.Permissions
	}
	if s.Directory != "" {
		body.Location = &location{Directory: s.Directory}
	}
	// The answer is the session, none of which is read; it still has to be the JSON object a create answers with.
	return c.call(ctx, http.MethodPost, "/api/session", body, &struct{}{})
}

// SetPermissions replaces the session's rules. OpenCode has no separate update call for them: the session PATCH
// carries the whole list, and of two rules that match the later one wins.
func (c *Client) SetPermissions(ctx context.Context, sessionID string, rules []Rule) error {
	if rules == nil {
		// Null is not the same list as []: the server takes an empty list as "no rules", its default of allowing
		// everything.
		rules = []Rule{}
	}
	body := struct {
		Permissions []Rule `json:"permissions"`
	}{Permissions: rules}
	return c.call(ctx, http.MethodPatch, "/api/session/"+url.PathEscape(sessionID), body, nil)
}

// SetAgent switches the session to another agent ("plan", "build").
func (c *Client) SetAgent(ctx context.Context, sessionID, agent string) error {
	body := struct {
		Agent string `json:"agent"`
	}{Agent: agent}
	return c.call(ctx, http.MethodPost, "/api/session/"+url.PathEscape(sessionID)+"/agent", body, nil)
}

// SetModel switches the session's model; its variant is the reasoning effort the model runs at.
func (c *Client) SetModel(ctx context.Context, sessionID string, m Model) error {
	body := struct {
		Model Model `json:"model"`
	}{Model: m}
	return c.call(ctx, http.MethodPost, "/api/session/"+url.PathEscape(sessionID)+"/model", body, nil)
}

// SetInstruction attaches a durable instruction entry to the session, or replaces the one under that key: the session
// keeps it, and it reaches the model as "api/<key>". The server takes keys matching [a-z0-9][a-z0-9._-]* only, so a
// key is a fixed name of the caller's, not something built from other text.
func (c *Client) SetInstruction(ctx context.Context, sessionID, key, value string) error {
	body := struct {
		Value string `json:"value"`
	}{Value: value}
	return c.call(ctx, http.MethodPut,
		"/api/experimental/session/"+url.PathEscape(sessionID)+"/instructions/entries/"+url.PathEscape(key), body, nil)
}

// RemoveInstruction takes the session's instruction entry under that key away, so a session that has none keeps none of
// an earlier one. An entry the server no longer has is already gone, so a 404 is no error.
func (c *Client) RemoveInstruction(ctx context.Context, sessionID, key string) error {
	err := c.call(ctx, http.MethodDelete,
		"/api/experimental/session/"+url.PathEscape(sessionID)+"/instructions/entries/"+url.PathEscape(key), nil, nil)
	if IsNotFound(err) {
		return nil
	}
	return err
}

// RegisterMCP connects a local MCP server under that name, its process started from command, at once. The
// registration belongs to the directory: without one it lands on serve's own, and a session elsewhere does not see the
// server. The same config again keeps the running process, calls in flight included, so a repeat is safe. Serve keeps
// it in memory only: a restarted serve has forgotten it. The model calls a tool through serve's execute tool as
// tools.<name>.<tool>(); "<name>_<tool>" is the name in a permission request's action (measured on 2.4.2).
// env goes as config.environment (left out when empty). Measured on 2.4.4: environment reaches the process; the same
// config again keeps the process; a changed config starts a new process; a subagent's call reaches the same process
// (the registration is the directory's), so the variables name the parent Flow session, while
// _meta["ai.opencode/sessionID"] of that call names the child.
func (c *Client) RegisterMCP(ctx context.Context, directory, name string, command []string, env map[string]string) error {
	type config struct {
		Type        string            `json:"type"`
		Command     []string          `json:"command"`
		Environment map[string]string `json:"environment,omitempty"`
	}
	body := struct {
		Config config `json:"config"`
	}{Config: config{Type: "local", Command: command, Environment: env}}
	return c.call(ctx, http.MethodPut, mcpPath(directory, name), body, nil)
}

// RegisterRemoteMCP connects an http MCP server under that name for the directory, headers sent with every request
// (left out when empty). Measured on 2.6.3: serve answers 204 at once and connects behind it, so a server that is
// down or refuses the headers is no error here: GET /api/mcp?location[directory]=… reports it failed or needs_auth.
// The same config again keeps the connection. A same-named entry from the directory's opencode.json is replaced, and
// UnregisterMCP then removes that name altogether until serve loads the directory again.
func (c *Client) RegisterRemoteMCP(ctx context.Context, directory, name, url string, headers map[string]string) error {
	type config struct {
		Type    string            `json:"type"`
		URL     string            `json:"url"`
		Headers map[string]string `json:"headers,omitempty"`
	}
	body := struct {
		Config config `json:"config"`
	}{Config: config{Type: "remote", URL: url, Headers: headers}}
	return c.call(ctx, http.MethodPut, mcpPath(directory, name), body, nil)
}

// UnregisterMCP removes the directory's MCP server under that name, which ends its process. A server serve does not
// have is already gone, so a 404 is no error.
func (c *Client) UnregisterMCP(ctx context.Context, directory, name string) error {
	err := c.call(ctx, http.MethodDelete, mcpPath(directory, name), nil, nil)
	if IsNotFound(err) {
		return nil
	}
	return err
}

// mcpPath is the path of the MCP server under that name, for the directory when one is given.
func mcpPath(directory, name string) string {
	path := "/api/experimental/mcp/" + url.PathEscape(name)
	if directory != "" {
		path += "?" + url.Values{"location[directory]": {directory}}.Encode()
	}
	return path
}

// MCPState is one MCP server of a directory as serve reports it: Status is serve's own word (connected, pending,
// disabled, failed, needs_auth on 2.6.3), Error its reason when it has one.
type MCPState struct {
	Name   string
	Status string
	Error  string
}

// MCPStatus lists the directory's MCP servers (GET /api/mcp?location[directory]=…): the registered ones and those of
// the directory's opencode.json. Measured on 2.6.3: the first GET of a directory serve has not loaded yet answers an
// empty list.
func (c *Client) MCPStatus(ctx context.Context, directory string) ([]MCPState, error) {
	path := "/api/mcp"
	if directory != "" {
		path += "?" + url.Values{"location[directory]": {directory}}.Encode()
	}
	var out struct {
		Data []struct {
			Name   string `json:"name"`
			Status struct {
				Status string `json:"status"`
				Error  string `json:"error"`
			} `json:"status"`
		} `json:"data"`
	}
	if err := c.call(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	states := make([]MCPState, 0, len(out.Data))
	for _, d := range out.Data {
		states = append(states, MCPState{Name: d.Name, Status: d.Status.Status, Error: d.Status.Error})
	}
	return states, nil
}

// ReplyPermission answers a permission prompt: decision is OpenCode's own "once", "always" or "reject", and a
// message goes to the agent with a rejection.
func (c *Client) ReplyPermission(ctx context.Context, sessionID, requestID, decision, message string) error {
	body := struct {
		Decision string `json:"decision"`
		Message  string `json:"message,omitempty"`
	}{Decision: decision, Message: message}
	return c.call(ctx, http.MethodPost,
		"/api/session/"+url.PathEscape(sessionID)+"/permission/"+url.PathEscape(requestID)+"/reply", body, nil)
}

// ReplyForm answers a question form: the answer maps each field's key to the chosen value, its option ids or free
// text.
func (c *Client) ReplyForm(ctx context.Context, sessionID, formID string, answer map[string]any) error {
	body := struct {
		Answer map[string]any `json:"answer"`
	}{Answer: answer}
	return c.call(ctx, http.MethodPost,
		"/api/session/"+url.PathEscape(sessionID)+"/form/"+url.PathEscape(formID)+"/reply", body, nil)
}

// WithdrawForm takes a form away unanswered, so the agent stops waiting for one nobody can answer. A form the
// server no longer has is already gone, so a 404 is no error.
func (c *Client) WithdrawForm(ctx context.Context, sessionID, formID string) error {
	err := c.call(ctx, http.MethodDelete, "/api/session/"+url.PathEscape(sessionID)+"/form/"+url.PathEscape(formID),
		nil, nil)
	if IsNotFound(err) {
		return nil
	}
	return err
}

// PromptFile is a file sent with a prompt: uri is a file: URL on the server's file system, from whose bytes the server
// detects the type. The server refuses any other key on a file.
type PromptFile struct {
	URI  string `json:"uri"`
	Name string `json:"name,omitempty"`
}

// Delivery is when the server hands an inbox item to the agent: "steer" before its next model call, even mid-work;
// "queue" once the agent finished its current work, one item at a time.
type Delivery string

// DeliverySteer is how Flow posts every message (one that crosses a run of the server's own is taken in at its next
// step boundary).
const DeliverySteer Delivery = "steer"

// steerMark is the metadata a steered message is posted with (Steer), which the inbox list echoes (InboxItem.Steered):
// the model never sees it.
const steerMark = "flow"

// Prompt enqueues a user message with its files (none: nil) under delivery and returns its inbox id, which the
// session's inbox events carry. Every post of Flow's goes as steer, the server's default: a queued prompt is not
// promoted together with the steer items already pending (the owner's shell results, resume false), so the model would
// answer those first in a step of their own.
func (c *Client) Prompt(ctx context.Context, sessionID, messageID, text string, files []PromptFile,
	delivery Delivery) (string, error) {
	return c.post(ctx, sessionID, messageID, text, files, delivery, nil)
}

// Steer enqueues a user message into the running execution (delivery steer), marked as steered so a later life can tell
// it from an ordinary post (Inbox), and returns its inbox id.
func (c *Client) Steer(ctx context.Context, sessionID, messageID, text string) (string, error) {
	return c.post(ctx, sessionID, messageID, text, nil, DeliverySteer, map[string]any{steerMark: "steer"})
}

func (c *Client) post(ctx context.Context, sessionID, messageID, text string, files []PromptFile, delivery Delivery,
	metadata map[string]any) (string, error) {
	body := struct {
		ID       string         `json:"id,omitempty"`
		Text     string         `json:"text"`
		Files    []PromptFile   `json:"files,omitempty"`
		Delivery Delivery       `json:"delivery,omitempty"`
		Metadata map[string]any `json:"metadata,omitempty"`
	}{ID: messageID, Text: text, Files: files, Delivery: delivery, Metadata: metadata}
	var out struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := c.call(ctx, http.MethodPost, "/api/session/"+url.PathEscape(sessionID)+"/prompt", body, &out); err != nil {
		return "", err
	}
	return out.Data.ID, nil
}

// Shell runs one command of the owner's in the session's working directory, outside any turn, and returns once it
// ended: the call lasts as long as the command, so only ctx bounds it, and a ctx that ends leaves the command running
// (KillShell stops it). id is a message id ("msg_…"): the session.shell.started frame goes out under the event id
// "evt_…" with the same suffix, which is how its frames are told apart from another caller's. The server answers 204;
// the command's start and end come as session.shell.started and session.shell.ended frames, and its result reaches the
// model as a synthetic inbox item delivered with the next prompt (resume false: no run starts for it).
func (c *Client) Shell(ctx context.Context, sessionID, id, command string) error {
	body := struct {
		ID      string `json:"id,omitempty"`
		Command string `json:"command"`
	}{ID: id, Command: command}
	return c.do(ctx, http.MethodPost, "/api/session/"+url.PathEscape(sessionID)+"/shell", body, nil)
}

// KillShell stops a shell command; its session.shell.ended frame then says killed. A shell the server no longer has
// ended already, so a 404 is no error.
func (c *Client) KillShell(ctx context.Context, shellID string) error {
	err := c.call(ctx, http.MethodDelete, "/api/shell/"+url.PathEscape(shellID), nil, nil)
	if IsNotFound(err) {
		return nil
	}
	return err
}

// Interrupt stops the running turn and reports whether there was one.
func (c *Client) Interrupt(ctx context.Context, sessionID string) (bool, error) {
	var out struct {
		Interrupted bool `json:"interrupted"`
	}
	if err := c.call(ctx, http.MethodPost, "/api/session/"+url.PathEscape(sessionID)+"/interrupt", nil, &out); err != nil {
		return false, err
	}
	return out.Interrupted, nil
}

// CancelPrompt cancels a queued prompt that has not run yet. A prompt the server no longer has is already gone, so a
// 404 is no error.
func (c *Client) CancelPrompt(ctx context.Context, sessionID, inboxID string) error {
	err := c.call(ctx, http.MethodDelete,
		"/api/session/"+url.PathEscape(sessionID)+"/inbox/"+url.PathEscape(inboxID), nil, nil)
	if IsNotFound(err) {
		return nil
	}
	return err
}

// InboxItem is one item the server holds pending for a session, not delivered yet: its id, its type (user, synthetic,
// …), its delivery, and whether it is a message Flow steered (Steer).
type InboxItem struct {
	ID       string
	Type     string
	Delivery Delivery
	Steered  bool
}

// Inbox lists the session's pending inbox items, in the server's order. A delivered or cancelled item is not listed.
func (c *Client) Inbox(ctx context.Context, sessionID string) ([]InboxItem, error) {
	var out struct {
		Data []struct {
			ID       string   `json:"id"`
			Type     string   `json:"type"`
			Delivery Delivery `json:"delivery"`
			Payload  struct {
				Metadata map[string]any `json:"metadata"`
			} `json:"payload"`
		} `json:"data"`
	}
	if err := c.call(ctx, http.MethodGet, "/api/session/"+url.PathEscape(sessionID)+"/inbox", nil, &out); err != nil {
		return nil, err
	}
	items := make([]InboxItem, 0, len(out.Data))
	for _, d := range out.Data {
		items = append(items, InboxItem{ID: d.ID, Type: d.Type, Delivery: d.Delivery,
			Steered: d.Payload.Metadata[steerMark] == "steer"})
	}
	return items, nil
}

// Active returns the ids of every session that executes now, subagent sessions included. A session the server left
// after a restart is not among them.
func (c *Client) Active(ctx context.Context) (map[string]bool, error) {
	var out struct {
		Data map[string]json.RawMessage `json:"data"`
	}
	if err := c.call(ctx, http.MethodGet, "/api/session/active", nil, &out); err != nil {
		return nil, err
	}
	ids := make(map[string]bool, len(out.Data))
	for id := range out.Data {
		ids[id] = true
	}
	return ids, nil
}

// Running reports whether the session executes now (Active).
func (c *Client) Running(ctx context.Context, sessionID string) (bool, error) {
	active, err := c.Active(ctx)
	return active[sessionID], err
}

// Job is one background job of a session as the job list serves it: a shell command that outlived its timeout
// (kind shell) or a subagent (kind subagent). Status is running while it runs; a job that ended is no longer listed.
//
// Measured, opencode serve 2.7.0: a job a server restart killed stays listed as running for good, and a later round of
// the same subagent adds a second row under the same id. Only the start time tells the two apart.
type Job struct {
	Kind      string `json:"kind"`
	ID        string `json:"id"`
	SessionID string `json:"sessionID"`
	Status    string `json:"status"`
	Title     string `json:"title"`
	// ShellID is a shell job's shell.
	ShellID string `json:"shellID,omitempty"`
	Time    struct {
		// Started is in milliseconds since the epoch.
		Started int64 `json:"started"`
	} `json:"time"`
}

// Jobs returns the session's background jobs, its subagent sessions' included. The job API sits under
// /api/experimental/ and may change with a server version; Flow pins the server's version, so a change shows up as a
// failing call here, not silently.
func (c *Client) Jobs(ctx context.Context, sessionID string) ([]Job, error) {
	q := url.Values{}
	q.Set("sessionID", sessionID)
	q.Set("descendants", "true")
	var out struct {
		Data []Job `json:"data"`
	}
	if err := c.call(ctx, http.MethodGet, "/api/experimental/job?"+q.Encode(), nil, &out); err != nil {
		return nil, err
	}
	return out.Data, nil
}

// ShellOutput is one page of a shell's captured combined output: Output, which ends at byte Cursor, of Size bytes
// captured so far.
type ShellOutput struct {
	Output    string `json:"output"`
	Cursor    int64  `json:"cursor"`
	Size      int64  `json:"size"`
	Truncated bool   `json:"truncated"`
}

// ShellOutput reads at most limit bytes of a shell's output from byte cursor (GET /api/shell/{id}/output, "Page
// through captured combined output by absolute byte cursor"); limit 0 reads none and reports the size. The server
// moves the page's edges off a split UTF-8 character, so a page may hold a few bytes fewer, or start a few later. A
// shell the server does not have is a 404 (IsNotFound). The shell routes are location-scoped: without directory the
// server looks in its default directory, where a session's shell is not, and answers 404; "" sends none.
func (c *Client) ShellOutput(ctx context.Context, directory, shellID string, cursor, limit int64) (ShellOutput,
	error) {
	q := url.Values{}
	q.Set("cursor", strconv.FormatInt(cursor, 10))
	q.Set("limit", strconv.FormatInt(limit, 10))
	if directory != "" {
		q.Set("location[directory]", directory)
	}
	var out struct {
		Data ShellOutput `json:"data"`
	}
	p := "/api/shell/" + url.PathEscape(shellID) + "/output?" + q.Encode()
	if err := c.call(ctx, http.MethodGet, p, nil, &out); err != nil {
		return ShellOutput{}, err
	}
	return out.Data, nil
}

// CancelJob stops a background job. The server then reports the job's result to the session as a synthetic inbox
// item (metadata.state: cancelled) and starts a run for it, which wakes the model: the caller has to stop that run. A
// job the server no longer has ended meanwhile, so a 404 is no error. Experimental like Jobs: Flow pins the server's
// version.
func (c *Client) CancelJob(ctx context.Context, id string) error {
	return c.cancelJob(ctx, id, "")
}

// CancelJobQuiet stops a background job without a result item: nobody is woken for it. Measured, opencode serve 2.7.0:
// on a subagent whose result is held back it ends the subagent and its shells, with nothing for the parent; on a
// subagent's shell it ends the shell and wakes nobody, but releases a result held back for that shell alone. On a
// subagent whose round runs it is not quiet: the round ends interrupted and the parent runs for a cancelled result.
func (c *Client) CancelJobQuiet(ctx context.Context, id string) error {
	return c.cancelJob(ctx, id, "?quiet=true")
}

func (c *Client) cancelJob(ctx context.Context, id, query string) error {
	err := c.call(ctx, http.MethodPost, "/api/experimental/job/"+url.PathEscape(id)+"/cancel"+query, nil, nil)
	if IsNotFound(err) {
		return nil
	}
	return err
}

// ServerPID is the server's process id. Measured, opencode serve 2.7.0: it is the one thing the server tells that says
// it restarted (the stream id of server.connected is new on every connection). A server that stops or starts answers
// 503 with a body that names a pid too, which is an error here.
func (c *Client) ServerPID(ctx context.Context) (int, error) {
	var out struct {
		PID int `json:"pid"`
	}
	if err := c.call(ctx, http.MethodGet, "/api/info", nil, &out); err != nil {
		return 0, err
	}
	if out.PID == 0 {
		return 0, errors.New("opencode: the server's info names no pid")
	}
	return out.PID, nil
}

// ModelLimits returns the context limit of every model the server offers, by "<providerID>/<modelID>" (the form a
// step's model takes in the translator): the model's input limit when it has one, else its context window, which is
// where the server compacts. A model with neither, or without a provider, is left out.
//
// The limits come from GET /api/model ("List models", the server's current snapshot of chat models); /api/provider
// carries no models on 2.4.4. Observed on 2.4.4: { "data": [model…], "location": … }, a model holding id, modelID,
// providerID, name and limit { context, input?, output } among other fields. The envelope is read loosely (modelLists).
// A list that yields no limit (empty, or models without limit data) is an empty map; a body with no model list at all
// is an error that names the body's keys, never its values.
//
// The list is the directory's: a project's own provider config adds models, and a call without a location answers for
// the server's default directory. directory scopes it as the location query does elsewhere (mcpPath); "" sends none.
func (c *Client) ModelLimits(ctx context.Context, directory string) (map[string]int64, error) {
	path := "/api/model"
	if directory != "" {
		path += "?" + url.Values{"location[directory]": {directory}}.Encode()
	}
	var body any
	if err := c.call(ctx, http.MethodGet, path, nil, &body); err != nil {
		return nil, err
	}
	// The first place that yields a limit is the list: an empty list in one place does not hide a full one in another.
	lists := modelLists(body)
	if len(lists) == 0 {
		return nil, fmt.Errorf("opencode: model list not understood: %s", bodyShape(body))
	}
	for _, list := range lists {
		limits := map[string]int64{}
		for _, e := range list {
			m, ok := e.(map[string]any)
			if !ok {
				continue
			}
			if key, limit := modelKey(m), modelLimit(m); key != "" && limit > 0 {
				limits[key] = limit
			}
		}
		if len(limits) > 0 {
			return limits, nil
		}
	}
	return map[string]int64{}, nil
}

// listKeys are the keys a model list may sit under, at the top level and once more inside an object data.
var listKeys = []string{"data", "items", "all", "models"}

// modelLists are the arrays the body may hold its models in, in the order they are tried: the body itself when it is
// an array; under data, items, all or models; and when data is an object, under the same keys inside it.
func modelLists(body any) [][]any {
	if arr, ok := body.([]any); ok {
		return [][]any{arr}
	}
	top, ok := body.(map[string]any)
	if !ok {
		return nil
	}
	var out [][]any
	for _, k := range listKeys {
		if arr, ok := top[k].([]any); ok {
			out = append(out, arr)
		}
	}
	if data, ok := top["data"].(map[string]any); ok {
		for _, k := range listKeys {
			if arr, ok := data[k].([]any); ok {
				out = append(out, arr)
			}
		}
	}
	return out
}

// modelKey is a model's "<providerID>/<modelID>", the string a step's model is built as (translate): with a modelID
// always the two joined, whatever the modelID starts with. Without one, the id under its providerID, or the id as it
// is when it already starts with the provider. Empty without a provider or a model id.
func modelKey(m map[string]any) string {
	provider, _ := m["providerID"].(string)
	if provider == "" {
		return ""
	}
	if id, _ := m["modelID"].(string); id != "" {
		return provider + "/" + id
	}
	id, _ := m["id"].(string)
	if id == "" {
		return ""
	}
	if strings.HasPrefix(id, provider+"/") {
		return id
	}
	return provider + "/" + id
}

// modelLimit is a model's limit: limit.input when positive, else limit.context; a model without a limit object may
// carry a flat contextLimit or context number instead. 0 when it has none.
func modelLimit(m map[string]any) int64 {
	if limit, ok := m["limit"].(map[string]any); ok {
		if n := number(limit["input"]); n > 0 {
			return n
		}
		return max(number(limit["context"]), 0)
	}
	if n := number(m["contextLimit"]); n > 0 {
		return n
	}
	return max(number(m["context"]), 0)
}

// number is a JSON number as an int64, 0 for anything else.
func number(v any) int64 {
	f, _ := v.(float64)
	return int64(f)
}

// maxShapeKeys caps the key names bodyShape lists per object.
const maxShapeKeys = 20

// bodyShape describes a body ModelLimits found no model list in by its key names alone, never a value: the top level,
// and data when it is there.
func bodyShape(body any) string {
	parts := []string{"top " + shapeOf(body)}
	if top, ok := body.(map[string]any); ok {
		if data, ok := top["data"]; ok {
			parts = append(parts, "data "+shapeOf(data))
		}
	}
	return strings.Join(parts, ", ")
}

// shapeOf is a value's shape: an object's sorted key names (at most maxShapeKeys, then "…"), or the type's name.
func shapeOf(v any) string {
	switch x := v.(type) {
	case map[string]any:
		keys := slices.Sorted(maps.Keys(x))
		if len(keys) > maxShapeKeys {
			keys = append(keys[:maxShapeKeys], "…")
		}
		return "{" + strings.Join(keys, ", ") + "}"
	case []any:
		return "array"
	case string:
		return "string"
	case float64:
		return "number"
	case bool:
		return "bool"
	case nil:
		return "null"
	}
	return "unknown"
}

// PendingPermissions returns the session's permission requests nobody answered yet, each as the data of a
// permission.asked frame: the requests a catch-up cannot rebuild from the message list.
func (c *Client) PendingPermissions(ctx context.Context, sessionID string) ([]json.RawMessage, error) {
	var out struct {
		Data []json.RawMessage `json:"data"`
	}
	if err := c.call(ctx, http.MethodGet, "/api/session/"+url.PathEscape(sessionID)+"/permission", nil, &out); err != nil {
		return nil, err
	}
	return out.Data, nil
}

// PendingForms returns the session's question forms nobody answered yet, each in the shape of a form.created frame's
// data.form.
func (c *Client) PendingForms(ctx context.Context, sessionID string) ([]json.RawMessage, error) {
	var out struct {
		Data []json.RawMessage `json:"data"`
	}
	if err := c.call(ctx, http.MethodGet, "/api/session/"+url.PathEscape(sessionID)+"/form", nil, &out); err != nil {
		return nil, err
	}
	return out.Data, nil
}

// messagePageLimit is the page size MessagesSince asks for: one page is one round trip of the walk back.
const messagePageLimit = 50

// maxMessagePages bounds that walk. A turn's record sits at the newest end of the session, so a message that is not
// there must not make the walk read a whole long session.
const maxMessagePages = 20

// maxTurnPages bounds the walk to an entry known to be in the list (MessagesSinceDelivered): only the turn's own length
// lies before it, and one long turn can hold thousands of steps.
const maxTurnPages = 400

// messagePage is one answer of the message list.
type messagePage struct {
	Data   []Message `json:"data"`
	Cursor struct {
		Next string `json:"next"`
	} `json:"cursor"`
}

// MessagesSince returns the message list's entries newer than the entry messageID, oldest first, and whether that
// entry was in the list. The entry is a turn's trigger: the owner's prompt (user), or the inbox item a run the server
// started was delivered for (synthetic). The list is newest first, so the walk collects every entry it passes on the
// way back and turns the collection around once it reaches the entry. A page's cursor.next leads further back and
// carries the order itself, so only the first page asks for desc. false comes back once the list ends, a page holds no
// entries, or the walk hits its bound; no entries come with it, since what lies before an entry that is not there
// cannot be placed.
func (c *Client) MessagesSince(ctx context.Context, sessionID, messageID string) ([]Message, bool, error) {
	return c.walkBack(ctx, sessionID, maxMessagePages, func(m Message) bool { return m.ID == messageID })
}

// MessagesSinceDelivered is MessagesSince for an entry the server is known to have delivered, so the list holds it: it
// walks back further.
func (c *Client) MessagesSinceDelivered(ctx context.Context, sessionID, messageID string) ([]Message, bool, error) {
	return c.walkBack(ctx, sessionID, maxTurnPages, func(m Message) bool { return m.ID == messageID })
}

// MessagesSinceIdle returns the entries of the execution running now, oldest first: the entries newer than the newest
// idle entry, which is the end of the execution before it. While an execution runs, no idle entry sits above its
// entries yet, so its trigger is the oldest of them. false comes back as MessagesSince's does when no idle entry is
// reached (a list that ends first, an empty page, the page bound); an idle entry at the very top gives true with no
// entries, an execution that ended already.
func (c *Client) MessagesSinceIdle(ctx context.Context, sessionID string) ([]Message, bool, error) {
	return c.walkBack(ctx, sessionID, maxMessagePages, func(m Message) bool { return m.Type == "idle" })
}

// MessagesOfLastExecution returns the entries of the session's newest execution, oldest first, whether it still runs or
// just ended: the entries above the newest idle entry that ends an earlier execution, the newest execution's own end
// included when the list's newest entry is that end. A session with no earlier execution gives its whole list, as far
// as the page bound reaches back.
func (c *Client) MessagesOfLastExecution(ctx context.Context, sessionID string) ([]Message, error) {
	newest := true
	msgs, _, err := c.walk(ctx, sessionID, maxMessagePages, func(m Message) bool {
		top := newest
		newest = false
		return m.Type == "idle" && !top
	})
	return msgs, err
}

// JobResult returns the session's newest synthetic entry that carries the result of the background job, named by its job
// id or its shell's: its metadata says how the job ended, and its id is the item the run it woke was started for. false
// when the walk back ends without one: a result still in the session's inbox is in no list yet.
func (c *Client) JobResult(ctx context.Context, sessionID, job string) (Message, bool, error) {
	if job == "" {
		return Message{}, false, nil // an entry without metadata names no job either
	}
	var result Message
	_, found, err := c.walk(ctx, sessionID, maxMessagePages, func(m Message) bool {
		if m.Type != "synthetic" || (m.Metadata.JobID != job && m.Metadata.ShellID != job) {
			return false
		}
		result = m
		return true
	})
	return result, found, err
}

// walkBack reads the message list from its newest end until an entry matches stop, and returns the entries above that
// one, oldest first; false when the walk ends without a match, after pages at the latest (see MessagesSince).
func (c *Client) walkBack(ctx context.Context, sessionID string, pages int, stop func(Message) bool) ([]Message, bool, error) {
	msgs, found, err := c.walk(ctx, sessionID, pages, stop)
	if err != nil || !found {
		return nil, false, err
	}
	return msgs, true, nil
}

// walk is walkBack that also returns the entries it passed when no entry matched: the whole list, or as much of it as
// the bound of pages reaches back, oldest first.
func (c *Client) walk(ctx context.Context, sessionID string, pages int, stop func(Message) bool) ([]Message, bool, error) {
	var newer []Message
	cursor := ""
	for range pages {
		q := url.Values{}
		q.Set("limit", strconv.Itoa(messagePageLimit))
		if cursor == "" {
			q.Set("order", "desc")
		} else {
			q.Set("cursor", cursor)
		}
		var out messagePage
		path := "/api/session/" + url.PathEscape(sessionID) + "/message?" + q.Encode()
		if err := c.call(ctx, http.MethodGet, path, nil, &out); err != nil {
			return nil, false, err
		}
		for _, m := range out.Data {
			if stop(m) {
				slices.Reverse(newer)
				return newer, true, nil
			}
			newer = append(newer, m)
		}
		if len(out.Data) == 0 || out.Cursor.Next == "" {
			// A page past the last entry holds nothing, next or not: walking on would not reach the message either.
			break
		}
		cursor = out.Cursor.Next
	}
	slices.Reverse(newer)
	return newer, false, nil
}
