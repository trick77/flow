package mcp

import (
	"bufio"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
)

// The session tools: each call is relayed to flowd over layout.FlowdSocket as one control request, and Flow decides
// it. The server keeps no state of its own about started sessions.

const createSessionDescription = "Starts a session in this project for work that runs on its own while you go on; " +
	"the owner sees it. It cannot start sessions itself. Its report arrives by itself as a message."

const (
	childUnreachable = "Flow does not answer (flowd_unreachable). Try again later."
	childNoSession   = "This session cannot start sessions."
	childBadReply    = "Flow's answer cannot be read."
	childCreateArgs  = "The arguments do not fit: `title` and `prompt` are non-empty strings, `repos` an array of " +
		"strings, `mode`, `role` and `kind` strings."
	childSendArgs   = "The arguments do not fit: `session` and `text` are non-empty strings."
	childStatusArgs = "The arguments do not fit: `session` is a non-empty string."
	childListArgs   = "The arguments do not fit: `scope` is \"started\", \"all\" or \"archived\", `query` a " +
		"string."
	childWaitArgs = "The arguments do not fit: `sessions` is a non-empty array of strings, `any` a boolean."
	childCreated  = "It reports back as a message when its turn ends. Do not poll; end your turn when nothing " +
		"else is left to do."
	childHandoffCreated = "It is the owner's: no report, do not wait for it. Tell the owner it started."
	childReviewCreated  = "It checks the plan and sends no report. Call `wait_for_sessions` with it in this " +
		"turn; the answer holds its result."
	// childReviewsCreated is childReviewCreated for a round of several review sessions.
	childReviewsCreated = "They check the plan in parallel and send no report. Call `wait_for_sessions` with all of " +
		"them in this turn; the answer holds their results."
	childSent     = "Sent."
	childSentPeer = "Sent. It answers by itself with a message when its turn ends: do not wait for it, end your turn " +
		"when nothing else is left to do."
	childEnded        = "Ended."
	childPeerWaits    = " It waits for the owner now, so that can take a while."
	childNone         = "No sessions started."
	childNoMatch      = "No session matches."
	childNoneAll      = "No sessions found."
	childNoneArchived = "No archived session found, or none searchable yet: grep `.history/INDEX.md` beside `.sessions/`."
	childSearchOff    = "The semantic search is off or unreachable: grep `.history/INDEX.md` beside `.sessions/` instead."
	// childNotInHistory stands in a hit's line in place of its thread file.
	childNotInHistory = "thread not in .history yet"
	childPending      = " archived session(s) not searchable yet."
	childStillWorking = "Still working: wait again, or end your turn and the report arrives by itself."
	// childReviewWorking is childStillWorking for review sessions.
	childReviewWorking = "A review session reports only in this answer. Returned early (any): wait again. Still " +
		"working after a full wait: it hangs, go on as your plan check rule says."
)

const (
	// waitMax is how long wait_for_sessions waits; Flow takes no more.
	waitMax = 600 * time.Second
	// waitPause is the pause before wait_for_sessions asks again after its connection to flowd failed.
	waitPause = time.Second
	// waitUnreachable is how long flowd may stay unreachable in a row before wait_for_sessions gives up: a deploy of
	// Flow itself restarts flowd and is over well within it.
	waitUnreachable = 120 * time.Second
	// waitHeld is how long a connection must have held to count as flowd being back, not as one more failure of a
	// flowd that keeps falling over.
	waitHeld = 10 * time.Second
	// controlHold bounds a control call that does not wait.
	controlHold = 150 * time.Second
	// createHold bounds a create_session call: flowd holds it up to 300 s while Flow makes the session, plus the way.
	// An end_session call too: it waits for a create under way.
	createHold = 300*time.Second + waitSlack
	// waitSlack is added to a wait's remaining time to bound its control call: Flow answers at the timeout, plus the way.
	waitSlack = 60 * time.Second
	// dialTimeout bounds reaching flowd.sock.
	dialTimeout = 5 * time.Second
)

