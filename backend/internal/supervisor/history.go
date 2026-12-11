package supervisor

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
	"time"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/host"
	"github.com/trick77/flow/internal/layout"
)

// historyMaxBytes bounds a history file's thread: a long session keeps its first and its last historyMaxBytes/2 of
// entries, the middle left out with a line saying how many. Texts only, so most sessions stay far below it.
const historyMaxBytes = 1 << 20

// writeHistory writes the thread of session id (its log, read before DropSessionLog removes it) to the history file
// of the spec's project (layout.HistoryFile), headed by h: the owner's and other sessions' messages, the agent's
// texts, its plans and questions with their answers. No tool calls or output, no thinking, nothing of a subagent: what
// a grep for a topic should hit. The file is the agent's, written through a temporary name and renamed, no link
// followed below the work volume. A log that is not there writes nothing.
func (s *Supervisor) writeHistory(id string, sp host.Spec, h flowdproto.SessionHistory) error {
	f, err := s.openEventLog(id, s.p(layout.EventLog(id)))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	th, err := readThread(f, historyMaxBytes)
	_ = f.Close()
	if err != nil {
		return err
	}
	at := h.ArchivedAt
	if at.IsZero() {
		at = time.Now()
	}
	pd := sp.Session.ProjectDir
	file := layout.HistoryFile(pd, at.UTC().Format(time.DateOnly), layout.HistorySlug(h.Title), id)
	root, dir, err := s.mustAnchor(s.p(layout.HistoryDir(pd)))
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	privileged := asRoot()
	if err := agentDirIn(root, dir, privileged); err != nil {
		return err
	}
	tmp := dir + "/.tmp-" + id
	_ = root.Remove(tmp) // one a failed write left; drops of a session are serialised
	out, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o640)
	if err != nil {
		return err
	}
	err = out.Chmod(0o640)
	if err == nil && privileged {
		err = out.Chown(layout.AgentUID, layout.AgentGID)
	}
	if err == nil {
		w := bufio.NewWriter(out)
		writeHistoryHead(w, id, string(sp.Session.Provider), at, h)
		th.write(w)
		err = w.Flush()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = root.Rename(tmp, dir+"/"+path.Base(file))
	}
	if err != nil {
		_ = root.Remove(tmp)
	}
	return err
}

// writeHistoryHead writes the file's head: the title (the id without one) and every field the archive list filters
// on, so a grep finds what that list finds.
func writeHistoryHead(w io.Writer, id, provider string, at time.Time, h flowdproto.SessionHistory) {
	title := strings.TrimSpace(h.Title)
	if title == "" {
		title = "Session " + id
	}
	_, _ = fmt.Fprintf(w, "# %s\n\n", oneLine(title))
	field := func(name, v string) {
		if v = strings.TrimSpace(v); v != "" {
			_, _ = fmt.Fprintf(w, "- %s: %s\n", name, oneLine(v))
		}
	}
	field("Project", h.Project)
	field("Branch", h.Branch)
	field("Provider", provider)
	field("Archived", at.UTC().Format("2006-01-02 15:04 UTC"))
	field("Session", id)
	if r := strings.TrimSpace(h.Recap); r != "" {
		_, _ = fmt.Fprintf(w, "\n## Recap\n\n%s\n", r)
	}
	_, _ = io.WriteString(w, "\n## Thread\n")
}

// oneLine folds s onto one line, for a heading or a list item.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// thread is a log's entries as text: the first limit/2 bytes of them, then the newest that fit as much again; left
// counts those between.
type thread struct {
	limit              int
	head, tail         []string
	headBytes, tailLen int
	left               int
}

func (t *thread) add(entry string) {
	half := t.limit / 2
	if t.left == 0 && len(t.tail) == 0 && t.headBytes+len(entry) <= half {
		t.head = append(t.head, entry)
		t.headBytes += len(entry)
		return
	}
	t.tail = append(t.tail, entry)
	t.tailLen += len(entry)
	for t.tailLen > half && len(t.tail) > 0 {
		t.tailLen -= len(t.tail[0])
		t.tail = t.tail[1:]
		t.left++
	}
}

