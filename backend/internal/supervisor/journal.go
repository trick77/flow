package supervisor

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

// journalLines is a Journal call's line count when the query names none.
const journalLines = 500

// journalOutput bounds journalctl's output; past it the oldest lines go, the cut-off first line with them.
const journalOutput = 4 << 20

// journalSince is journalctl's --since format. The zone is spelled out: journalctl reads a time without one as local
// time, --utc changes only its output.
const journalSince = "2006-01-02 15:04:05 UTC"

// Journal implements flowdproto.API: journalctl over the one systemd unit q.Unit names. The name is never handed to
// journalctl as it is: only the fixed set maps to a unit.
func (s *Supervisor) Journal(ctx context.Context, q flowdproto.JournalQuery) ([]string, error) {
	unit, ok := journalUnit(q.Unit)
	if !ok {
		return nil, fmt.Errorf("%w: unit %q", flowdproto.ErrInvalid, q.Unit)
	}
	if s.o.Run == nil {
		return nil, errors.New("journal: no runner")
	}
	args := []string{"-u", unit}
	if q.Unit == "docker" && s.rootlessDocker() {
		// The rootless daemon is the agent's user unit: root reads it by these fields; -u shows only the masked
		// system unit's old lines, --user-unit nothing. The daemon's own lines carry _SYSTEMD_USER_UNIT, the user
		// manager's about the unit (start, failure, start limit) USER_UNIT: "+" ORs the two groups. USER_UNIT is a
		// field any process may set: only the user manager's own (its init.scope) counts.
		uid := "_UID=" + strconv.Itoa(layout.AgentUID)
		args = []string{"_SYSTEMD_USER_UNIT=" + unit, uid, "+", "USER_UNIT=" + unit, "_SYSTEMD_USER_UNIT=init.scope",
			uid}
	}
	args = append(args, "-o", "short-iso", "-n", strconv.Itoa(journalCount(q.Lines)), "--no-pager", "-q")
	if !q.Since.IsZero() {
		args = append(args, "--since", q.Since.UTC().Format(journalSince), "--utc")
	}
	out, err := s.o.Run.Run(ctx, Cmd{Name: "journalctl", Args: args, Limit: journalOutput, Tail: true})
	if err != nil {
		return nil, err
	}
	text := string(out)
	if len(text) > journalOutput {
		// The newest lines are asked for: the head goes, cut mid-line, and with it the line cut there.
		text = text[len(text)-journalOutput:]
		text = text[strings.IndexByte(text, '\n')+1:]
	}
	text = strings.TrimSuffix(text, "\n")
	if text == "" {
		return []string{}, nil
	}
	return strings.Split(text, "\n"), nil
}

// journalUnit maps a JournalQuery unit name to its systemd unit.
func journalUnit(name string) (string, bool) {
	switch name {
	case "flowd":
		return layout.FlowdUnit, true
	case "opencode":
		return layout.OpenCodeUnit, true
	case "docker":
		return "docker.service", true
	}
	if id, ok := strings.CutPrefix(name, "session:"); ok && layout.ValidName(id) {
		return layout.HostUnit(id), true
	}
	return "", false
}

// journalCount is the line count journalctl is asked for: journalLines when n names none, at most
// flowdproto.JournalMaxLines.
func journalCount(n int) int {
	if n <= 0 {
		return journalLines
	}
	return min(n, flowdproto.JournalMaxLines)
}

// journalRoute serves flowdproto.RouteJournal: ?unit=&lines=&since= (RFC 3339).
func (s *Supervisor) journalRoute(w http.ResponseWriter, r *http.Request) {
	qs := r.URL.Query()
	q := flowdproto.JournalQuery{Unit: qs.Get("unit")}
	if v := qs.Get("lines"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			reply(w, nil, invalid("lines %q", v))
			return
		}
		q.Lines = n
	}
	if v := qs.Get("since"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			reply(w, nil, invalid("since %q", v))
			return
		}
		q.Since = t
	}
	lines, err := s.Journal(r.Context(), q)
	if errors.Is(err, flowdproto.ErrInvalid) {
		// reply knows flowd's own refusals by their code; this one is flowdproto's error.
		err = invalid("%v", err)
	}
	reply(w, lines, err)
}