// errNotConnected marks a control call that never reached flowd.sock: nothing was asked. Any other failure leaves open
// whether the request arrived.
var errNotConnected = errors.New("flowd not reached")

// control sends one request to flowd and returns Flow's reply. hold bounds the whole call; ctx's end closes the
// connection at once (flowd then drops the request) and is the error. A failed dial is errNotConnected.
func (s *server) control(ctx context.Context, kind flowdproto.ControlKind, data any, hold time.Duration) (
	flowdproto.ControlReply, error) {
	raw, err := json.Marshal(data)
	if err != nil {
		return flowdproto.ControlReply{}, err
	}
	line, err := json.Marshal(flowdproto.SocketControl{Op: flowdproto.SocketOpControl, Token: s.token,
		Session: s.sessionID, Kind: kind, Data: raw})
	if err != nil {
		return flowdproto.ControlReply{}, err
	}
	dctx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(dctx, "unix", s.socket)
	if err != nil {
		return flowdproto.ControlReply{}, fmt.Errorf("%w: %w", errNotConnected, err)
	}
	defer func() { _ = conn.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	reply, err := exchangeControl(conn, line, hold)
	if ctx.Err() != nil {
		return flowdproto.ControlReply{}, ctx.Err()
	}
	return reply, err
}

// exchangeControl writes the request line on conn and reads the answer line, within hold.
func exchangeControl(conn net.Conn, line []byte, hold time.Duration) (flowdproto.ControlReply, error) {
	if err := conn.SetDeadline(time.Now().Add(hold)); err != nil {
		return flowdproto.ControlReply{}, err
	}
	if _, err := conn.Write(append(line, '\n')); err != nil {
		return flowdproto.ControlReply{}, err
	}
	answer, err := bufio.NewReader(io.LimitReader(conn, maxLine+1)).ReadBytes('\n')
	if err != nil && (!errors.Is(err, io.EOF) || len(answer) == 0) {
		return flowdproto.ControlReply{}, err
	}
	var reply flowdproto.ControlReply
	if err := json.Unmarshal(answer, &reply); err != nil {
		return flowdproto.ControlReply{}, err
	}
	return reply, nil
}

// relay sends a control request and turns a refusal or a failure into the tool's error text; ok is false then.
func (s *server) relay(ctx context.Context, kind flowdproto.ControlKind, data any, hold time.Duration) (
	reply flowdproto.ControlReply, text string, ok bool) {
	if s.token == "" || s.sessionID == "" {
		return reply, childNoSession, false
	}
	reply, err := s.control(ctx, kind, data, hold)
	if err != nil {
		return reply, childUnreachable, false
	}
	if text, refused := refusal(reply); refused {
		return reply, text, false
	}
	return reply, "", true
}

// refusal is Flow's refusal as the tool's error text, "code: detail"; refused is false for an answer.
func refusal(reply flowdproto.ControlReply) (text string, refused bool) {
	if reply.Error == "" {
		return "", false
	}
	var detail string
	if json.Unmarshal(reply.Data, &detail) == nil && detail != "" {
		return reply.Error + ": " + detail, true
	}
	return reply.Error, true
}

// waitRetry calls attempt until it gets a reply, a refusal included, and hands it what is left of budget each time.
// An attempt that failed is repeated after waitPause: flowd keeps its open requests in memory only, so its restart cuts
// every waiting call off. It gives up with the last error once flowd was unreachable for waitUnreachable in a row or
// budget is used up, and at once when ctx ends. connected tells whether the attempt reached flowd.
//
// Only wait_for_sessions repeats itself: it reads, so asking twice changes nothing. create_session, send_message and
// deploy would act twice when only the answer got lost.
func waitRetry(ctx context.Context, budget time.Duration, attempt func(ctx context.Context, remaining time.Duration) (
	reply flowdproto.ControlReply, connected bool, err error)) (flowdproto.ControlReply, error) {
	start := time.Now()
	var down time.Time // since when flowd is unreachable; zero: it was not yet
	for {
		asked := time.Now()
		reply, connected, err := attempt(ctx, budget-asked.Sub(start))
		if err == nil {
			return reply, nil
		}
		if ctx.Err() != nil {
			return flowdproto.ControlReply{}, ctx.Err()
		}
		now := time.Now()
		switch {
		case connected && now.Sub(asked) >= waitHeld:
			down = now
		case down.IsZero():
			down = asked
		}
		if now.Sub(down) >= waitUnreachable || now.Sub(start)+waitPause >= budget {
			return flowdproto.ControlReply{}, err
		}
		select {
		case <-time.After(waitPause):
		case <-ctx.Done():
			return flowdproto.ControlReply{}, ctx.Err()
		}
	}
}

// decodeArgs decodes the tool's arguments into v as preview does; false when they do not fit.
func decodeArgs(args json.RawMessage, v any) bool {
	if len(args) == 0 {
		return true
	}
	d := json.NewDecoder(strings.NewReader(string(args)))
	d.UseNumber()
	return d.Decode(v) == nil
}

// infoLine renders a session as one line:
// <session> "<title>" status=<status> ended mode=<mode> review=<role> repos=<a,b>; only an ended session has ended, one
// that does not review has no review, one without repositories no repos.
func infoLine(c flowdproto.ChildInfo) string {
	l := c.Session + " " + strconv.Quote(c.Title) + " status=" + string(c.Status)
	if c.Ended {
		l += " ended"
	}
	l += " mode=" + string(c.Mode)
	if c.ReviewRole != "" {
		l += " review=" + c.ReviewRole
	}
	if len(c.Repos) > 0 {
		l += " repos=" + strings.Join(c.Repos, ",")
	}
	return l
}

// infoBlock is infoLine followed by the session's last text, each line indented by two spaces.
func infoBlock(c flowdproto.ChildInfo) string {
	b := infoLine(c)
	if c.LastText == "" {
		return b
	}
	for _, l := range strings.Split(c.LastText, "\n") {
		b += "\n  " + l
	}
	return b
}

// peerLine is infoLine followed by the session's project, started_by and branch, when told.
func peerLine(c flowdproto.ChildInfo) string {
	l := infoLine(c)
	if c.Project != "" {
		l += " project=" + strconv.Quote(c.Project)
	}
	if c.StartedBy != "" {
		l += " started_by=" + c.StartedBy
	}
	if c.Branch != "" {
		l += " branch=" + c.Branch
	}
	return l
}

// oneLine is text on one line, each run of white space a space.
func oneLine(text string) string { return strings.Join(strings.Fields(text), " ") }

// listEntry is peerLine followed by a line on what the session works on, when told: its recap when no
// turn is open, else its task; the other one when that is missing.
func listEntry(c flowdproto.ChildInfo) string {
	about := cmp.Or(c.Task, c.Recap)
	switch c.Status {
	case event.SessionStatusIdle, event.SessionStatusDone, event.SessionStatusFailed:
		about = cmp.Or(c.Recap, c.Task)
	}
	if about == "" {
		return peerLine(c)
	}
	return peerLine(c) + "\n  " + oneLine(about)
}

// statusBlock is infoBlock with the session's project, its spec's build, task and recap, when told, before its last
// text.
func statusBlock(c flowdproto.ChildInfo) string {
	b := peerLine(c)
	if c.Build != nil {
		b += "\n  build: " + peerLine(*c.Build)
	}
	if c.Task != "" {
		b += "\n  task: " + c.Task
	}
	if c.Recap != "" {
		b += "\n  recap: " + oneLine(c.Recap)
	}
	return b + strings.TrimPrefix(infoBlock(c), infoLine(c))
}

// stillWorking reports whether a session has not yet reached a state wait_for_sessions returns for: done, failed,
// or waiting for the owner (approval, plan, question).
func stillWorking(status event.SessionStatus) bool {
	switch status {
	case event.SessionStatusIdle, event.SessionStatusWorking, event.SessionStatusQueued:
		return true
	}
	return false
}

func stringProp(desc string) map[string]any {
	p := map[string]any{"type": "string"}
	if desc != "" {
		p["description"] = desc
	}
	return p
}

// enumProp is a string property that takes one of values.
func enumProp[T ~string](desc string, values []T) map[string]any {
	p := stringProp(desc)
	p["enum"] = values
	return p
}

func (s *server) createSessionTool() tool {
	return tool{
		name:        "create_session",
		description: createSessionDescription,
		inputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"title":  stringProp(""),
				"prompt": stringProp("The first message; the session knows nothing else."),
				"repos": map[string]any{"type": "array", "items": map[string]any{"type": "string"},
					"description": "Repositories of this project; default yours."},
				"mode": enumProp("Permission mode, never above yours.", event.PermissionModeValues),
				"role": enumProp("`plan-reviewer`: checks a plan, no tools.", []string{flowdproto.ReviewRolePlan}),
				"kind": enumProp("`spec`/`build`: the owner's own session, no report; only if the owner asks in this turn.",
					[]string{"spec", "build"}),
			},
			"required": []string{"title", "prompt"},
		},
		call: func(ctx context.Context, args, _ json.RawMessage) (string, bool) {
			var a struct {
				Title  *string  `json:"title"`
				Prompt *string  `json:"prompt"`
				Repos  []string `json:"repos"`
				Mode   string   `json:"mode"`
				Role   string   `json:"role"`
				Kind   string   `json:"kind"`
			}
			if !decodeArgs(args, &a) || a.Title == nil || *a.Title == "" || a.Prompt == nil || *a.Prompt == "" {
				return childCreateArgs, true
			}
			reply, text, ok := s.relay(ctx, flowdproto.ControlChildCreate, flowdproto.ChildCreate{Title: *a.Title,
				Prompt: *a.Prompt, Repos: a.Repos, Mode: event.PermissionMode(a.Mode), Role: a.Role, Kind: a.Kind},
				createHold)
			if !ok {
				return text, true
			}
			var info flowdproto.ChildInfo
			if json.Unmarshal(reply.Data, &info) != nil {
				return childBadReply, true
			}
			if a.Kind != "" {
				return infoLine(info) + "\n" + childHandoffCreated, false
			}
			if a.Role != "" {
				if len(info.Reviews) == 0 {
					return infoLine(info) + "\n" + childReviewCreated, false
				}
				b := infoLine(info)
				for _, r := range info.Reviews {
					b += "\n" + infoLine(r)
				}
				return b + "\n" + childReviewsCreated, false
			}
			return infoLine(info) + "\n" + childCreated, false
		},
	}
}

