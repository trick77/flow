// Package timeline serves the browser's event streams (SSE by seq, with catch-up and live snapshot), messages,
// commands and replies: httpapi.Timeline. It relays to flowd through flowdproto.API and turns browser requests into
// commands with ids the browser chose. Owner: timeline API area (docs/ownership.md).
package timeline

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/trick77/ship/kit/sse"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdclient"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/httpapi"
	"github.com/trick77/flow/internal/layout"
	"github.com/trick77/flow/internal/redact"
	sbx "github.com/trick77/flow/internal/sandboxes"
	"github.com/trick77/flow/internal/sessions"
	"github.com/trick77/flow/internal/ssewire"
	"github.com/trick77/flow/internal/store"
)

// API implements httpapi.Timeline: the session stream and log, the app stream, messages and the queue, interrupt
// and the replies to permission, question and plan requests.
type API struct {
	httpapi.NotImplemented
	Sessions *sessions.Service
	Hub      *sse.Hub[apitypes.AppEvent]
	// Retry is the wait before re-dialling flowd after a stream broke, and the first wait for a sandbox that does not
	// run, doubling up to MaxRetry; Heartbeat the keepalive interval.
	Retry, MaxRetry, Heartbeat time.Duration
}

func (a *API) retry() time.Duration {
	if a.Retry > 0 {
		return a.Retry
	}
	return time.Second
}

func (a *API) maxRetry() time.Duration {
	if a.MaxRetry > 0 {
		return a.MaxRetry
	}
	return 30 * time.Second
}

func (a *API) heartbeat() time.Duration {
	if a.Heartbeat > 0 {
		return a.Heartbeat
	}
	return 15 * time.Second
}

// position is where a stream starts: the larger of ?after and Last-Event-ID, 0 without either. An EventSource that
// reconnects by itself keeps the URL it opened with, so its ?after lags behind the Last-Event-ID it sends.
func position(r *http.Request) (int64, bool) {
	var pos int64
	for _, v := range []string{r.URL.Query().Get("after"), r.Header.Get("Last-Event-ID")} {
		if v == "" {
			continue
		}
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			return 0, false
		}
		pos = max(pos, n)
	}
	return pos, true
}

// StreamSessionEvents implements httpapi.Timeline: the durable events after the position, then live, as SSE
// events named "flow" with the seq as id. When the stream from flowd breaks (flowd restart, sandbox restart) it is
// dialled again from the last seq sent, so the browser sees neither a gap nor a repeat. flowd's stream.caught_up
// passes through like any ephemeral event, again after every redial. A log flowd does not know ends the stream once
// the session is archived or gone (logGone); a live session's is dialled again.
func (a *API) StreamSessionEvents(w http.ResponseWriter, r *http.Request) {
	se, ok := a.Sessions.FromRequest(w, r)
	if !ok {
		return
	}
	last, ok := position(r)
	if !ok {
		httpapi.WriteError(w, apitypes.Invalid("after"))
		return
	}
	sw, err := ssewire.Open(w)
	if err != nil {
		return
	}
	defer sw.Close()
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	go func() {
		t := time.NewTicker(a.heartbeat())
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if sw.Comment() != nil {
					cancel()
					return
				}
			}
		}
	}()
	// A sandbox that does not run (stopped, failed, none: the browser shows its state from the app stream and offers
	// the start) is asked again ever more rarely, each time a lock and a look at the instance; a change of the
	// sandbox (a start) asks at once.
	changes, unsubscribe := sessions.SandboxChanges(a.Hub)
	defer unsubscribe()
	wait := a.retry()
	for ctx.Err() == nil {
		sessions.DrainChanges(changes) // only changes after this look count
		api, err := a.Sessions.Sandboxes.Warm(ctx)
		if err != nil {
			sessions.WaitForSandbox(ctx, changes, wait)
			if sessions.NotRunning(err) {
				wait = min(wait*2, a.maxRetry())
			} // any other failure (a busy store) is asked again at the plain retry
			continue
		}
		wait = a.retry()
		for e, err := range api.Events(ctx, se.ID, last) {
			if err != nil {
				if errors.Is(err, flowdproto.ErrNotFound) && a.logGone(ctx, se.ID) {
					return
				}
				a.Sessions.Log.Debug("session stream broke", "session", se.ID, "after", last, "err", err)
				break
			}
			if e.Seq > 0 && e.Seq <= last {
				continue
			}
			if send(sw, e) != nil {
				return
			}
			if e.Seq > 0 {
				last = e.Seq
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(a.retry()):
		}
	}
}

