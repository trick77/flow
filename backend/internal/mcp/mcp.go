package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"sync"

	"github.com/trick77/ship/kit/version"

	"github.com/trick77/flow/internal/layout"
)

const (
	// maxLine is the longest request line served; a longer one is answered as unreadable (a parse error).
	maxLine = 4 << 20
	// defaultProtocolVersion answers a client that names none in initialize.
	defaultProtocolVersion = "2025-06-18"

	codeParseError     = -32700
	codeMethodNotFound = -32601
	codeInvalidParams  = -32602
)

// protocolVersions are the MCP revisions served, newest first: initialize answers the client's when it is one of
// them, else the newest. Not 2025-03-26: that revision asks servers to accept JSON-RPC batches, which this one does
// not.
var protocolVersions = []string{"2025-11-25", "2025-06-18", "2024-11-05"}

// tool is one entry of the tool table: its tools/list definition and its handler.
type tool struct {
	name, description string
	inputSchema       map[string]any // JSON Schema of the arguments
	annotations       map[string]any // "annotations" in tools/list, omitted when nil
	meta              map[string]any // "_meta" in tools/list, omitted when nil
	// call runs the tool; args is params.arguments, meta params._meta of the request (either may be empty).
	call func(ctx context.Context, args, meta json.RawMessage) (text string, isError bool)
}

// The variables naming the caller to the tool server and choosing its tools, set in its own process environment by the agent's adapter
// (the Claude start spec's MCP server env, OpenCode's MCP config environment), never in the session's.
const (
	// SessionIDVar is the Flow session that started the server. Under OpenCode a subagent's call reaches its
	// parent's server, so it names the parent session.
	SessionIDVar = "BACKEND_SESSION_ID"
	// ProjectIDVar is that session's project, which list_projects marks current; absent: no project is marked.
	ProjectIDVar = "BACKEND_PROJECT_ID"
	// TokenVar is the session's MCP token, sent with every request to flowd; flowd checks it against the session's
	// env file. A convenience that names the caller, not a boundary.
	TokenVar = "BACKEND_MCP_TOKEN" //nolint:gosec // a variable's name, not a credential
	// PlanVar, set to anything, adds propose_plan to the tools. Only OpenCode's adapter sets it: Claude Code has a
	// plan tool of its own.
	PlanVar = "BACKEND_MCP_PLAN"
	// LeadVar, set to anything, adds end_session to the tools. Only the Claude start spec of an orchestrator session
	// sets it.
	LeadVar = "BACKEND_MCP_LEAD"
	// ReportVar, set to anything, adds report_run to the tools. Both adapters set it for a session a schedule
	// started (SessionSpec.ScheduleRun). LeadVar wins over it: the two are never offered together.
	ReportVar = "BACKEND_MCP_REPORT"
	// DeployVar, set to anything, adds deploy and deploy_status to the tools. Both adapters set it for a session no session started,
	// while a deploy server is registered (SessionSpec.Deploy).
	DeployVar = "BACKEND_MCP_DEPLOY"
	// ChildVar, set to anything, marks a session another session started (SessionSpec.ParentID): Flow refuses it
	// create_session, wait_for_sessions, end_session, report_run, deploy and deploy_status (childCaller), so it is
	// offered none of them; send_message, get_status and list_sessions stay. Both adapters set it; it wins over
	// LeadVar, ReportVar and DeployVar.
	ChildVar = "BACKEND_MCP_CHILD"
	// ChatVar, set only for the Flow chat, marks its server: it then serves only the chat's tools and none of the
	// others. They read, except propose_action, which stores a proposal only the owner applies.
	ChatVar = "BACKEND_MCP_CHAT"
)

// switches choose the tools beyond the base ones, each set by its variable (PlanVar, LeadVar, ReportVar, DeployVar,
// ChildVar); chat (ChatVar) is its own set and wins over all of them.
type switches struct {
	plan, lead, report, deploy, child, chat bool
}

// server holds what the tools read; tests point projectsFile, secretFile, previewFile, specFile and socket
// elsewhere. sessionID, projectID and token come from the process environment at start (SessionIDVar, ProjectIDVar,
// TokenVar).
type server struct {
	projectsFile string
	secretFile   func(sessionID, name string) string // layout.SecretFile
	previewFile  string                              // layout.PreviewFile
	specFile     func(sessionID string) string       // layout.SessionSpecFile
	socket       string                              // layout.FlowdSocket
	sessionID    string
	projectID    string
	token        string
	tools        []tool
}