func (s *server) sendMessageTool() tool {
	return tool{
		name: "send_message",
		description: "Sends a message to a session. One you did not start: only in a turn the owner started; its " +
			"answer arrives as a message.",
		inputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"session": stringProp(""),
				"text":    stringProp(""),
			},
			"required": []string{"session", "text"},
		},
		call: func(ctx context.Context, args, _ json.RawMessage) (string, bool) {
			var a struct {
				Session *string `json:"session"`
				Text    *string `json:"text"`
			}
			if !decodeArgs(args, &a) || a.Session == nil || *a.Session == "" || a.Text == nil || *a.Text == "" {
				return childSendArgs, true
			}
			reply, text, ok := s.relay(ctx, flowdproto.ControlChildSend,
				flowdproto.ChildSend{Session: *a.Session, Text: *a.Text}, controlHold)
			if !ok {
				return text, true
			}
			var sent flowdproto.ChildSent
			if len(reply.Data) > 0 && json.Unmarshal(reply.Data, &sent) != nil {
				return childBadReply, true
			}
			switch {
			case sent.Peer && sent.WaitsForOwner:
				return childSentPeer + childPeerWaits, false
			case sent.Peer:
				return childSentPeer, false
			}
			return childSent, false
		},
	}
}

func (s *server) getStatusTool() tool {
	return tool{
		name:        "get_status",
		description: "Returns status, current task and last text of any session, without waking it.",
		inputSchema: map[string]any{
			"type":       "object",
			"properties": map[string]any{"session": stringProp("")},
			"required":   []string{"session"},
		},
		annotations: map[string]any{"readOnlyHint": true},
		call: func(ctx context.Context, args, _ json.RawMessage) (string, bool) {
			var a struct {
				Session *string `json:"session"`
			}
			if !decodeArgs(args, &a) || a.Session == nil || *a.Session == "" {
				return childStatusArgs, true
			}
			reply, text, ok := s.relay(ctx, flowdproto.ControlChildStatus, flowdproto.ChildRef{Session: *a.Session},
				controlHold)
			if !ok {
				return text, true
			}
			var info flowdproto.ChildInfo
			if json.Unmarshal(reply.Data, &info) != nil {
				return childBadReply, true
			}
			return statusBlock(info), false
		},
	}
}