// logGone: flowd knows no log of the session and its row, read now, is archived or gone, so none will come back (an
// archived session's log is dropped once its final recap is done). A live session's missing log is a stream to
// dial again, as is a row that cannot be read now.
func (a *API) logGone(ctx context.Context, id string) bool {
	se, err := a.Sessions.Store.Get(ctx, id)
	if errors.Is(err, sessions.ErrNotFound) {
		return true
	}
	return err == nil && se.ArchivedAt != nil
}

// Log page bounds: events per page (default and most), and the encoded bytes one page carries at most (events are
// up to event.MaxLine each). A page cut by bytes is shorter; the reader pages on from its edge.
const (
	logDefaultLimit = 500
	logMaxLimit     = 1000
	logMaxBytes     = 8 << 20
	logReadWait     = 30 * time.Second
)

// ReadSessionLog implements httpapi.Timeline: a page of durable events from the log, forwards after ?after (default
// 0) or backwards before ?before, at most ?limit (default 500, at most 1000) and about 8 MiB. Seqs are gapless, so a
// page is one forward read from flowd's stream between two known seqs. The log lives in the sandbox: one that is not
// running is never started for it and answers sandbox_unavailable (the timeline offers the start).
func (a *API) ReadSessionLog(w http.ResponseWriter, r *http.Request) {
	se, ok := a.Sessions.FromRequest(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	param := func(name string) (int64, bool, bool) {
		v := q.Get(name)
		if v == "" {
			return 0, false, true
		}
		n, err := strconv.ParseInt(v, 10, 64)
		return n, true, err == nil && n >= 0
	}
	after, hasAfter, ok1 := param("after")
	before, hasBefore, ok2 := param("before")
	limit, hasLimit, ok3 := param("limit")
	switch {
	case !ok1 || hasAfter && hasBefore:
		httpapi.WriteError(w, apitypes.Invalid("after"))
		return
	case !ok2:
		httpapi.WriteError(w, apitypes.Invalid("before"))
		return
	case !ok3 || hasLimit && (limit < 1 || limit > logMaxLimit):
		httpapi.WriteError(w, apitypes.Invalid("limit"))
		return
	}
	if !hasLimit {
		limit = logDefaultLimit
	}
	ctx, cancel := context.WithTimeout(r.Context(), logReadWait)
	defer cancel()
	api, err := a.Sessions.Sandboxes.Warm(ctx)
	if err != nil {
		// Whatever keeps the sandbox from answering (its own failure codes too) is sandbox_unavailable: the timeline
		// offers the start only for that.
		httpapi.WriteError(w, apitypes.Fail(apitypes.ErrorCodeSandboxUnavailable, err.Error()))
		return
	}
	st, err := api.Session(ctx, se.ID)
	if err != nil {
		if errors.Is(err, flowdproto.ErrNotFound) {
			err = apitypes.Fail(apitypes.ErrorCodeNotFound, "")
		}
		httpapi.WriteError(w, apitypes.OrSandboxUnavailable(err))
		return
	}
	// Past the end there is nothing to read; clamped, after+limit cannot overflow into a negative page.
	after = min(after, st.LastSeq)
	lo, hi := after+1, min(st.LastSeq, after+limit)
	if hasBefore {
		hi = min(before-1, st.LastSeq)
		lo = max(1, hi-limit+1)
	}
	page := apitypes.EventPage{Events: []json.RawMessage{}, LastSeq: st.LastSeq}
	// A stream that breaks (flowd restarting) is dialled again from the next seq, a few times.
	next, size, full := lo, 0, false
	var streamErr error
	for attempt := 0; next <= hi && !full && attempt < 3; attempt++ {
		for e, err := range api.Events(ctx, se.ID, next-1) {
			if err != nil {
				streamErr = err
				break
			}
			if e.Seq < next {
				continue // ephemeral (no seq), or before the page
			}
			b, err := json.Marshal(e)
			if err != nil {
				httpapi.WriteError(w, err)
				return
			}
			page.Events = append(page.Events, b)
			size += len(b)
			next = e.Seq + 1
			for hasBefore && size > logMaxBytes && len(page.Events) > 1 {
				size -= len(page.Events[0]) // backwards: the newest stay, the reader pages on before the first
				page.Events = page.Events[1:]
			}
			if full = !hasBefore && size > logMaxBytes; full || next > hi {
				break
			}
		}
	}
	if next <= hi && !full {
		detail := "log stream ended early"
		if streamErr != nil {
			detail = streamErr.Error()
		}
		httpapi.WriteError(w, apitypes.Fail(apitypes.ErrorCodeSandboxUnavailable, detail))
		return
	}
	if httpapi.ViaToken(r.Context()) {
		b, err := redactedJSON(page)
		if err != nil {
			httpapi.WriteError(w, err)
			return
		}
		httpapi.WriteJSON(w, http.StatusOK, b)
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, page)
}

// redactedJSON is v as JSON with every secret redact finds masked, for a token reader (not the owner: tool output
// and messages may hold secrets). Each decoded string is redacted on its own, not the JSON text as a whole: the URL
// userinfo pattern runs up to the next @ and would swallow a closing quote, merging two strings into one, still valid
// JSON but with keys gone. Numbers stay as written (UseNumber).
func redactedJSON(v any) (json.RawMessage, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var tree any
	if err := dec.Decode(&tree); err != nil {
		return nil, err
	}
	return json.Marshal(redactStrings(tree))
}

// redactStrings is v, a decoded JSON value, with every string (keys too) redacted.
func redactStrings(v any) any {
	switch t := v.(type) {
	case string:
		return redact.String(t)
	case []any:
		for i := range t {
			t[i] = redactStrings(t[i])
		}
		return t
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, e := range t {
			out[redact.String(k)] = redactStrings(e)
		}
		return out
	}
	return v
}

func send(sw *ssewire.Writer, e event.Event) error {
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	f := ssewire.Frame{Event: "flow", Data: string(b)}
	if e.Seq > 0 {
		f.ID = strconv.FormatInt(e.Seq, 10)
	}
	return sw.Send(f)
}

// StreamAppEvents implements httpapi.Timeline: AppEvents as SSE events named "app"; no replay.
func (a *API) StreamAppEvents(w http.ResponseWriter, r *http.Request) {
	ch, unsubscribe, ok := a.Hub.Subscribe("")
	if !ok {
		httpapi.WriteError(w, apitypes.Fail(apitypes.ErrorCodeInternal, "app stream closed"))
		return
	}
	defer unsubscribe()
	sw, err := ssewire.Open(w)
	if err != nil {
		return
	}
	defer sw.Close()
	t := time.NewTicker(a.heartbeat())
	defer t.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-t.C:
			if sw.Comment() != nil {
				return
			}
		case e, ok := <-ch:
			if !ok {
				return
			}
			b, _ := json.Marshal(e)
			if sw.Send(ssewire.Frame{Event: "app", Data: string(b)}) != nil {
				return
			}
		}
	}
}

