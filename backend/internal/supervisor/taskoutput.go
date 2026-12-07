package supervisor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/hostproto"
	"github.com/trick77/flow/internal/layout"
)

// claudeTasksDir is where Claude Code writes its background tasks' output, below the agent's /tmp:
// <dir>/<cwd slug>/<session id>/tasks/<task id>.output, the session id Flow's (Claude's session id is Flow's). Claude
// Code names the directory after the uid it runs as, the agent's.
var claudeTasksDir = "/tmp/claude-" + strconv.Itoa(layout.AgentUID)

var (
	// claudeTaskID is a Claude Code task id (b30guf4k9, w8xclgdg6).
	claudeTaskID = regexp.MustCompile(`^[a-z0-9]+$`)
	// taskIDRE is any provider's task id: OpenCode's job ids carry "_" and capitals (sh_227808057001vvZRbY73Y6uroT).
	taskIDRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
)

// hostTaskWait bounds the host's answer to a task output read, past the host's own bound on its adapter.
const hostTaskWait = 15 * time.Second

// TaskOutput implements flowdproto.API. Claude Code's output files flowd reads itself (readClaudeTaskOutput), with or
// without a host: the host only names the file a task's end reported. OpenCode's output only the session's host
// reads (its adapter, through opencode serve's shell output API): with no host running there is none, and a host that
// predates the read is ErrNotImplemented.
func (s *Supervisor) TaskOutput(ctx context.Context, sessionID, taskID string, offset int64) (flowdproto.TaskOutput,
	error) {
	if !taskIDRE.MatchString(taskID) {
		return flowdproto.TaskOutput{}, invalid("task id %q", taskID)
	}
	sp, err := s.readSpec(sessionID)
	if errors.Is(err, errBadSpec) {
		return flowdproto.TaskOutput{}, fmt.Errorf("%w: session %s", flowdproto.ErrNotFound, sessionID)
	}
	if err != nil {
		return flowdproto.TaskOutput{}, err
	}
	notFound := fmt.Errorf("%w: output of task %s", flowdproto.ErrNotFound, taskID)
	read := hostproto.TaskRead{ID: taskID, Offset: offset, Limit: flowdproto.TaskOutputPage}
	switch {
	case sp.Session.Replay:
		return flowdproto.TaskOutput{}, notFound
	case sp.Session.Provider == event.ProviderClaude:
		if !claudeTaskID.MatchString(taskID) {
			return flowdproto.TaskOutput{}, invalid("task id %q", taskID)
		}
		// A host that is down, predates the read or never saw the task's end leaves the file to the glob.
		var file string
		if out, err := s.hostTaskOutput(ctx, sessionID, read); err == nil {
			file = out.File
		}
		return readClaudeTaskOutput(s.o.Root, sessionID, taskID, file, offset)
	case sp.Session.Provider == event.ProviderOpencode:
		out, err := s.hostTaskOutput(ctx, sessionID, read)
		if errors.Is(err, errHostDown) {
			return flowdproto.TaskOutput{}, notFound
		}
		if err != nil {
			return flowdproto.TaskOutput{}, err
		}
		if len(out.Data) > flowdproto.TaskOutputPage {
			out.Data = out.Data[:flowdproto.TaskOutputPage]
		}
		return flowdproto.TaskOutput{Data: out.Data, Offset: out.Offset, Size: out.Size, Truncated: out.Truncated}, nil
	}
	return flowdproto.TaskOutput{}, notFound
}