// archivedLine renders a hit of the archive search as one line:
// <archive date> "<title>" branch=<branch> <session> (thread, if kept: .history/*-<session>.md): <recap>
func archivedLine(h flowdproto.ArchivedHit) string {
	l := h.ArchivedAt.UTC().Format(time.DateOnly) + " " + strconv.Quote(h.Title)
	if h.Branch != "" {
		l += " branch=" + h.Branch
	}
	l += " " + h.Session
	if h.InHistory {
		l += " (thread, if kept: .history/*-" + h.Session + ".md)"
	} else {
		l += " (" + childNotInHistory + ")"
	}
	if h.Recap != "" {
		l += ": " + oneLine(h.Recap)
	}
	return l
}

// archivedText is the answer to scope "archived".
func archivedText(list flowdproto.ArchivedList) string {
	if list.Off {
		return childSearchOff
	}
	var lines []string
	for _, h := range list.Hits {
		lines = append(lines, archivedLine(h))
	}
	if len(lines) == 0 {
		lines = append(lines, childNoneArchived)
	}
	if list.Pending > 0 {
		lines = append(lines, strconv.Itoa(list.Pending)+childPending)
	}
	return strings.Join(lines, "\n")
}

func (s *server) listSessionsTool() tool {
	return tool{
		name: "list_sessions",
		description: "Lists sessions with status and what each works on. Default: the ones you started; " +
			"`scope:\"all\"`: every other open session of every project. `query` filters by text. " +
			"`scope:\"archived\"`: this project's archived ones by meaning of a required `query`.",
		inputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"scope": map[string]any{"type": "string", "enum": []string{"started", "all", "archived"}},
				"query": stringProp(""),
			},
		},
		annotations: map[string]any{"readOnlyHint": true},
		call: func(ctx context.Context, args, _ json.RawMessage) (string, bool) {
			var a struct {
				Scope *string `json:"scope"`
				Query *string `json:"query"`
			}
			if !decodeArgs(args, &a) || a.Scope != nil && *a.Scope != "started" && *a.Scope != "all" &&
				*a.Scope != "archived" {
				return childListArgs, true
			}
			var in flowdproto.ChildList
			if a.Scope != nil {
				in.Scope = *a.Scope
			}
			if a.Query != nil {
				in.Query = *a.Query
			}
			reply, text, ok := s.relay(ctx, flowdproto.ControlChildList, in, controlHold)
			if !ok {
				return text, true
			}
			if in.Scope == "archived" {
				var list flowdproto.ArchivedList
				if json.Unmarshal(reply.Data, &list) != nil {
					return childBadReply, true
				}
				return archivedText(list), false
			}
			var infos []flowdproto.ChildInfo
			if len(reply.Data) > 0 && json.Unmarshal(reply.Data, &infos) != nil {
				return childBadReply, true
			}
			if len(infos) == 0 {
				switch {
				case in.Query != "":
					return childNoMatch, false
				case in.Scope == "all":
					return childNoneAll, false
				}
				return childNone, false
			}
			lines := make([]string, 0, len(infos))
			for _, c := range infos {
				lines = append(lines, listEntry(c))
			}
			if in.Scope == "all" && len(infos) == flowdproto.ListAllMax {
				lines = append(lines, strconv.Itoa(flowdproto.ListAllMax)+
					" shown, the most recently active; more may exist: narrow with `query`.")
			}
			return strings.Join(lines, "\n"), false
		},
	}
}