func (t *thread) write(w io.Writer) {
	for _, e := range t.head {
		_, _ = io.WriteString(w, e)
	}
	if t.left > 0 {
		_, _ = fmt.Fprintf(w, "\n_… %d entries left out …_\n", t.left)
	}
	for _, e := range t.tail {
		_, _ = io.WriteString(w, e)
	}
}

// readThread reads the log's lines in order and keeps what writeHistory describes, at most about limit bytes of
// it (thread). A torn last line (a write cut off) ends the read; an unreadable line is skipped.
func readThread(r io.Reader, limit int) (*thread, error) {
	t := &thread{limit: limit}
	questions := map[string][]event.Question{} // by requestId, to name the options an answer chose
	br := bufio.NewReaderSize(r, 64<<10)
	for {
		line, err := br.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			return t, nil
		}
		if err != nil {
			return nil, err
		}
		e, err := event.ParseLine(line)
		if err != nil || e.ParentTool != "" {
			continue
		}
		at := e.TS.UTC().Format("2006-01-02 15:04")
		switch e.Kind {
		case event.KindMessageUser:
			var d event.UserMessage
			if json.Unmarshal(e.Data, &d) == nil && strings.TrimSpace(d.Text) != "" {
				t.add(fmt.Sprintf("\n### %s, %s UTC\n\n%s\n", messageFrom(d), at, strings.TrimSpace(d.Text)))
			}
		case event.KindAssistantText:
			var d event.AssistantText
			if json.Unmarshal(e.Data, &d) == nil && strings.TrimSpace(d.Text) != "" {
				t.add(fmt.Sprintf("\n### Agent, %s UTC\n\n%s\n", at, strings.TrimSpace(d.Text)))
			}
		case event.KindPlanProposed:
			var d event.PlanProposed
			if json.Unmarshal(e.Data, &d) == nil && strings.TrimSpace(d.Plan) != "" {
				t.add(fmt.Sprintf("\n### Plan, %s UTC\n\n%s\n", at, strings.TrimSpace(d.Plan)))
			}
		case event.KindQuestionAsked:
			var d event.QuestionAsked
			if json.Unmarshal(e.Data, &d) != nil {
				continue
			}
			questions[d.RequestID] = d.Questions
			var b strings.Builder
			for _, q := range d.Questions {
				fmt.Fprintf(&b, "\n%s\n", strings.TrimSpace(q.Text))
				for _, o := range q.Options {
					fmt.Fprintf(&b, "- %s", oneLine(o.Label))
					if o.Description != "" {
						fmt.Fprintf(&b, ": %s", oneLine(o.Description))
					}
					b.WriteByte('\n')
				}
			}
			t.add(fmt.Sprintf("\n### Question, %s UTC\n%s", at, b.String()))
		case event.KindQuestionResolved:
			var d event.QuestionResolved
			if json.Unmarshal(e.Data, &d) != nil || d.Outcome != event.QuestionOutcomeAnswered {
				continue
			}
			if a := answerText(d, questions[d.RequestID]); a != "" {
				t.add(fmt.Sprintf("\n### Answer, %s UTC\n\n%s\n", at, a))
			}
			delete(questions, d.RequestID)
		}
	}
}

// messageFrom names who sent a message.user.
func messageFrom(d event.UserMessage) string {
	switch d.Origin {
	case event.MessageOriginParentSession:
		return "From the session that started this one"
	case event.MessageOriginChildReport:
		return "Report of a started session"
	case event.MessageOriginPeerSession:
		return "From another session"
	}
	return "Owner"
}

// answerText is an answered question's reply as text: per question the chosen options' labels and any free text,
// then a reply typed instead of the options.
func answerText(d event.QuestionResolved, qs []event.Question) string {
	var lines []string
	for _, a := range d.Answers {
		var parts []string
		for _, q := range qs {
			if q.ID != a.QuestionID {
				continue
			}
			for _, oid := range a.OptionIds {
				for _, o := range q.Options {
					if o.ID == oid {
						parts = append(parts, oneLine(o.Label))
					}
				}
			}
		}
		if txt := strings.TrimSpace(a.Text); txt != "" {
			parts = append(parts, txt)
		}
		if len(parts) > 0 {
			lines = append(lines, "- "+strings.Join(parts, "; "))
		}
	}
	if txt := strings.TrimSpace(d.Text); txt != "" {
		lines = append(lines, txt)
	}
	return strings.Join(lines, "\n")
}