// takesOwnerText reports whether the session takes the owner's text; if not, it has answered why: archived, or started
// by another session.
func takesOwnerText(w http.ResponseWriter, se sessions.Session) bool {
	switch {
	case se.ArchivedAt != nil:
		httpapi.WriteError(w, apitypes.Fail(apitypes.ErrorCodeSessionArchived, ""))
	case se.ParentID != nil:
		httpapi.WriteError(w, sessions.RefuseOwnerText())
	default:
		return true
	}
	return false
}

// SendMessage implements httpapi.Timeline: the browser's clientId is the message id and the command id, so a retry
// is acknowledged as a duplicate. A session another one started takes none (RefuseOwnerText).
func (a *API) SendMessage(w http.ResponseWriter, r *http.Request) {
	se, ok := a.Sessions.FromRequest(w, r)
	if !ok {
		return
	}
	var in apitypes.MessageCreate
	if err := httpapi.Decode(r, &in); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	if field, ok := sessions.ValidMessage(in.ClientID, in.Text); !ok {
		httpapi.WriteError(w, apitypes.Invalid(field))
		return
	}
	if !sessions.ValidAttachments(in.Attachments) || in.Shell && len(in.Attachments) > 0 {
		httpapi.WriteError(w, apitypes.Invalid("attachments"))
		return
	}
	if !takesOwnerText(w, se) {
		return
	}
	g, ok := messageGo(w, in, se)
	if !ok {
		return
	}
	if in.Shell {
		// Bash mode: the host runs it outside any turn, never queues it; interrupt means nothing here.
		if _, err := a.Sessions.Command(r.Context(), se.ID, in.ClientID, event.CmdShellRun,
			event.ShellRun{RunID: in.ClientID, Command: in.Text}); err != nil {
			httpapi.WriteError(w, err)
			return
		}
		httpapi.WriteJSON(w, http.StatusAccepted, apitypes.MessageAccepted{MessageID: in.ClientID, Queued: false})
		return
	}
	whenBusy, ok := messageWhenBusy(in)
	if !ok {
		httpapi.WriteError(w, apitypes.Invalid("whenBusy"))
		return
	}
	// Not every agent takes a message into a running turn, and none takes attachments there.
	if whenBusy == event.WhenBusySteer && (!a.Sessions.Steers(se.Provider) || len(in.Attachments) > 0) {
		whenBusy = event.WhenBusyQueue
	}
	// flowd commits the uploaded attachments the command names before the host sees it, and refuses one never
	// uploaded (invalid_request).
	res, err := a.Sessions.Command(r.Context(), se.ID, in.ClientID, event.CmdMessageSend, event.MessageSend{
		MessageID: in.ClientID, Text: in.Text, Origin: event.MessageOriginUser, WhenBusy: whenBusy,
		Attachments: eventAttachments(in.Attachments), Go: g})
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	// The host says what it did with the message: the mirrored status read before sending can be stale.
	httpapi.WriteJSON(w, http.StatusAccepted, apitypes.MessageAccepted{MessageID: in.ClientID, Queued: res.Queued,
		Steered: res.Steered})
}

