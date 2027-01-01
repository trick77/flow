// Package flowdclient is Flow's HTTP implementation of flowdproto.API and flowdproto.Dialer (bearer token,
// Flow-Protocol header, SSE with Last-Event-ID, terminals over WebSocket, diffs, jobs, port previews and the port
// list, the control stream). Owner: flowd runtime area (docs/ownership.md).
package flowdclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/ssewire"
	"github.com/trick77/flow/internal/terminals/wsterm"
)

// Dialer implements flowdproto.Dialer over one pooled HTTP client.
type Dialer struct {
	HTTP *http.Client
	// proxyLog outlives a Client: a bring-up dials a new one.
	proxyLog proxyThrottle
}

// NewDialer returns a Dialer with a transport for many long-lived streams. It follows no redirect: flowd sends none,
// and one would carry the request's body to an address the sandbox picked. A 3xx fails the call as any non-2xx.
func NewDialer() *Dialer {
	t := &http.Transport{
		DialContext:         (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		MaxIdleConnsPerHost: 8,
		IdleConnTimeout:     90 * time.Second,
	}
	return &Dialer{HTTP: &http.Client{
		Transport:     t,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// Dial implements flowdproto.Dialer.
func (d *Dialer) Dial(e flowdproto.Endpoint) flowdproto.API {
	return &Client{base: "http://" + e.Address, token: e.Token, http: d.HTTP, proxyLog: &d.proxyLog}
}

// Client is one sandbox's flowd.
type Client struct {
	base     string
	token    string
	http     *http.Client
	proxyLog *proxyThrottle
}

// proxyThrottleEvery is the least gap between two "flowd proxy" lines for one target: a dev server page's every
// asset fails the same way while flowd is away.
const proxyThrottleEvery = 30 * time.Second

// proxyThrottle writes "flowd proxy" lines, at most one per target per proxyThrottleEvery. Lines held back are
// counted; the next line carries the count, or a timer writes it when the window closes. Zero value ready.
type proxyThrottle struct {
	mu      sync.Mutex
	targets map[string]*proxyThrottled
	// now and afterFunc are for tests; nil is time.Now and time.AfterFunc.
	now       func() time.Time
	afterFunc func(time.Duration, func()) *time.Timer
}

type proxyThrottled struct {
	last  time.Time
	held  int
	err   error // the last held one's
	timer *time.Timer
	gen   int // bumped per window, so a stale timer writes nothing
}

func (p *proxyThrottle) clock() time.Time {
	if p.now != nil {
		return p.now()
	}
	return time.Now()
}

// failed records one failed hop to flowd for target and writes its line unless the window holds it back.
func (p *proxyThrottle) failed(ctx context.Context, target string, err error) {
	now := p.clock()
	p.mu.Lock()
	if p.targets == nil {
		p.targets = map[string]*proxyThrottled{}
	}
	s := p.targets[target]
	if s == nil {
		s = &proxyThrottled{}
		p.targets[target] = s
	} else if now.Sub(s.last) < proxyThrottleEvery {
		s.held++
		s.err = err
		if s.timer == nil {
			gen := s.gen
			after := p.afterFunc
			if after == nil {
				after = time.AfterFunc
			}
			s.timer = after(s.last.Add(proxyThrottleEvery).Sub(now), func() { p.flush(target, gen) })
		}
		p.mu.Unlock()
		return
	}
	held := s.held
	p.reset(s, now)
	p.mu.Unlock()
	attrs := []any{"target", target, logging.Err(err)}
	if held > 0 {
		attrs = append(attrs, "suppressed", held)
	}
	slog.WarnContext(ctx, "flowd proxy", attrs...)
}

// flush writes the lines held back in window gen when no later failure has reported them.
func (p *proxyThrottle) flush(target string, gen int) {
	now := p.clock()
	p.mu.Lock()
	s := p.targets[target]
	if s == nil || s.gen != gen || s.held == 0 {
		p.mu.Unlock()
		return
	}
	held, err := s.held, s.err
	p.reset(s, now)
	p.mu.Unlock()
	slog.Warn("flowd proxy", "target", target, logging.Err(err), "suppressed", held)
}

// reset opens a new window at now. Caller holds p.mu.
func (p *proxyThrottle) reset(s *proxyThrottled, now time.Time) {
	if s.timer != nil {
		s.timer.Stop()
	}
	s.last, s.held, s.err, s.timer = now, 0, nil, nil
	s.gen++
}

var _ flowdproto.API = (*Client)(nil)

// callTimeout bounds a request/response call. A var for tests.
var callTimeout = 5 * time.Minute

// cloneTimeout bounds the calls that clone or fetch (EnsureRepo, EnsureSession): as long as a
// sandbox bring-up may take (sandboxes' bringTimeout), or a large repository on a slow link is cut off mid-clone
// and starts from zero on every try. A var for tests.
var cloneTimeout = 15 * time.Minute

// maxAnswer bounds a JSON answer. The largest legitimate one is a diff, about 48 MiB once JSON-escaped.
const maxAnswer = 64 << 20

// rawBody is a request body sent as it is (application/octet-stream), not as JSON: a secret's value. Nothing in this
// package logs a request body, and no error it returns quotes one.
type rawBody []byte

func (c *Client) request(ctx context.Context, method, path string, body any) (*http.Request, error) {
	var rd io.Reader
	contentType := ""
	switch b := body.(type) {
	case nil:
	case rawBody:
		rd, contentType = bytes.NewReader(b), "application/octet-stream"
	default:
		j, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd, contentType = bytes.NewReader(j), "application/json"
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set(flowdproto.HeaderProtocol, strconv.Itoa(flowdproto.Protocol))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	return req, nil
}

func (c *Client) call(ctx context.Context, method, path string, body, out any) error {
	return c.callWithin(ctx, callTimeout, method, path, body, out)
}

func (c *Client) callWithin(ctx context.Context, timeout time.Duration, method, path string, body, out any) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := c.request(ctx, method, path, body)
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %w", flowdproto.ErrUnavailable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		return decodeError(resp)
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(http.MaxBytesReader(nil, resp.Body, maxAnswer)).Decode(out)
}

// streamIdle is how long an event stream may stay silent: three of flowd's keepalives missed.
const streamIdle = 3 * flowdproto.StreamHeartbeat

var errStreamIdle = fmt.Errorf("stream idle for %.0fs", streamIdle.Seconds())

// idleReader is a stream's body whose Read fails with errStreamIdle once it has waited streamIdle for flowd. The
// time between two reads does not count: that is the consumer's.
type idleReader struct {
	ctx    context.Context // the request's
	cancel context.CancelCauseFunc
	body   io.Reader
}

func (r *idleReader) Read(p []byte) (int, error) {
	t := time.AfterFunc(streamIdle, func() { r.cancel(errStreamIdle) })
	n, err := r.body.Read(p)
	t.Stop()
	if err != nil && errors.Is(context.Cause(r.ctx), errStreamIdle) {
		err = errStreamIdle
	}
	return n, err
}

// stream sends an event stream's request, whose context cancel ends. A wait of streamIdle for the response's headers
// fails with errStreamIdle, as one for its body does (idleReader).
func (c *Client) stream(req *http.Request, cancel context.CancelCauseFunc) (*http.Response, error) {
	t := time.AfterFunc(streamIdle, func() { cancel(errStreamIdle) })
	resp, err := c.http.Do(req)
	t.Stop()
	if err != nil {
		if errors.Is(context.Cause(req.Context()), errStreamIdle) {
			err = errStreamIdle
		}
		return nil, fmt.Errorf("%w: %w", flowdproto.ErrUnavailable, err)
	}
	resp.Body = struct {
		io.Reader
		io.Closer
	}{&idleReader{req.Context(), cancel, resp.Body}, resp.Body}
	return resp, nil
}

// Error is a refusal flowd answered with; Is maps its code to the flowdproto errors.
type Error struct {
	Status int
	Body   flowdproto.ErrorBody
}

func (e *Error) Error() string {
	return fmt.Sprintf("flowd %d %s: %s", e.Status, e.Body.Code, e.Body.Detail)
}

// Is maps codes to flowdproto's errors.
func (e *Error) Is(target error) bool {
	switch e.Body.Code {
	case flowdproto.CodeNotFound:
		return target == flowdproto.ErrNotFound
	case flowdproto.CodeUnauthorized:
		return target == flowdproto.ErrUnauthorized
	case flowdproto.CodeProtocol:
		return target == flowdproto.ErrProtocol
	case flowdproto.CodeNotPending:
		return target == flowdproto.ErrNotPending
	case flowdproto.CodeBusy:
		return target == flowdproto.ErrUnavailable
	case flowdproto.CodeRepoBroken:
		return target == flowdproto.ErrRepoBroken
	case flowdproto.CodeInvalid:
		return target == flowdproto.ErrInvalid
	case flowdproto.CodeNotImplemented:
		return target == flowdproto.ErrNotImplemented
	case flowdproto.CodeProviderUnavailable:
		return target == flowdproto.ErrProviderUnavailable
	case flowdproto.CodeCleanupIncomplete:
		return target == flowdproto.ErrCleanupIncomplete
	case flowdproto.CodeWorkFull:
		return target == flowdproto.ErrWorkFull
	}
	return false
}

func decodeError(resp *http.Response) error {
	e := &Error{Status: resp.StatusCode}
	if json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&e.Body) != nil || e.Body.Code == "" {
		e.Body.Code = flowdproto.CodeInternal
	}
	return e
}

// Hello implements flowdproto.API; a flowd outside this build's protocol range is ErrProtocol.
func (c *Client) Hello(ctx context.Context) (flowdproto.Hello, error) {
	var h flowdproto.Hello
	if err := c.call(ctx, http.MethodGet, "/v1/hello", nil, &h); err != nil {
		return h, err
	}
	if !flowdproto.Compatible(h) {
		return h, fmt.Errorf("%w: flowd speaks %d..%d", flowdproto.ErrProtocol, h.MinProtocol, h.Protocol)
	}
	return h, nil
}

// EgressStatus implements flowdproto.API.
func (c *Client) EgressStatus(ctx context.Context, direct string) (flowdproto.EgressStatus, error) {
	var st flowdproto.EgressStatus
	path := "/v1/egress"
	if direct != "" {
		path += "?direct=" + url.QueryEscape(direct)
	}
	return st, c.call(ctx, http.MethodGet, path, nil, &st)
}

// PutEnv implements flowdproto.API.
func (c *Client) PutEnv(ctx context.Context, e flowdproto.Env) error {
	return c.call(ctx, http.MethodPut, "/v1/env", e, nil)
}

// EnsureRepo implements flowdproto.API.
func (c *Client) EnsureRepo(ctx context.Context, r flowdproto.RepoSpec) (flowdproto.RepoState, error) {
	var st flowdproto.RepoState
	return st, c.callWithin(ctx, cloneTimeout, http.MethodPost, "/v1/repos", r, &st)
}

// EnsureSession implements flowdproto.API.
func (c *Client) EnsureSession(ctx context.Context, s flowdproto.SessionSpec) (flowdproto.SessionState, error) {
	var st flowdproto.SessionState
	return st, c.callWithin(ctx, cloneTimeout, http.MethodPut, "/v1/sessions/"+url.PathEscape(s.ID), s, &st)
}

// Session implements flowdproto.API.
func (c *Client) Session(ctx context.Context, id string) (flowdproto.SessionState, error) {
	var st flowdproto.SessionState
	return st, c.call(ctx, http.MethodGet, "/v1/sessions/"+url.PathEscape(id), nil, &st)
}

// StopSession implements flowdproto.API.
func (c *Client) StopSession(ctx context.Context, id string, remove bool) error {
	return c.call(ctx, http.MethodDelete, "/v1/sessions/"+url.PathEscape(id)+"?remove="+strconv.FormatBool(remove), nil, nil)
}

// StopForRestart implements flowdproto.API.
func (c *Client) StopForRestart(ctx context.Context, id string) error {
	return c.call(ctx, http.MethodDelete, "/v1/sessions/"+url.PathEscape(id)+"?restart=true", nil, nil)
}

// EndSession implements flowdproto.API.
func (c *Client) EndSession(ctx context.Context, id string) error {
	return c.call(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(id)+"/end", nil, nil)
}

// DropSessionLog implements flowdproto.API: flowd's cleanup_incomplete refusal is ErrCleanupIncomplete, its not_found
// ErrNotFound.
func (c *Client) DropSessionLog(ctx context.Context, id string, h flowdproto.SessionHistory) error {
	return c.call(ctx, http.MethodDelete, "/v1/sessions/"+url.PathEscape(id)+"/log", h, nil)
}

// ArchiveCheck implements flowdproto.API.
func (c *Client) ArchiveCheck(ctx context.Context, id string) (flowdproto.ArchiveLoss, error) {
	var l flowdproto.ArchiveLoss
	return l, c.call(ctx, http.MethodGet, "/v1/sessions/"+url.PathEscape(id)+"/archive-check", nil, &l)
}

// Command implements flowdproto.API.
func (c *Client) Command(ctx context.Context, cmd event.Command) (flowdproto.CommandResult, error) {
	var r flowdproto.CommandResult
	return r, c.call(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(cmd.Session)+"/commands", cmd, &r)
}

// Events implements flowdproto.API: one stream from after; a failure is the last item (the caller re-dials from
// the last seq it got).
func (c *Client) Events(ctx context.Context, sessionID string, after int64) iter.Seq2[event.Event, error] {
	return func(yield func(event.Event, error) bool) {
		reqCtx, cancel := context.WithCancelCause(ctx)
		defer cancel(nil)
		req, err := c.request(reqCtx, http.MethodGet, "/v1/sessions/"+url.PathEscape(sessionID)+"/events", nil)
		if err != nil {
			yield(event.Event{}, err)
			return
		}
		req.Header.Set("Last-Event-ID", strconv.FormatInt(after, 10))
		req.Header.Set("Accept", "text/event-stream")
		resp, err := c.stream(req, cancel)
		if err != nil {
			yield(event.Event{}, err)
			return
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			yield(event.Event{}, decodeError(resp))
			return
		}
		stopped := false
		err = ssewire.Parse(resp.Body, func(f ssewire.Frame) bool {
			var e event.Event
			if json.Unmarshal([]byte(f.Data), &e) != nil {
				return true // not an event: skip, as for an unknown kind
			}
			if !yield(e, nil) {
				stopped = true
				return false
			}
			return true
		})
		if stopped || ctx.Err() != nil {
			return
		}
		if err == nil {
			err = io.ErrUnexpectedEOF
		}
		yield(event.Event{}, fmt.Errorf("%w: stream ended: %w", flowdproto.ErrUnavailable, err))
	}
}

// Diff implements flowdproto.API: repo is owner/name.
func (c *Client) Diff(ctx context.Context, sessionID, repo string) (apitypes.Diff, error) {
	var d apitypes.Diff
	return d, c.call(ctx, http.MethodGet, "/v1/sessions/"+url.PathEscape(sessionID)+"/diff?repo="+url.QueryEscape(repo),
		nil, &d)
}

// Control implements flowdproto.API: one stream of flowd's unanswered requests, then new ones, and an item with
// Dropped set for each dropped one; a failure is the last item (the caller re-dials, flowd sends every unanswered
// request again).
func (c *Client) Control(ctx context.Context) iter.Seq2[flowdproto.ControlRequest, error] {
	return func(yield func(flowdproto.ControlRequest, error) bool) {
		reqCtx, cancel := context.WithCancelCause(ctx)
		defer cancel(nil)
		req, err := c.request(reqCtx, http.MethodGet, "/v1/control", nil)
		if err != nil {
			yield(flowdproto.ControlRequest{}, err)
			return
		}
		req.Header.Set("Accept", "text/event-stream")
		resp, err := c.stream(req, cancel)
		if err != nil {
			yield(flowdproto.ControlRequest{}, err)
			return
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			yield(flowdproto.ControlRequest{}, decodeError(resp))
			return
		}
		stopped := false
		err = ssewire.Parse(resp.Body, func(f ssewire.Frame) bool {
			var r flowdproto.ControlRequest
			if f.Event == flowdproto.ControlEventDropped {
				var d flowdproto.ControlDropped
				if json.Unmarshal([]byte(f.Data), &d) != nil || d.ID == "" {
					return true
				}
				r = flowdproto.ControlRequest{ID: d.ID, Dropped: true}
			} else if json.Unmarshal([]byte(f.Data), &r) != nil || r.ID == "" {
				return true // not a request: skip
			}
			if !yield(r, nil) {
				stopped = true
				return false
			}
			return true
		})
		if stopped || ctx.Err() != nil {
			return
		}
		if err == nil {
			err = io.ErrUnexpectedEOF
		}
		yield(flowdproto.ControlRequest{}, fmt.Errorf("%w: stream ended: %w", flowdproto.ErrUnavailable, err))
	}
}

// replyTimeout bounds a ReplyControl: flowd only hands the reply on, and one lost on a dead connection has to be sent
// again while the caller still waits (30 s for a chat tool).
const replyTimeout = 10 * time.Second

// ReplyControl implements flowdproto.API: a request no longer open is flowdproto.ErrNotPending.
func (c *Client) ReplyControl(ctx context.Context, r flowdproto.ControlReply) error {
	return c.callWithin(ctx, replyTimeout, http.MethodPost, "/v1/control/"+url.PathEscape(r.ID), r, nil)
}

// StartJob implements flowdproto.API: it returns once the job's unit runs (or the job is known), never waiting for
// its end, so no job outlasts callTimeout; Job tells when it ended.
func (c *Client) StartJob(ctx context.Context, j flowdproto.JobSpec) (flowdproto.JobState, error) {
	var st flowdproto.JobState
	return st, c.call(ctx, http.MethodPut, "/v1/jobs/"+url.PathEscape(j.ID), j, &st)
}

// Job implements flowdproto.API.
func (c *Client) Job(ctx context.Context, id string) (flowdproto.JobState, error) {
	var st flowdproto.JobState
	return st, c.call(ctx, http.MethodGet, "/v1/jobs/"+url.PathEscape(id), nil, &st)
}

// JobLog implements flowdproto.API.
func (c *Client) JobLog(ctx context.Context, id string, after int) ([]flowdproto.LogLine, error) {
	var lines []flowdproto.LogLine
	return lines, c.call(ctx, http.MethodGet, "/v1/jobs/"+url.PathEscape(id)+"/log?after="+strconv.Itoa(max(after, 0)),
		nil, &lines)
}

// janitorTimeout bounds a Janitor call: removing releases of a few hundred MB each and Docker's prunes over a large
// build cache take minutes, not seconds. A var for tests.
var janitorTimeout = 15 * time.Minute

// Janitor implements flowdproto.API.
func (c *Client) Janitor(ctx context.Context, o flowdproto.JanitorOptions) (flowdproto.JanitorReport, error) {
	var r flowdproto.JanitorReport
	return r, c.callWithin(ctx, janitorTimeout, http.MethodPost, "/v1/janitor", o, &r)
}

// Journal implements flowdproto.API.
func (c *Client) Journal(ctx context.Context, q flowdproto.JournalQuery) ([]string, error) {
	v := url.Values{}
	v.Set("unit", q.Unit)
	if q.Lines > 0 {
		v.Set("lines", strconv.Itoa(q.Lines))
	}
	if !q.Since.IsZero() {
		v.Set("since", q.Since.UTC().Format(time.RFC3339))
	}
	var lines []string
	return lines, c.call(ctx, http.MethodGet, "/v1/journal?"+v.Encode(), nil, &lines)
}

// PutSecret implements flowdproto.API: the value is the raw body (rawBody).
func (c *Client) PutSecret(ctx context.Context, sessionID, key string, value []byte) error {
	return c.call(ctx, http.MethodPut, secretPath(sessionID, key), rawBody(value), nil)
}

// DropSecret implements flowdproto.API.
func (c *Client) DropSecret(ctx context.Context, sessionID, key string) error {
	return c.call(ctx, http.MethodDelete, secretPath(sessionID, key), nil, nil)
}

func secretPath(sessionID, key string) string {
	return "/v1/sessions/" + url.PathEscape(sessionID) + "/secrets/" + url.PathEscape(key)
}

// PutPreviewLog implements flowdproto.API.
func (c *Client) PutPreviewLog(ctx context.Context, sessionID string, log flowdproto.PreviewLog) error {
	return c.call(ctx, http.MethodPut, previewLogPath(sessionID), log, nil)
}

// DropPreviewLog implements flowdproto.API.
func (c *Client) DropPreviewLog(ctx context.Context, sessionID string) error {
	return c.call(ctx, http.MethodDelete, previewLogPath(sessionID), nil, nil)
}

// PutFlakyTests implements flowdproto.API: the text is the raw body.
func (c *Client) PutFlakyTests(ctx context.Context, projectDir string, text []byte) error {
	return c.call(ctx, http.MethodPut, "/v1/projects/"+url.PathEscape(projectDir)+"/flaky-tests", rawBody(text), nil)
}

func previewLogPath(sessionID string) string {
	return "/v1/sessions/" + url.PathEscape(sessionID) + "/preview-log"
}

// PutAttachment implements flowdproto.API: the attachment is the raw body (rawBody).
func (c *Client) PutAttachment(ctx context.Context, sessionID, attachmentID string,
	data []byte) (flowdproto.AttachmentInfo, error) {
	var info flowdproto.AttachmentInfo
	return info, c.call(ctx, http.MethodPut, attachmentPath(sessionID, attachmentID), rawBody(data), &info)
}

// Attachment implements flowdproto.API: the raw response body.
func (c *Client) Attachment(ctx context.Context, sessionID, attachmentID string) ([]byte, error) {
	return c.raw(ctx, http.MethodGet, attachmentPath(sessionID, attachmentID), flowdproto.MaxAttachmentAny)
}

// TaskOutput implements flowdproto.API.
func (c *Client) TaskOutput(ctx context.Context, sessionID, taskID string,
	offset int64) (flowdproto.TaskOutput, error) {
	p := "/v1/sessions/" + url.PathEscape(sessionID) + "/tasks/" + url.PathEscape(taskID) + "/output"
	if offset >= 0 {
		p += "?offset=" + strconv.FormatInt(offset, 10)
	}
	var out flowdproto.TaskOutput
	return out, c.call(ctx, http.MethodGet, p, nil, &out)
}

// RenameBranch implements flowdproto.API.
func (c *Client) RenameBranch(ctx context.Context, sessionID string,
	r flowdproto.BranchRename) (flowdproto.BranchRenamed, error) {
	var out flowdproto.BranchRenamed
	return out, c.call(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(sessionID)+"/branch", r, &out)
}

// CopySpecFiles implements flowdproto.API.
func (c *Client) CopySpecFiles(ctx context.Context, sessionID string, in flowdproto.SpecFilesCopy) error {
	return c.call(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(sessionID)+"/spec-files", in, nil)
}

func attachmentPath(sessionID, attachmentID string) string {
	return "/v1/sessions/" + url.PathEscape(sessionID) + "/attachments/" + url.PathEscape(attachmentID)
}

// raw is call for a response that is not JSON: its body as it is, refused beyond limit bytes.
func (c *Client) raw(ctx context.Context, method, path string, limit int64) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	req, err := c.request(ctx, method, path, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", flowdproto.ErrUnavailable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		return nil, decodeError(resp)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", flowdproto.ErrUnavailable, err)
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("flowd answered more than %d bytes", limit)
	}
	return b, nil
}

// EnsureTerminal implements flowdproto.API.
func (c *Client) EnsureTerminal(ctx context.Context, t flowdproto.TerminalSpec) (flowdproto.TerminalState, error) {
	var st flowdproto.TerminalState
	return st, c.call(ctx, http.MethodPut, "/v1/terminals/"+url.PathEscape(t.ID), t, &st)
}

// attachWait bounds the WebSocket handshake with flowd (a variable for tests: the connection must outlive it).
var attachWait = 15 * time.Second

// AttachTerminal implements flowdproto.API: a WebSocket to flowd (internal/terminals/wsterm), on the pooled
// transport, not under callTimeout: it lives until Close.
func (c *Client) AttachTerminal(ctx context.Context, id string, size flowdproto.TerminalSize) (flowdproto.TerminalConn, error) {
	ctx, cancel := context.WithTimeout(ctx, attachWait)
	defer cancel()
	u := c.base + "/v1/terminals/" + url.PathEscape(id) + "/attach"
	if flowdproto.ValidTerminalSize(size.Cols, size.Rows) {
		u += "?cols=" + strconv.Itoa(size.Cols) + "&rows=" + strconv.Itoa(size.Rows)
	}
	h := http.Header{}
	h.Set("Authorization", "Bearer "+c.token)
	h.Set(flowdproto.HeaderProtocol, strconv.Itoa(flowdproto.Protocol))
	// coder/websocket owns resp.Body: nil after an upgrade, an in-memory copy after a refusal.
	ws, resp, err := websocket.Dial(ctx, u, &websocket.DialOptions{HTTPClient: c.http, HTTPHeader: h, //nolint:bodyclose // see above
		CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		if resp != nil && resp.StatusCode != http.StatusSwitchingProtocols {
			return nil, decodeError(resp)
		}
		return nil, fmt.Errorf("%w: %w", flowdproto.ErrUnavailable, err)
	}
	conn := wsterm.Wrap(ws)
	return conn, nil
}

// CloseTerminal implements flowdproto.API.
func (c *Client) CloseTerminal(ctx context.Context, id string) error {
	return c.call(ctx, http.MethodDelete, "/v1/terminals/"+url.PathEscape(id), nil, nil)
}

// Port implements flowdproto.API: a reverse proxy to flowd's /v1/ports/<port>, the request's path appended. flowd's
// answers, its refusals included, pass through as they are. No timeout: WebSockets and HMR streams stay open.
func (c *Client) Port(port int) http.Handler {
	if port < 1 || port > 65535 {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "port out of range", http.StatusBadRequest)
		})
	}
	prefix := flowdproto.PortPrefix + strconv.Itoa(port)
	return c.proxy(prefix, prefix, "port "+strconv.Itoa(port))
}