// Run is "flowd mcp": newline-delimited JSON-RPC 2.0 on stdin/stdout until stdin ends (exit status 0). stdout
// carries only the protocol and nothing is logged (the environment may hold secrets); stderr only reports a failed
// write to stdout, which ends the server with 1. Of the environment it reads SessionIDVar, ProjectIDVar, TokenVar,
// PlanVar, LeadVar, ReportVar, DeployVar, ChildVar and ChatVar only.
func Run(_ []string, stdin io.Reader, stdout, stderr io.Writer) int {
	s := serverFromEnv(layout.ProjectsFile, os.Getenv)
	if err := s.serve(context.Background(), stdin, stdout); err != nil {
		_, _ = fmt.Fprintln(stderr, "flow mcp: write failed:", err)
		return 1
	}
	return 0
}

// serverFromEnv builds the server with session, project, token and the switches from getenv, asked for those nine
// variables only (ChatVar among them).
func serverFromEnv(projectsFile string, getenv func(string) string) *server {
	sessionID := getenv(SessionIDVar)
	projectID := getenv(ProjectIDVar)
	token := getenv(TokenVar)
	sw := switches{plan: getenv(PlanVar) != "", lead: getenv(LeadVar) != "", report: getenv(ReportVar) != "",
		deploy: getenv(DeployVar) != "", child: getenv(ChildVar) != "", chat: getenv(ChatVar) != ""}
	return newServer(projectsFile, sessionID, projectID, token, sw)
}

// newServer builds the server; plan adds propose_plan to its tools, lead end_session, report report_run, deploy
// deploy and deploy_status. With lead, report adds nothing: a schedule starts no orchestrator, and every switch at once
// would pass the tool count agreed. child leaves out what Flow refuses a started session: create_session,
// wait_for_sessions, end_session, report_run, deploy and deploy_status; it may still message and read sessions. chat
// replaces the tools with the chat's (chatTools: they read, except propose_action, which stores a proposal only the
// owner applies) and wins over every other switch: no base tools.
func newServer(projectsFile, sessionID, projectID, token string, sw switches) *server {
	s := &server{projectsFile: projectsFile, secretFile: layout.SecretFile, previewFile: layout.PreviewFile,
		specFile: layout.SessionSpecFile, socket: layout.FlowdSocket, sessionID: sessionID, projectID: projectID,
		token: token}
	if sw.chat {
		s.tools = s.chatTools()
		return s
	}
	s.tools = []tool{s.listProjectsTool(), s.requestSecretTool(), s.previewTool()}
	if !sw.child {
		s.tools = append(s.tools, s.createSessionTool())
	}
	s.tools = append(s.tools, s.sendMessageTool(), s.getStatusTool(), s.listSessionsTool())
	if !sw.child {
		s.tools = append(s.tools, s.waitForSessionsTool())
		switch {
		case sw.lead:
			s.tools = append(s.tools, s.endSessionTool())
		case sw.report:
			s.tools = append(s.tools, s.reportRunTool())
		}
		if sw.deploy {
			s.tools = append(s.tools, s.deployTool(), s.deployStatusTool())
		}
	}
	if sw.plan {
		s.tools = append(s.tools, s.proposePlanTool())
	}
	return s
}

type request struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// serve answers requests until in ends; only a failed write is an error. A tools/call runs in its own goroutine, so
// a call that blocks (wait_for_sessions) holds back no later request; everything else is answered inline. A
// notifications/cancelled cancels the call it names, and the end of the input cancels every running one: a canceled
// call writes no result. serve returns once the input ended or a write failed, after every running call has ended.
func (s *server) serve(ctx context.Context, in io.Reader, out io.Writer) error {
	o := &output{w: out}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	calls := &running{cancel: map[string]*runningCall{}}
	r := bufio.NewReaderSize(in, 64<<10)
	for {
		line, tooLong, ended := readLine(r)
		switch {
		case tooLong:
			_ = o.write(parseError())
		case len(bytes.TrimSpace(line)) > 0:
			s.handleLine(ctx, line, o, calls)
		}
		if o.failed() != nil || ended {
			break // ended: EOF or a read error, the client is gone
		}
	}
	cancel()
	calls.wg.Wait()
	return o.failed()
}

// running holds the tools/calls under way, by request id, so a cancellation can reach them.
type running struct {
	wg     sync.WaitGroup
	mu     sync.Mutex
	cancel map[string]*runningCall
}

// runningCall is one call's cancel; a pointer, so a later call reusing the id does not lose its own.
type runningCall struct{ cancel context.CancelFunc }

// start registers a call under id; the returned func forgets it again.
func (r *running) start(id string, cancel context.CancelFunc) (forget func()) {
	c := &runningCall{cancel: cancel}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cancel[id] = c
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.cancel[id] == c {
			delete(r.cancel, id)
		}
	}
}

// stop cancels the call under id, if one runs.
func (r *running) stop(id string) {
	r.mu.Lock()
	c := r.cancel[id]
	r.mu.Unlock()
	if c != nil {
		c.cancel()
	}
}

// idKey is a request id as running keys it: the JSON value as sent, so 1 and "1" stay apart.
func idKey(id json.RawMessage) string { return string(bytes.TrimSpace(id)) }