// messageGo is the owner's go a message carries, as the host takes it (at is the course's to stamp); ok false: it
// answered why not. Every session the owner writes to keeps a course with a merge (an orchestrator's, or ship's for
// a standard one) but a spec session, whose course ends at the plan check. Whether through deploy is taken only the
// host knows (the deploy tool offered): it refuses it there.
func messageGo(w http.ResponseWriter, in apitypes.MessageCreate, se sessions.Session) (*event.CourseGo, bool) {
	g := in.Go
	switch {
	case g == nil:
		return nil, true
	case in.Shell || !slices.Contains(apitypes.CourseGoThroughValues, g.Through) ||
		g.Head != "" && !commitID.MatchString(g.Head):
		httpapi.WriteError(w, apitypes.Invalid("go"))
		return nil, false
	case se.Kind == string(apitypes.SessionKindSpec):
		httpapi.WriteError(w, apitypes.Fail(apitypes.ErrorCodeConflict, "no merge in its course"))
		return nil, false
	}
	return &event.CourseGo{Through: event.CourseGoThrough(g.Through), Repo: g.Repo, Head: g.Head}, true
}

// messageWhenBusy is what a message asks for while a turn runs: interrupt is whenBusy interrupt, neither is queue. ok
// false: an unknown value, or the two contradict each other.
func messageWhenBusy(in apitypes.MessageCreate) (b event.WhenBusy, ok bool) {
	switch {
	case in.Interrupt:
		return event.WhenBusyInterrupt, in.WhenBusy == "" || in.WhenBusy == apitypes.WhenBusyInterrupt
	case in.WhenBusy == "":
		return event.WhenBusyQueue, true
	}
	return event.WhenBusy(in.WhenBusy), slices.Contains(apitypes.WhenBusyValues, in.WhenBusy)
}