// hostTaskOutput asks the session's running host for a task's output (hostproto.OpTaskOutput). errHostDown when none
// runs; a host that predates the op answers invalid, which is ErrNotImplemented here.
func (s *Supervisor) hostTaskOutput(ctx context.Context, id string, r hostproto.TaskRead) (hostproto.TaskOutput,
	error) {
	ctx, cancel := context.WithTimeout(ctx, hostTaskWait)
	defer cancel()
	conn, err := s.dialHost(ctx, id)
	if err != nil {
		return hostproto.TaskOutput{}, err
	}
	defer func() { _ = conn.Close() }()
	if d, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(d)
	}
	resp, err := roundTrip(conn, hostproto.Request{ID: "t", Op: hostproto.OpTaskOutput, Task: &r})
	if err != nil {
		return hostproto.TaskOutput{}, err
	}
	switch resp.Error {
	case "":
		if resp.Task == nil {
			return hostproto.TaskOutput{}, errors.New("host sent no task output")
		}
		return *resp.Task, nil
	case hostproto.CodeNotFound:
		return hostproto.TaskOutput{}, fmt.Errorf("%w: output of task %s", flowdproto.ErrNotFound, r.ID)
	case hostproto.CodeInvalid:
		return hostproto.TaskOutput{}, &codeError{code: flowdproto.CodeNotImplemented,
			err: errors.New("the session's host cannot read task output")}
	}
	return hostproto.TaskOutput{}, fmt.Errorf("host: task output of %s: %s", r.ID, resp.Error)
}

// readClaudeTaskOutput reads a page of a Claude Code task's output file below root (the supervisor's root, "" for /):
// file when it is this session's output file of this task below claudeTasksDir (the task's end named it), else the
// one file the glob claudeTasksDir/*/<sessionID>/tasks/<taskID>.output finds. flowd reads it as root in a directory
// the agent owns: no component below root is followed if it is a link (openRootNoFollow, openLeafNoFollow), and only
// a regular file is read. A task with no such file is ErrNotFound, a link or anything else in its place too.
func readClaudeTaskOutput(root, sessionID, taskID, file string, offset int64) (flowdproto.TaskOutput, error) {
	if !claudeTaskID.MatchString(taskID) || !layout.ValidName(sessionID) {
		return flowdproto.TaskOutput{}, invalid("task %q of session %q", taskID, sessionID)
	}
	notFound := fmt.Errorf("%w: output of task %s", flowdproto.ErrNotFound, taskID)
	name := taskID + ".output"
	slug, ok := claudeTaskSlug(file, sessionID, name)
	if !ok {
		matches, err := filepath.Glob(filepath.Join(root, claudeTasksDir, "*", sessionID, "tasks", name))
		if err != nil || len(matches) != 1 {
			return flowdproto.TaskOutput{}, notFound
		}
		slug = filepath.Base(filepath.Dir(filepath.Dir(filepath.Dir(matches[0]))))
	}
	base := root
	if base == "" {
		base = "/"
	}
	dir, err := openRootNoFollow(base, path.Join(strings.TrimPrefix(claudeTasksDir, "/"), slug, sessionID, "tasks"))
	if err != nil {
		return flowdproto.TaskOutput{}, fmt.Errorf("%w: %w", notFound, err)
	}
	defer func() { _ = dir.Close() }()
	f, err := openLeafNoFollow(dir, name, os.O_RDONLY|syscall.O_NONBLOCK)
	if err != nil {
		return flowdproto.TaskOutput{}, fmt.Errorf("%w: %w", notFound, err)
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return flowdproto.TaskOutput{}, err
	}
	if !fi.Mode().IsRegular() {
		return flowdproto.TaskOutput{}, fmt.Errorf("%w: not a regular file", notFound)
	}
	start, n, truncated := flowdproto.TaskOutputSpan(fi.Size(), offset)
	buf := make([]byte, n)
	m, err := f.ReadAt(buf, start)
	if err != nil && !errors.Is(err, io.EOF) {
		return flowdproto.TaskOutput{}, err
	}
	return flowdproto.TaskOutput{Data: buf[:m], Offset: start, Size: fi.Size(), Truncated: truncated}, nil
}

// claudeTaskSlug is the cwd slug of file when file is claudeTasksDir/<slug>/<sessionID>/tasks/<name>, the slug one
// plain name; ok is false for any other path.
func claudeTaskSlug(file, sessionID, name string) (slug string, ok bool) {
	if file == "" || !path.IsAbs(file) {
		return "", false
	}
	rel, found := strings.CutPrefix(path.Clean(file), claudeTasksDir+"/")
	if !found {
		return "", false
	}
	parts := strings.Split(rel, "/")
	if len(parts) != 4 || parts[1] != sessionID || parts[2] != "tasks" || parts[3] != name ||
		parts[0] == "." || parts[0] == ".." || parts[0] == "" {
		return "", false
	}
	return parts[0], true
}
