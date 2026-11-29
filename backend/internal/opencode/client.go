package opencode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// CallTimeout bounds every call but the event stream, which lives until its context ends. A var for tests.
var CallTimeout = 30 * time.Second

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

// Message is one entry of a session's message list, the server's record of a turn: the owner's prompt (user), one
// model step (assistant), the end of an execution (idle), or a background result the server queued for a subagent of
// the session (synthetic). A step the turn's interrupt cut off reports no cost and no tokens; a call's input, output
// and failure sit in its parts.
type Message struct {
	ID     string   `json:"id"`
	Type   string   `json:"type"`
	Text   string   `json:"text"`
	Model  Model    `json:"model"`
	Parts  []Part   `json:"content"`
	Cost   *float64 `json:"cost"`
	Tokens *Tokens  `json:"tokens"`
	// Outcome is an idle entry's: succeeded, interrupted or failed.
	Outcome string `json:"outcome"`
	// Metadata is a synthetic entry's: the child session whose report it carries, and what it reports.
	Metadata MessageMetadata `json:"metadata"`
	// Done is the entry's time.completed: a step still streaming has none.
	Done bool `json:"-"`
}

// MessageMetadata is a synthetic entry's metadata: the source it came from ("subagent" for a child's report) and the
// child session that reports, which is the session the server started and queued this item for.
type MessageMetadata struct {
	Source  string `json:"source"`
	ChildID string `json:"childID"`
}