// InterruptTurn implements httpapi.Timeline. Nothing runs in a stopped sandbox: there the interrupt is a no-op,
// never a start of it. The body is optional: without one it is a plain stop of the running turn, as it was before
// the background intent existed.
func (a *API) InterruptTurn(w http.ResponseWriter, r *http.Request) {
	se, ok := a.Sessions.FromRequest(w, r)
	if !ok {
		return
	}
	var in apitypes.InterruptRequest
	if err := httpapi.DecodeOptional(r, &in); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	// A run id only narrows a shells stop; on any other stop it would be ignored silently.
	if in.RunID != "" && !in.Shells {
		httpapi.WriteError(w, apitypes.Invalid("runId"))
		return
	}
	// A task id names one task to stop; with background or shells the stop would mean two things at once.
	if in.TaskID != "" && (in.Background || in.Shells) {
		httpapi.WriteError(w, apitypes.Invalid("taskId"))
		return
	}
	if _, _, err := a.Sessions.CommandIfRunning(r.Context(), se.ID, "interrupt-"+store.NewID(), event.CmdTurnInterrupt,
		event.TurnInterrupt{Background: in.Background, Shells: in.Shells, RunID: in.RunID,
			TaskID: in.TaskID}); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// taskIDRE is a task id of any provider: Claude Code's (b30guf4k9) and OpenCode's job ids
// (sh_227808057001vvZRbY73Y6uroT).
var taskIDRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// ReadTaskOutput implements httpapi.Timeline: a page of a background task's output (flowdproto.TaskOutputPage at
// most), from ?offset= or the output's end. Reading needs no host and never starts a stopped sandbox: there the
// answer is sandbox_unavailable. A flowd or host that cannot read task output answers not_implemented.
func (a *API) ReadTaskOutput(w http.ResponseWriter, r *http.Request) {
	se, ok := a.Sessions.FromRequest(w, r)
	if !ok {
		return
	}
	task := r.PathValue("taskId")
	if !taskIDRE.MatchString(task) {
		httpapi.WriteError(w, apitypes.Invalid("taskId"))
		return
	}
	offset := int64(-1)
	if v := r.URL.Query().Get("offset"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			httpapi.WriteError(w, apitypes.Invalid("offset"))
			return
		}
		offset = n
	}
	api, err := a.Sessions.Sandboxes.Warm(r.Context())
	if err != nil {
		httpapi.WriteError(w, apitypes.Fail(apitypes.ErrorCodeSandboxUnavailable, err.Error()))
		return
	}
	out, err := api.TaskOutput(r.Context(), se.ID, task, offset)
	switch {
	case errors.Is(err, flowdclient.ErrUnsupported) || errors.Is(err, flowdproto.ErrNotImplemented):
		err = apitypes.Fail(apitypes.ErrorCodeNotImplemented, "the sandbox cannot read task output")
	case errors.Is(err, flowdproto.ErrNotFound):
		err = apitypes.Fail(apitypes.ErrorCodeNotFound, "no output of this task")
	case errors.Is(err, flowdproto.ErrInvalid):
		err = apitypes.Invalid("taskId")
	}
	if err != nil {
		httpapi.WriteError(w, apitypes.OrSandboxUnavailable(err))
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, apitypes.TaskOutput{Data: base64.StdEncoding.EncodeToString(out.Data),
		Offset: out.Offset, Size: out.Size, Truncated: out.Truncated})
}

// ReplyPermission implements httpapi.Timeline: one reply per request (the command id is the request's), so a second
// click or a retry changes nothing. In a stopped sandbox no request is pending (request_not_pending): the sandbox
// is not started for it. A secret request takes only a deny here: the host refuses an allow without the value
// (ProvideSecret), which answers request_not_pending.
func (a *API) ReplyPermission(w http.ResponseWriter, r *http.Request) {
	se, ok := a.Sessions.FromRequest(w, r)
	if !ok {
		return
	}
	var in apitypes.PermissionAnswer
	if err := httpapi.Decode(r, &in); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	switch in.Decision {
	case apitypes.ReplyDecisionAllowOnce, apitypes.ReplyDecisionAllowAlways, apitypes.ReplyDecisionDeny:
	default:
		httpapi.WriteError(w, apitypes.Invalid("decision"))
		return
	}
	req := r.PathValue("requestId")
	a.reply(w, r, se, req, event.CmdPermissionReply, event.PermissionReply{RequestID: req,
		Decision: event.ReplyDecision(in.Decision), Message: in.Message})
}

// reply sends one owner reply to a permission or question request: one per request (the command id is the
// request's), so a second click or a retry changes nothing; in a stopped sandbox no such request is pending
// (request_not_pending), and the sandbox is not started for it. A plan's reply goes its own way (ReplyPlan).
func (a *API) reply(w http.ResponseWriter, r *http.Request, se sessions.Session, req string, kind event.CommandKind, payload any) {
	_, ran, err := a.Sessions.CommandIfRunning(r.Context(), se.ID, "reply-"+req, kind, payload)
	replied(w, ran, err)
}

