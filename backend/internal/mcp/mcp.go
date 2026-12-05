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

// The variables naming the caller to the tool server, set in its own process environment by the agent's adapter
// (the Claude start spec's MCP server env, OpenCode's MCP config environment), never in the session's.
const (
	// SessionIDVar is the Flow session that started the server. Under OpenCode a subagent's call reaches its
	// parent's server, so it names the parent session.
	SessionIDVar = "BACKEND_SESSION_ID"
	// ProjectIDVar is that session's project, which list_projects marks current; absent: no project is marked.
	ProjectIDVar = "BACKEND_PROJECT_ID"
)

// server holds what the tools read; tests point projectsFile, secretFile, previewFile and specFile elsewhere.
// sessionID and projectID come from the process environment at start (SessionIDVar, ProjectIDVar).
type server struct {
	projectsFile string
	secretFile   func(sessionID, name string) string // layout.SecretFile
	previewFile  string                              // layout.PreviewFile
	specFile     func(sessionID string) string       // layout.SessionSpecFile
	sessionID    string
	projectID    string
	tools        []tool
}

// Run is "flowd mcp": newline-delimited JSON-RPC 2.0 on stdin/stdout until stdin ends (exit status 0). stdout
// carries only the protocol and nothing is logged (the environment may hold secrets); stderr only reports a failed
// write to stdout, which ends the server with 1. Of the environment it reads SessionIDVar and ProjectIDVar only.
func Run(_ []string, stdin io.Reader, stdout, stderr io.Writer) int {
	s := serverFromEnv(layout.ProjectsFile, os.Getenv)
	if err := s.serve(context.Background(), stdin, stdout); err != nil {
		_, _ = fmt.Fprintln(stderr, "flow mcp: write failed:", err)
		return 1
	}
	return 0
}

// serverFromEnv builds the server with session and project from getenv, asked for those two variables only.
func serverFromEnv(projectsFile string, getenv func(string) string) *server {
	return newServer(projectsFile, getenv(SessionIDVar), getenv(ProjectIDVar))
}

func newServer(projectsFile, sessionID, projectID string) *server {
	s := &server{projectsFile: projectsFile, secretFile: layout.SecretFile, previewFile: layout.PreviewFile,
		specFile: layout.SessionSpecFile, sessionID: sessionID, projectID: projectID}
	s.tools = []tool{s.listProjectsTool(), s.requestSecretTool(), s.previewTool()}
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

// serve answers requests until in ends; only a failed write is an error.
func (s *server) serve(ctx context.Context, in io.Reader, out io.Writer) error {
	r := bufio.NewReaderSize(in, 64<<10)
	for {
		line, tooLong, ended := readLine(r)
		var err error
		switch {
		case tooLong:
			err = writeResponse(out, parseError())
		case len(bytes.TrimSpace(line)) > 0:
			err = s.handleLine(ctx, line, out)
		}
		if err != nil {
			return err
		}
		if ended {
			return nil // EOF or a read error: the client is gone
		}
	}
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

func (s *server) handleLine(ctx context.Context, line []byte, out io.Writer) error {
	req, ok := parse(line)
	if !ok {
		return writeResponse(out, parseError())
	}
	if len(req.ID) == 0 {
		return nil // a notification: no answer
	}
	result, rerr := s.dispatch(ctx, req)
	return writeResponse(out, response{JSONRPC: "2.0", ID: req.ID, Result: result, Error: rerr})
}

// parseError answers a line that cannot be read (not JSON, or over maxLine): its id is unknown, so it is null
// (JSON-RPC 2.0).
func parseError() response {
	return response{JSONRPC: "2.0", ID: json.RawMessage("null"),
		Error: &rpcError{Code: codeParseError, Message: "parse error"}}
}

// writeResponse sends one response line.
func writeResponse(out io.Writer, resp response) error {
	data, err := json.Marshal(resp)
	if err != nil {
		return err
	}
	_, err = out.Write(append(data, '\n'))
	return err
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