// Files implements flowdproto.API: a reverse proxy to flowd's /v1/sessions/<id>/files, the request's path appended.
// flowd's answers pass through as they are; a flowd without the route answers its plain 404.
func (c *Client) Files(id string) http.Handler {
	return c.proxy("/v1/sessions/"+id+"/files", "/v1/sessions/"+url.PathEscape(id)+"/files", "files of session "+id)
}

// proxy is a reverse proxy to flowd below prefix (rawPrefix escaped), with flowd's token in place of the caller's
// Authorization. No timeout: WebSockets and HMR streams stay open. target names it in debug logs.
func (c *Client) proxy(prefix, rawPrefix, target string) http.Handler {
	base, err := url.Parse(c.base)
	if err != nil {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "flowd address: "+err.Error(), http.StatusInternalServerError)
		})
	}
	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			out, in := pr.Out, pr.In
			out.URL.Scheme, out.URL.Host, out.Host = base.Scheme, base.Host, ""
			p := in.URL.Path
			if !strings.HasPrefix(p, "/") {
				p = "/" + p
			}
			out.URL.Path = prefix + p
			out.URL.RawPath = ""
			if rawPrefix != prefix || strings.HasPrefix(in.URL.RawPath, "/") {
				ep := in.URL.EscapedPath()
				if !strings.HasPrefix(ep, "/") {
					ep = "/" + ep
				}
				out.URL.RawPath = rawPrefix + ep
			}
			out.URL.RawQuery = in.URL.RawQuery
			out.Header.Set("Authorization", "Bearer "+c.token)
			out.Header.Set(flowdproto.HeaderProtocol, strconv.Itoa(flowdproto.Protocol))
			for _, h := range []string{"X-Forwarded-Host", "X-Forwarded-Proto"} {
				if v := in.Header.Get(h); v != "" {
					out.Header.Set(h, v)
				}
			}
		},
		Transport:     c.http.Transport,
		FlushInterval: -1,
		// flowd's protocol header is for Flow, never for a preview page.
		ModifyResponse: func(resp *http.Response) error {
			resp.Header.Del(flowdproto.HeaderProtocol)
			return nil
		},
		ErrorLog: slog.NewLogLogger(slog.Default().Handler(), slog.LevelDebug),
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			// A browser that went away is not flowd's failure.
			if r.Context().Err() != nil {
				slog.DebugContext(r.Context(), "flowd proxy", "target", target, logging.Err(err))
			} else {
				c.proxyLog.failed(r.Context(), target, err)
			}
			http.Error(w, "flowd unreachable", http.StatusBadGateway)
		},
	}
}

// Ports implements flowdproto.API.
func (c *Client) Ports(ctx context.Context) ([]flowdproto.Listener, error) {
	var out []flowdproto.Listener
	if err := c.call(ctx, http.MethodGet, "/v1/ports", nil, &out); err != nil {
		return nil, err
	}
	if out == nil {
		out = []flowdproto.Listener{}
	}
	return out, nil
}

// Stats implements flowdproto.API.
func (c *Client) Stats(ctx context.Context, sizes bool) (flowdproto.Stats, error) {
	p := "/v1/stats"
	if sizes {
		p += "?sizes=1"
	}
	var st flowdproto.Stats
	if err := c.call(ctx, http.MethodGet, p, nil, &st); err != nil {
		return flowdproto.Stats{}, err
	}
	if st.Disks == nil {
		st.Disks = []flowdproto.Disk{}
	}
	return st, nil
}