// replied answers a reply: ran false is one that reached no host (a stopped sandbox, not started for it).
func replied(w http.ResponseWriter, ran bool, err error) {
	if err == nil && !ran {
		err = apitypes.Fail(apitypes.ErrorCodeRequestNotPending, "")
	}
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

const (
	// maxSecretBody bounds a secret's request body: a value of MaxSecret bytes JSON-escaped at worst (\u00XX, six
	// bytes per byte) and the object around it. It bounds the body before the trim: a body padded past it is refused
	// although its trimmed value would fit.
	maxSecretBody = 6*flowdproto.MaxSecret + 1024
	// secretWait bounds a hand-over: staging the value, the reply, and dropping the value again when it was refused.
	secretWait = 30 * time.Second
)

// secretEdge is what is trimmed off both ends of a secret: Unicode White_Space (unicode.IsSpace, U+0085 included)
// and U+FEFF, a byte order mark pasted from a file. It mirrors instructionEdge in internal/profile/api.go; the
// secret card tests the same set for "only white space" (ui/src/timeline/SecretCard.tsx).
func secretEdge(r rune) bool { return unicode.IsSpace(r) || r == 0xFEFF }

// normaliseSecret is a secret as staged: secretEdge trimmed off both ends, everything between as typed (a \r\n
// inside included). A value still holding a line break after that ends in exactly one \n: a pasted token often
// carries its line's newline or a space, which `$(cat file)` would hide and a file argument would not, while
// OpenSSH (measured on 10.5) refuses a private key file without its final newline ("invalid format").
func normaliseSecret(s string) string {
	s = strings.TrimFunc(s, secretEdge)
	if strings.Contains(s, "\n") {
		s += "\n"
	}
	return s
}

// ProvideSecret implements httpapi.Timeline: the owner's value for an open request_secret, as normaliseSecret makes
// it. flowd stages it in the session's sandbox under the request's layout.SecretKey, then the reply goes to the
// host as allow_once with provided; the host checks that the request is an open secret request and only then moves the value to the
// secret's name. The reply has its own command id ("secret-" + request id): a deny from another tab under the
// browser's "reply-" id must not make it a silent duplicate, while a double submit is one reply. A value the host
// did not take is dropped again. The value goes into no log line, error or event. Like a permission or question
// reply, it never starts a stopped sandbox.
func (a *API) ProvideSecret(w http.ResponseWriter, r *http.Request) {
	se, ok := a.Sessions.FromRequest(w, r)
	if !ok {
		return
	}
	var in apitypes.SecretValue
	if err := decodeSecret(r, &in); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	in.Value = normaliseSecret(in.Value)
	if in.Value == "" || len(in.Value) > flowdproto.MaxSecret {
		httpapi.WriteError(w, apitypes.Invalid("value"))
		return
	}
	if se.ArchivedAt != nil {
		httpapi.WriteError(w, apitypes.Fail(apitypes.ErrorCodeSessionArchived, ""))
		return
	}
	req := r.PathValue("requestId")
	// A browser that goes away must not leave the hand-over half done: a value staged with no reply sent, or a
	// refused one not dropped.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), secretWait)
	defer cancel()
	api, err := a.Sessions.Sandboxes.Warm(ctx)
	if errors.Is(err, sbx.ErrNotWarm) || errors.Is(err, sbx.ErrNotFound) {
		httpapi.WriteError(w, apitypes.Fail(apitypes.ErrorCodeRequestNotPending, ""))
		return
	}
	if err != nil {
		httpapi.WriteError(w, apitypes.Fail(apitypes.ErrorCodeSandboxUnavailable, err.Error()))
		return
	}
	key := layout.SecretKey(req)
	if err := api.PutSecret(ctx, se.ID, key, []byte(in.Value)); err != nil {
		switch {
		case errors.Is(err, flowdproto.ErrNotFound):
			err = apitypes.Fail(apitypes.ErrorCodeRequestNotPending, "")
		case errors.Is(err, flowdproto.ErrInvalid):
			err = apitypes.Fail(apitypes.ErrorCodeInvalidRequest, err.Error())
		}
		httpapi.WriteError(w, apitypes.OrSandboxUnavailable(err))
		return
	}
	res, ran, err := a.Sessions.CommandIfRunning(ctx, se.ID, "secret-"+req, event.CmdPermissionReply,
		event.PermissionReply{RequestID: req, Decision: event.ReplyDecisionAllowOnce, Provided: true})
	if err == nil && !ran {
		err = apitypes.Fail(apitypes.ErrorCodeRequestNotPending, "")
	}
	if err != nil || res.Duplicate {
		// Not taken (the request is not an open secret request, or the reply failed), or this hand-over was applied
		// before and the value just staged is a second one nobody reads: it goes. The host removes a staged value
		// itself when its request ends; this is the drop for the cases it never sees.
		if derr := api.DropSecret(ctx, se.ID, key); derr != nil {
			a.Sessions.Log.Warn("dropping a staged secret", "session", se.ID, "request", req, "err", derr)
		}
	}
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// decodeSecret is httpapi.Decode for a secret's body: bounded by maxSecretBody, and its errors name no part of the
// body (a decoder's message may quote what it choked on).
func decodeSecret(r *http.Request, v *apitypes.SecretValue) error {
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		return apitypes.Invalid("Content-Type")
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, maxSecretBody+1))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil || dec.More() {
		return apitypes.Invalid("value")
	}
	return nil
}

