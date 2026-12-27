package host

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net"
	"os"
	"sync"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/hostproto"
)

// Serve answers hostproto on l until ctx ends: requests and responses as JSON lines, a subscribe turning the
// connection into a frame stream.
func (h *Host) Serve(ctx context.Context, l net.Listener) error {
	var wg sync.WaitGroup
	defer wg.Wait()
	go func() {
		<-ctx.Done()
		_ = l.Close()
	}()
	for {
		conn, err := l.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			h.serveConn(ctx, conn)
		}()
	}
}

func (h *Host) serveConn(ctx context.Context, conn net.Conn) {
	defer func() { _ = conn.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	sc := bufio.NewScanner(conn)
	sc.Buffer(make([]byte, 64<<10), event.MaxLine)
	enc := json.NewEncoder(conn)
	for sc.Scan() {
		var req hostproto.Request
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			_ = enc.Encode(hostproto.Response{Error: hostproto.CodeInvalid})
			return
		}
		resp := hostproto.Response{ID: req.ID}
		switch req.Op {
		case hostproto.OpHello:
			hello := h.Hello(os.Getpid())
			resp.Hello = &hello
		case hostproto.OpCommand:
			if req.Command == nil {
				resp.Error = hostproto.CodeInvalid
				break
			}
			replied := h.beginReply() // before the command: a host.shutdown waits for this reply
			dup, err := h.Command(*req.Command)
			if err == nil && req.Command.Kind == event.CmdHostShutdown {
				// Answered once the turn's end is written: flowd stops the unit at the answer.
				select {
				case <-h.Stopped():
				case <-ctx.Done():
				}
			}
			resp.Duplicate = dup
			var ce *CommandError
			if errors.As(err, &ce) {
				resp.Error = ce.Code
			}
			if resp.Error == "" {
				switch req.Command.Kind {
				case event.CmdMessageSend:
					var m event.MessageSend
					if json.Unmarshal(req.Command.Data, &m) == nil {
						resp.Queued = h.Queued(m.MessageID)
						resp.Steered = h.Steered(m.MessageID)
					}
				case event.CmdChildReport:
					resp.Queued = h.Queued(req.Command.ID) // a report waits under its command's id
				}
			}
			werr := enc.Encode(resp)
			replied()
			if werr != nil {
				return
			}
			continue
		case hostproto.OpNotice:
			if req.Notice == nil || req.Notice.Code == "" {
				resp.Error = hostproto.CodeInvalid
				break
			}
			if !h.Notice(*req.Notice) {
				resp.Error = hostproto.CodeShutdown
			}
		case hostproto.OpCourseCheck:
			if req.Check == nil {
				resp.Error = hostproto.CodeInvalid
				break
			}
			v := h.CourseCheckIn(req.Check.Command, req.Check.Cwd)
			resp.Check = &v
		case hostproto.OpPlanCheck:
			tool := ""
			if req.Plan != nil {
				tool = req.Plan.Tool
			}
			if p, ok := h.PlanCheck(ctx, tool); ok {
				resp.Plan = &p
			} else {
				resp.Error = hostproto.CodeShutdown
			}
		case hostproto.OpDeployCheck:
			if req.Deploy == nil {
				resp.Error = hostproto.CodeInvalid
				break
			}
			resp.Deploy = &hostproto.DeployFact{Released: h.DeployCheck(ctx, *req.Deploy)}
		case hostproto.OpTaskOutput:
			if req.Task == nil || req.Task.ID == "" || req.Task.Limit <= 0 {
				resp.Error = hostproto.CodeInvalid
				break
			}
			resp.Task, resp.Error = h.taskOutput(ctx, *req.Task)
		case hostproto.OpSubscribe:
			if enc.Encode(resp) != nil {
				return
			}
			h.stream(ctx, conn, enc)
			return
		default:
			resp.Error = hostproto.CodeInvalid
		}
		if enc.Encode(resp) != nil {
			return
		}
	}
}

// taskOutputWait bounds an adapter's task output read: flowd waits for the answer with a browser's request open.
const taskOutputWait = 10 * time.Second

// taskOutput is TaskOutput as a response: the output, or the error code (CodeNotFound, CodeFailed).
func (h *Host) taskOutput(ctx context.Context, r hostproto.TaskRead) (*hostproto.TaskOutput, string) {
	ctx, cancel := context.WithTimeout(ctx, taskOutputWait)
	defer cancel()
	out, err := h.TaskOutput(ctx, r)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, hostproto.CodeNotFound
	case err != nil:
		h.cfg.Log.Warn("task output not read", "task", r.ID, logging.Err(err))
		return nil, hostproto.CodeFailed
	}
	return &out, ""
}

// stream sends frames until the subscription or the connection ends.
func (h *Host) stream(ctx context.Context, conn net.Conn, enc *json.Encoder) {
	frames, cancel := h.Subscribe()
	defer cancel()
	gone := make(chan struct{})
	go func() { // a subscriber sends nothing more; a read returning means it left
		_, _ = conn.Read(make([]byte, 1))
		close(gone)
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case <-gone:
			return
		case f, ok := <-frames:
			if !ok || enc.Encode(f) != nil {
				return
			}
		}
	}
}