// output serializes the response lines of serve and its running calls: one whole line per write. After a failed
// write it writes nothing more.
type output struct {
	mu  sync.Mutex
	w   io.Writer
	err error
}

// write sends one response line; it returns the first write error, this one's or an earlier one's.
func (o *output) write(resp response) error {
	data, err := json.Marshal(resp)
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.err != nil {
		return o.err
	}
	if err == nil {
		_, err = o.w.Write(append(data, '\n'))
	}
	o.err = err
	return err
}

// failed is the first write error, nil while every write succeeded.
func (o *output) failed() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.err
}

// readLine returns the next line without its newline; a line longer than maxLine comes back empty with tooLong set.
// ended is set once the input ends (EOF or a read error), possibly together with a last unterminated line.
func readLine(r *bufio.Reader) (line []byte, tooLong, ended bool) {
	var buf []byte
	for {
		chunk, err := r.ReadSlice('\n')
		if !tooLong {
			if len(buf)+len(chunk) > maxLine+1 {
				tooLong, buf = true, nil
			} else {
				buf = append(buf, chunk...)
			}
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if tooLong {
			return nil, true, err != nil
		}
		return bytes.TrimSuffix(buf, []byte("\n")), false, err != nil
	}
}

// parse decodes a request line; ok is false for a line that is not JSON.
func parse(line []byte) (req request, ok bool) {
	ok = json.Unmarshal(line, &req) == nil
	return req, ok
}

// handleLine answers one request line; a tools/call is answered from its own goroutine, held in calls, unless it was
// canceled by then. Write errors stay in o.
func (s *server) handleLine(ctx context.Context, line []byte, o *output, calls *running) {
	req, ok := parse(line)
	if !ok {
		_ = o.write(parseError())
		return
	}
	if len(req.ID) == 0 {
		if req.Method == "notifications/cancelled" {
			var p struct {
				RequestID json.RawMessage `json:"requestId"`
			}
			if json.Unmarshal(req.Params, &p) == nil && len(p.RequestID) > 0 {
				calls.stop(idKey(p.RequestID))
			}
		}
		return // a notification: no answer
	}
	if req.Method != "tools/call" {
		result, rerr := s.dispatch(ctx, req)
		_ = o.write(response{JSONRPC: "2.0", ID: req.ID, Result: result, Error: rerr})
		return
	}
	cctx, cancel := context.WithCancel(ctx)
	forget := calls.start(idKey(req.ID), cancel)
	calls.wg.Add(1)
	go func() {
		defer calls.wg.Done()
		defer cancel()
		defer forget()
		result, rerr := s.dispatch(cctx, req)
		if cctx.Err() != nil {
			return // canceled: the client takes no result
		}
		_ = o.write(response{JSONRPC: "2.0", ID: req.ID, Result: result, Error: rerr})
	}()
}

// parseError answers a line that cannot be read (not JSON, or over maxLine): its id is unknown, so it is null
// (JSON-RPC 2.0).
func parseError() response {
	return response{JSONRPC: "2.0", ID: json.RawMessage("null"),
		Error: &rpcError{Code: codeParseError, Message: "parse error"}}
}

func (s *server) dispatch(ctx context.Context, req request) (any, *rpcError) {
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &p)
		v := p.ProtocolVersion
		switch {
		case v == "":
			v = defaultProtocolVersion
		case !slices.Contains(protocolVersions, v):
			v = protocolVersions[0]
		}
		return map[string]any{
			"protocolVersion": v,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "flow", "version": version.String()},
		}, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		list := make([]map[string]any, 0, len(s.tools))
		for _, t := range s.tools {
			d := map[string]any{"name": t.name, "description": t.description, "inputSchema": t.inputSchema}
			if t.annotations != nil {
				d["annotations"] = t.annotations
			}
			if t.meta != nil {
				d["_meta"] = t.meta
			}
			list = append(list, d)
		}
		return map[string]any{"tools": list}, nil
	case "tools/call":
		return s.callTool(ctx, req.Params)
	default:
		return nil, &rpcError{Code: codeMethodNotFound, Message: "method not found"}
	}
}

func (s *server) callTool(ctx context.Context, params json.RawMessage) (any, *rpcError) {
	var p struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
		Meta      json.RawMessage `json:"_meta"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &rpcError{Code: codeInvalidParams, Message: "invalid params"}
	}
	for _, t := range s.tools {
		if t.name != p.Name {
			continue
		}
		text, isError := t.call(ctx, p.Arguments, p.Meta)
		res := map[string]any{"content": []map[string]any{{"type": "text", "text": text}}}
		if isError {
			res["isError"] = true
		}
		return res, nil
	}
	return nil, &rpcError{Code: codeInvalidParams, Message: "unknown tool: " + p.Name}
}