// ReplyQuestion implements httpapi.Timeline: chosen option ids and/or free text per question, or one text typed in
// the composer; the sidecar turns them into AskUserQuestion's answers (keyed by question text). A decline is the one
// reply that answers nothing: it carries no answers and no text and is logged as declined, not answered. Any other
// reply that answers nothing is refused: the agent would hear "no answer" while the log says answered.
func (a *API) ReplyQuestion(w http.ResponseWriter, r *http.Request) {
	se, ok := a.Sessions.FromRequest(w, r)
	if !ok {
		return
	}
	var in apitypes.QuestionAnswer
	if err := httpapi.Decode(r, &in); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	if in.Declined {
		if len(in.Answers) > 0 || in.Text != "" {
			httpapi.WriteError(w, apitypes.Invalid("declined"))
			return
		}
		req := r.PathValue("requestId")
		a.reply(w, r, se, req, event.CmdQuestionReply, event.QuestionReply{RequestID: req, Declined: true})
		return
	}
	answered := strings.TrimSpace(in.Text) != ""
	size := len(in.Text)
	answers := make([]event.Answer, 0, len(in.Answers))
	for _, ans := range in.Answers {
		if ans.QuestionID == "" {
			httpapi.WriteError(w, apitypes.Invalid("answers"))
			return
		}
		answered = answered || len(ans.OptionIds) > 0 || strings.TrimSpace(ans.Text) != ""
		size += len(ans.Text)
		ids := ans.OptionIds
		if ids == nil {
			ids = []string{} // required in the contract: never null
		}
		answers = append(answers, event.Answer{QuestionID: ans.QuestionID, OptionIds: ids, Text: ans.Text})
	}
	if !answered {
		httpapi.WriteError(w, apitypes.Invalid("answers"))
		return
	}
	if size > maxReplyText {
		httpapi.WriteError(w, apitypes.Invalid("text"))
		return
	}
	req := r.PathValue("requestId")
	reply := event.QuestionReply{RequestID: req, Text: in.Text}
	if len(answers) > 0 {
		reply.Answers = answers
	}
	a.reply(w, r, se, req, event.CmdQuestionReply, reply)
}

// maxReplyText bounds the free text of a question or plan reply: the host logs the resolution before the agent hears
// it, and a resolution too large to log would leave the request resolved with nothing on record.
const maxReplyText = 64 << 10

// ReplyPlan implements httpapi.Timeline: approve (optionally with the mode to go on in: the session's mode changes,
// held to its cap by the host, which names one when the owner did not) or reject with feedback, which the agent reads as the reason to keep planning.
// Unlike the other replies it reaches a session that waits for it with no host running (an idle stop and a sandbox
// stop leave a plan open): sandbox and host start as for a message (sessions.Service.ReplyPlan). A session that does
// not wait for a plan answer starts nothing: request_not_pending.
func (a *API) ReplyPlan(w http.ResponseWriter, r *http.Request) {
	se, ok := a.Sessions.FromRequest(w, r)
	if !ok {
		return
	}
	var in apitypes.PlanAnswer
	if err := httpapi.Decode(r, &in); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	switch in.Decision {
	case apitypes.PlanReplyDecisionApproved, apitypes.PlanReplyDecisionRejected:
	default:
		httpapi.WriteError(w, apitypes.Invalid("decision"))
		return
	}
	mode := event.PermissionMode(in.Mode)
	if mode != "" && (sessions.ModeRank(mode) < 0 || in.Decision != apitypes.PlanReplyDecisionApproved) {
		httpapi.WriteError(w, apitypes.Invalid("mode"))
		return
	}
	rank := sessions.ModeRank
	if mode != "" && se.ModeCap != "" && rank(mode) > rank(event.PermissionMode(se.ModeCap)) {
		httpapi.WriteError(w, apitypes.Fail(apitypes.ErrorCodeModeAboveCap, ""))
		return
	}
	// An approval without a mode goes on without one: the host names it (host.continueMode), from the mode the session
	// entered plan from, which only its log knows.
	if len(in.Feedback) > maxReplyText {
		httpapi.WriteError(w, apitypes.Invalid("feedback"))
		return
	}
	req := r.PathValue("requestId")
	ran, err := a.Sessions.ReplyPlan(r.Context(), se.ID, req, event.PlanReply{RequestID: req,
		Decision: event.PlanReplyDecision(in.Decision), Feedback: in.Feedback, Mode: mode})
	replied(w, ran, err)
}

