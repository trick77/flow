package opencode

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"time"

	"github.com/trick77/flow/internal/flowdproto"
)

// admitCancelTimeout bounds the admit.cancel after an interrupt: flowd answers at once, and a stop must not wait on
// a flowd that does not.
const admitCancelTimeout = time.Second

// interruptSession stops the session's execution (Client.Interrupt) and then, without waiting, ends the shell calls it made itself still
// held by flowd's load admission (admit.cancel; its subagents' sessions run on, their calls wait on): OpenCode tells
// the plugin's waiting hook of no interrupt, so without it the call would wait out the admission for nothing. Only the
// session's own id: flowd takes admit.cancel only for the session whose host unit asks.
func (r *run) interruptSession(ctx context.Context) (bool, error) {
	ok, err := r.a.cfg.Client.Interrupt(ctx, r.sid)
	// Off the caller's path: every send and stop interrupts first, and a slow flowd must hold up none of them.
	go cancelAdmits(ctx, r.a.cfg.AdmitSocket, r.sid)
	return ok, err
}

// cancelAdmits asks flowd at socket to end the session's waiting admits; best effort, every error ignored, bounded by
// admitCancelTimeout also when ctx is already done (the host going away still lets the waits go).
func cancelAdmits(ctx context.Context, socket, sessionID string) {
	if socket == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), admitCancelTimeout)
	defer cancel()
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", socket)
	if err != nil {
		return
	}
	defer func() { _ = conn.Close() }()
	deadline, _ := ctx.Deadline()
	_ = conn.SetDeadline(deadline)
	line, _ := json.Marshal(flowdproto.AdmitCancel{Op: flowdproto.SocketOpAdmitCancel, Session: sessionID})
	if _, err := conn.Write(append(line, '\n')); err != nil {
		return
	}
	// The answer only says how many waited; reading it lets flowd finish before the close.
	_, _ = bufio.NewReaderSize(conn, 256).ReadSlice('\n')
}