func (s *server) waitForSessionsTool() tool {
	return tool{
		name: "wait_for_sessions",
		description: "Blocks until sessions you started are done, failed or need the owner, at most 600 s. Only for " +
			"a result needed within this turn.",
		inputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"sessions": map[string]any{"type": "array", "items": map[string]any{"type": "string"},
					"minItems": 1},
				"any": map[string]any{"type": "boolean",
					"description": "Return when one is ready; default all."},
			},
			"required": []string{"sessions"},
		},
		call: func(ctx context.Context, args, _ json.RawMessage) (string, bool) {
			var a struct {
				Sessions []string `json:"sessions"`
				Any      bool     `json:"any"`
			}
			if !decodeArgs(args, &a) || len(a.Sessions) == 0 || slices.Contains(a.Sessions, "") {
				return childWaitArgs, true
			}
			if s.token == "" || s.sessionID == "" {
				return childNoSession, true
			}
			// The same on every attempt: Flow ends the wait of the one before, which may not know its caller is gone.
			var id [16]byte
			_, _ = rand.Read(id[:]) // never fails
			wait := hex.EncodeToString(id[:])
			reply, err := waitRetry(ctx, waitMax, func(ctx context.Context, remaining time.Duration) (
				flowdproto.ControlReply, bool, error) {
				// Rounded up: 0 seconds would not be a wait.
				seconds := int((remaining + time.Second - 1) / time.Second)
				reply, err := s.control(ctx, flowdproto.ControlChildWait, flowdproto.ChildWait{Sessions: a.Sessions,
					Any: a.Any, TimeoutSeconds: seconds, Wait: wait}, remaining+waitSlack)
				return reply, !errors.Is(err, errNotConnected), err
			})
			if err != nil {
				return childUnreachable, true
			}
			if text, refused := refusal(reply); refused {
				return text, true
			}
			var infos []flowdproto.ChildInfo
			if len(reply.Data) > 0 && json.Unmarshal(reply.Data, &infos) != nil {
				return childBadReply, true
			}
			lines := make([]string, 0, len(infos)+2)
			working, reviewing := false, false
			for _, c := range infos {
				lines = append(lines, infoBlock(c))
				if stillWorking(c.Status) && !c.Ended {
					working = working || c.ReviewRole == ""
					reviewing = reviewing || c.ReviewRole != ""
				}
			}
			if working {
				lines = append(lines, childStillWorking)
			}
			if reviewing {
				lines = append(lines, childReviewWorking)
			}
			return strings.Join(lines, "\n"), false
		},
	}
}

func (s *server) endSessionTool() tool {
	return tool{
		name: "end_session",
		description: "End a session you started, working or not: it is stopped and put away for good. " +
			"Read its result first.",
		inputSchema: map[string]any{
			"type":       "object",
			"properties": map[string]any{"session": stringProp("Its id.")},
			"required":   []string{"session"},
		},
		annotations: map[string]any{"destructiveHint": true},
		call: func(ctx context.Context, args, _ json.RawMessage) (string, bool) {
			var a struct {
				Session *string `json:"session"`
			}
			if !decodeArgs(args, &a) || a.Session == nil || *a.Session == "" {
				return childStatusArgs, true
			}
			reply, text, ok := s.relay(ctx, flowdproto.ControlChildEnd, flowdproto.ChildRef{Session: *a.Session},
				createHold)
			if !ok {
				return text, true
			}
			var info flowdproto.ChildInfo
			if json.Unmarshal(reply.Data, &info) != nil {
				return childBadReply, true
			}
			return childEnded + "\n" + infoBlock(info), false
		},
	}
}