// commitID is a whole commit id (SHA-1 or SHA-256): the host compares an override with HEAD as git prints it in
// full, so a short id would be accepted and never match.
var commitID = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// OverrideCourse implements httpapi.Timeline: the owner lets one commit through the merge guard (course.override).
// Only an orchestrator session keeps a course; the host refuses the command for every other (invalid → conflict
// here). Never starts a stopped sandbox: the guard asks only while the agent runs.
func (a *API) OverrideCourse(w http.ResponseWriter, r *http.Request) {
	se, ok := a.Sessions.FromRequest(w, r)
	if !ok {
		return
	}
	var in apitypes.CourseOverride
	if err := httpapi.Decode(r, &in); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	if !commitID.MatchString(in.Head) {
		httpapi.WriteError(w, apitypes.Invalid("head"))
		return
	}
	if se.Role != string(apitypes.SessionRoleOrchestrator) {
		httpapi.WriteError(w, apitypes.Fail(apitypes.ErrorCodeConflict, "no course"))
		return
	}
	_, ran, err := a.Sessions.CommandIfRunning(r.Context(), se.ID, "override-"+in.Head, event.CmdCourseOverride,
		event.CourseOverride{Head: in.Head})
	if err == nil && !ran {
		err = apitypes.Fail(apitypes.ErrorCodeSandboxUnavailable, "sandbox not running")
	}
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// SendQueuedNow implements httpapi.Timeline: the queued message moves to the head and the running turn is
// interrupted (or, between turns, it starts at once). Like sending a message, it starts a stopped sandbox. A message
// no longer queued (sent or removed already) is not_found. The command id is the message's, so a retry or second
// click is acknowledged, not applied twice. Refused in a session another one started (RefuseOwnerText).
func (a *API) SendQueuedNow(w http.ResponseWriter, r *http.Request) {
	se, ok := a.Sessions.FromRequest(w, r)
	if !ok {
		return
	}
	if !takesOwnerText(w, se) {
		return
	}
	msg := r.PathValue("messageId")
	// Held: a host that is down starts without sending its queue's head first, then runs this message.
	_, _, err := a.Sessions.CommandHeld(r.Context(), se.ID, "send-now-"+msg, event.CmdMessageSendNow,
		event.MessageSendNow{MessageID: msg}, true, false)
	queueAnswer(w, err)
}

// RemoveQueued implements httpapi.Timeline: drops a queued message. A host that is down (after a sandbox restart,
// which leaves queues as they are) is started without sending its queue's head, then stopped again. Never starts a
// stopped sandbox: the answer there is sandbox_unavailable. A message no longer queued is not_found. Refused in a
// session another one started (RefuseOwnerText).
func (a *API) RemoveQueued(w http.ResponseWriter, r *http.Request) {
	se, ok := a.Sessions.FromRequest(w, r)
	if !ok {
		return
	}
	if !takesOwnerText(w, se) {
		return
	}
	msg := r.PathValue("messageId")
	_, ran, err := a.Sessions.CommandHeld(r.Context(), se.ID, "remove-"+msg, event.CmdMessageRemove,
		event.MessageRemove{MessageID: msg}, false, true)
	if err == nil && !ran {
		err = apitypes.Fail(apitypes.ErrorCodeSandboxUnavailable, "sandbox not running")
	}
	queueAnswer(w, err)
}

// queueAnswer answers a queue operation: the host's "not queued" is not_found here (the message, not a request).
func queueAnswer(w http.ResponseWriter, err error) {
	var ae *apitypes.Error
	if errors.As(err, &ae) && ae.Code == apitypes.ErrorCodeRequestNotPending {
		err = apitypes.Fail(apitypes.ErrorCodeNotFound, "message not queued")
	}
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