// UnmarshalJSON reads an entry's time the way a part's is read: the time sits in a "time" object beside the fields
// the row uses, so the decode lifts its completion onto the entry.
func (m *Message) UnmarshalJSON(b []byte) error {
	var v struct {
		ID       string          `json:"id"`
		Type     string          `json:"type"`
		Text     string          `json:"text"`
		Model    Model           `json:"model"`
		Parts    []Part          `json:"content"`
		Cost     *float64        `json:"cost"`
		Tokens   *Tokens         `json:"tokens"`
		Outcome  string          `json:"outcome"`
		Metadata MessageMetadata `json:"metadata"`
		Time     struct {
			Completed int64 `json:"completed"`
		} `json:"time"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*m = Message{ID: v.ID, Type: v.Type, Text: v.Text, Model: v.Model, Parts: v.Parts, Cost: v.Cost,
		Tokens: v.Tokens, Outcome: v.Outcome, Metadata: v.Metadata, Done: v.Time.Completed != 0}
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
}

// UnmarshalJSON reads a part's times: they sit in a "time" object beside the fields the row uses, so the decode
// lifts them onto the part itself.
func (p *Part) UnmarshalJSON(b []byte) error {
	var v struct {
		Type  string     `json:"type"`
		Text  string     `json:"text"`
		ID    string     `json:"id"`
		Name  string     `json:"name"`
		State *ToolState `json:"state"`
		Time  struct {
			Created   int64 `json:"created"`
			Ran       int64 `json:"ran"`
			Completed int64 `json:"completed"`
		} `json:"time"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*p = Part{Type: v.Type, Text: v.Text, ID: v.ID, Name: v.Name, State: v.State,
		CreatedMs: v.Time.Created, CompletedMs: v.Time.Completed,
		Done: v.Time.Completed != 0, Ran: v.Time.Ran != 0}
	return nil
}

// ToolState is a tool call's state as an assistant entry holds it: its status, the input it was called with, its
// output, and the exit code of a command. A failed call's error and that exit code sit in nested objects, so the
// decode lifts them out; so is the session a call names, which is the child a subagent call started, with the status
// that session was left in.
type ToolState struct {
	Status       string          `json:"status"`
	Input        json.RawMessage `json:"input"`
	Content      json.RawMessage `json:"content"`
	Exit         *float64        `json:"-"`
	ErrorType    string          `json:"-"`
	ErrorMessage string          `json:"-"`
	// ChildSession is the session the call's metadata names: the subagent tool answers with the child's session id,
	// while its call still waits for the child.
	ChildSession string `json:"-"`
	// ChildStatus is the status the same metadata names: "running" while the child works on in the background, which is
	// what a call that returned at once says, while a call that waited for its subagent names the child not running.
	ChildStatus string `json:"-"`
}

// UnmarshalJSON reads a state's nested values: the exit code, the session and its status sit in "metadata" and a
// failure in "error", so the decode lifts them onto the state.
func (s *ToolState) UnmarshalJSON(b []byte) error {
	var v struct {
		Status   string          `json:"status"`
		Input    json.RawMessage `json:"input"`
		Content  json.RawMessage `json:"content"`
		Metadata struct {
			Exit      *float64 `json:"exit"`
			SessionID string   `json:"sessionID"`
			Status    string   `json:"status"`
		} `json:"metadata"`
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*s = ToolState{Status: v.Status, Input: v.Input, Content: v.Content, Exit: v.Metadata.Exit,
		ErrorType: v.Error.Type, ErrorMessage: v.Error.Message, ChildSession: v.Metadata.SessionID,
		ChildStatus: v.Metadata.Status}
	return nil
}

// Session is a session as opencode serve holds it. Directory is its workdir (location.directory).
type Session struct {
	ID        string
	Agent     string
	Title     string
	Model     Model
	Cost      float64
	Tokens    Tokens
	Directory string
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

// sessionJSON is opencode serve's session shape, shared with the event stream's frame envelope.
type sessionJSON struct {
	ID       string   `json:"id"`
	Title    string   `json:"title"`
	Agent    string   `json:"agent"`
	Model    Model    `json:"model"`
	Cost     float64  `json:"cost"`
	Tokens   Tokens   `json:"tokens"`
	Location location `json:"location"`
}

// Client is the sandbox's one opencode serve (V2 API under /api). It holds the password instead of putting it in
// the base URL, so no error text and no log line can carry it.
type Client struct {
	base     string
	password string
	http     *http.Client
}

// NewClient returns a Client for the opencode serve at base (http://127.0.0.1:<port>).
func NewClient(base, password string) *Client {
	return &Client{base: base, password: password, http: &http.Client{}}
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
	if len(e.Message) > maxMessage {
		e.Message = strings.ToValidUTF8(e.Message[:maxMessage], "")
	}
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

// EnsureSession creates the session, or returns the one already under that id.
func (c *Client) EnsureSession(ctx context.Context, s NewSession) (Session, error) {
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
	var out struct {
		Data sessionJSON `json:"data"`
	}
	if err := c.call(ctx, http.MethodPost, "/api/session", body, &out); err != nil {
		return Session{}, err
	}
	d := out.Data
	return Session{
		ID:        d.ID,
		Agent:     d.Agent,
		Title:     d.Title,
		Model:     d.Model,
		Cost:      d.Cost,
		Tokens:    d.Tokens,
		Directory: d.Location.Directory,
	}, nil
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

// Prompt enqueues a user message and returns its inbox id, which the session's inbox events carry.
func (c *Client) Prompt(ctx context.Context, sessionID, messageID, text string) (string, error) {
	body := struct {
		ID   string `json:"id,omitempty"`
		Text string `json:"text"`
	}{ID: messageID, Text: text}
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

// Running reports whether the session executes now: the active list holds every session that runs, and a session
// the server left after a restart holds none.
func (c *Client) Running(ctx context.Context, sessionID string) (bool, error) {
	var out struct {
		Data map[string]json.RawMessage `json:"data"`
	}
	if err := c.call(ctx, http.MethodGet, "/api/session/active", nil, &out); err != nil {
		return false, err
	}
	_, ok := out.Data[sessionID]
	return ok, nil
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

// messagePage is one answer of the message list.
type messagePage struct {
	Data   []Message `json:"data"`
	Cursor struct {
		Next string `json:"next"`
	} `json:"cursor"`
}

// MessagesSince returns the message list's entries newer than the user message messageID, oldest first, and whether
// that message was in the list. The list is newest first, so the walk collects every entry it passes on the way back
// and turns the collection around once it reaches the message. A page's cursor.next leads further back and carries
// the order itself, so only the first page asks for desc. false comes back once the list ends, a page holds no
// entries, or the walk hits its bound; no entries come with it, since what lies before a message that is not there
// cannot be placed.
func (c *Client) MessagesSince(ctx context.Context, sessionID, messageID string) ([]Message, bool, error) {
	var newer []Message
	cursor := ""
	for page := 0; page < maxMessagePages; page++ {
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
			if m.ID == messageID {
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
	return nil, false, nil
}
