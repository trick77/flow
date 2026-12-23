package e2e

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// request is what the scripts read of a Messages API request.
type request struct {
	Model    string          `json:"model"`
	Stream   bool            `json:"stream"`
	System   json.RawMessage `json:"system"`
	Messages []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"messages"`
	Tools []struct {
		Name string `json:"name"`
	} `json:"tools"`
}

// block is one content block of an answer: a text, or a tool call when Tool is set.
type block struct {
	Text  string
	Tool  string
	Input any
}

func text(s string) []block { return []block{{Text: s}} }

func call(tool string, input any) block { return block{Tool: tool, Input: input} }

// model answers Claude Code's requests from a script instead of a model. A request the script has no answer for is
// kept in unknown and refused: the test fails on it by name, rather than on whatever Claude Code does next.
type model struct {
	*httptest.Server
	script func(request) ([]block, bool)

	mu      sync.Mutex
	n       int
	unknown []string
	seen    []string
}

func newModel(t *testing.T, script func(request) ([]block, bool)) *model {
	t.Helper()
	m := &model{script: script}
	m.Server = httptest.NewServer(m)
	t.Cleanup(m.Close)
	return m
}

func (m *model) id(prefix string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.n++
	return fmt.Sprintf("%s_e2e%04d", prefix, m.n)
}

// note keeps what was asked; ok false: the script had no answer.
func (m *model) note(what string, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.seen = append(m.seen, what)
	if !ok {
		m.unknown = append(m.unknown, what)
	}
}

func (m *model) unanswered() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.unknown...)
}

func (m *model) requests() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.seen...)
}

func (m *model) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return // the client went away
	}
	switch {
	case r.URL.Path == "/v1/messages/count_tokens":
		writeJSON(w, map[string]any{"input_tokens": 100})
		return
	case r.URL.Path != "/v1/messages":
		// Side traffic (a reachability probe, the model list): Claude Code goes on without an answer.
		m.note(r.Method+" "+r.URL.Path, true)
		http.NotFound(w, r)
		return
	}
	var req request
	if err := json.Unmarshal(body, &req); err != nil {
		m.note("unreadable request: "+err.Error(), false)
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	blocks, ok := m.script(req)
	m.note(describe(req), ok)
	if !ok {
		w.WriteHeader(http.StatusBadRequest)
		writeJSON(w, map[string]any{"type": "error",
			"error": map[string]any{"type": "invalid_request_error", "message": "e2e: no scripted answer"}})
		return
	}
	m.answer(w, req, blocks)
}

// describe is a request in one line for a failure: model, tools, and the start of system prompt and last message.
func describe(r request) string {
	last := ""
	if n := len(r.Messages); n > 0 {
		last = r.Messages[n-1].Role + " " + string(r.Messages[n-1].Content)
	}
	return fmt.Sprintf("%s, %d messages, %d tools, system %s … last %s", r.Model, len(r.Messages), len(r.Tools),
		clip(string(r.System), 400), clip(last, 600))
}

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func (m *model) answer(w http.ResponseWriter, req request, blocks []block) {
	stop := "end_turn"
	content := make([]map[string]any, 0, len(blocks))
	for _, b := range blocks {
		if b.Tool == "" {
			content = append(content, map[string]any{"type": "text", "text": b.Text})
			continue
		}
		stop = "tool_use"
		content = append(content, map[string]any{"type": "tool_use", "id": m.id("toolu"), "name": b.Tool, "input": b.Input})
	}
	msg := map[string]any{"id": m.id("msg"), "type": "message", "role": "assistant", "model": req.Model,
		"content": content, "stop_reason": stop, "stop_sequence": nil,
		"usage": map[string]any{"input_tokens": 100, "output_tokens": 10}}
	if !req.Stream {
		writeJSON(w, msg)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	send := func(kind string, v map[string]any) {
		v["type"] = kind
		b, _ := json.Marshal(v)
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", kind, b)
	}
	msg["content"], msg["stop_reason"] = []any{}, nil
	send("message_start", map[string]any{"message": msg})
	for i, c := range content {
		start, delta := map[string]any{"type": "text", "text": ""}, map[string]any{"type": "text_delta", "text": c["text"]}
		if c["type"] == "tool_use" {
			in, _ := json.Marshal(c["input"])
			start = map[string]any{"type": "tool_use", "id": c["id"], "name": c["name"], "input": map[string]any{}}
			delta = map[string]any{"type": "input_json_delta", "partial_json": string(in)}
		}
		send("content_block_start", map[string]any{"index": i, "content_block": start})
		send("content_block_delta", map[string]any{"index": i, "delta": delta})
		send("content_block_stop", map[string]any{"index": i})
	}
	send("message_delta", map[string]any{"delta": map[string]any{"stop_reason": stop, "stop_sequence": nil},
		"usage": map[string]any{"output_tokens": 10}})
	send("message_stop", map[string]any{})
}

// has says whether the request offers the tool.
func (r request) has(tool string) bool {
	for _, t := range r.Tools {
		if t.Name == tool {
			return true
		}
	}
	return false
}

// said says whether any message of the request holds s, as JSON writes it.
func (r request) said(s string) bool {
	for _, m := range r.Messages {
		if strings.Contains(string(m.Content), s) {
			return true
		}
	}
	return false
}
