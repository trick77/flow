package supervisor

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/host"
	"github.com/trick77/flow/internal/layout"
)

// historyMaxBytes bounds a history file's thread: a long session keeps its first and its last historyMaxBytes/2 of
// entries, the middle left out with a line saying how many. Texts only, so most sessions stay far below it.
const historyMaxBytes = 1 << 20

// historyArchivedFormat is the head's Archived field; readHistoryHead orders the index by it.
const historyArchivedFormat = "2006-01-02 15:04 UTC"

// What the index reads and shows of a history file. The bounds cut what is read of a file, never the file's line: a
// file put there by hand may have no thread heading to stop at.
const (
	historyRecapMaxBytes = 1000    // a recap in the index
	historyHeadKeepBytes = 4 << 10 // kept of one line of a head, and of a recap before the rest is not read
	historyHeadReadBytes = 1 << 20 // read of one file in search of its thread heading
)

// writeHistory writes the thread of session id (its log, read before DropSessionLog removes it) to the history file
// of the spec's project (layout.HistoryFile), headed by h: the owner's and other sessions' messages, the agent's
// texts, its plans and questions with their answers. No tool calls or output, no thinking, nothing of a subagent: what
// a grep for a topic should hit. The file is the agent's, written through a temporary name and renamed, no link
// followed below the work volume. The project's index (layout.HistoryIndex) is rebuilt after it, both under the
// directory's lock: of two sessions dropped at once, the later index lists both. An index that fails is returned, the
// thread file written by then. A log that is not there writes nothing. A chat gets no history file: it has no project
// (its empty one would name a .history in layout.Work itself).
func (s *Supervisor) writeHistory(id string, sp host.Spec, h flowdproto.SessionHistory) error {
	if sp.Session.Chat {
		return nil
	}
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
	var b strings.Builder
	w := bufio.NewWriter(&b)
	writeHistoryHead(w, id, string(sp.Session.Provider), at, h)
	th.write(w)
	if err := w.Flush(); err != nil {
		return err
	}
	defer s.lock("history-" + pd)()
	uid, gid := agentOwner(privileged)
	if err := writeInRoot(root, dir+"/"+path.Base(file), b.String(), 0o640, uid, gid); err != nil {
		return err
	}
	dropOtherHistory(root, dir, path.Base(file), id)
	return writeHistoryIndex(root, dir, privileged)
}

// writeHistoryIndex writes the index of the history directory dir: every thread file's name, title, branch and recap
// on one line, newest first. Always rebuilt whole from the files' heads, never appended to: files older than the
// index are in it and a retried drop leaves no second line. A file whose head cannot be read is listed by its name.
func writeHistoryIndex(root *os.Root, dir string, privileged bool) error {
	hist, err := root.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = hist.Close() }()
	d, err := hist.Open(".")
	if err != nil {
		return err
	}
	names, err := d.Readdirnames(-1)
	_ = d.Close()
	if err != nil {
		return err
	}
	index := path.Base(layout.HistoryIndex(""))
	type entry struct {
		name string
		head historyHead
	}
	var entries []entry
	for _, n := range names {
		if !strings.HasSuffix(n, ".md") || strings.HasPrefix(n, ".") || n == index {
			continue
		}
		h := historyHeadOf(hist, n)
		if h.archived.IsZero() && len(n) >= len(time.DateOnly) {
			h.archived, _ = time.Parse(time.DateOnly, n[:len(time.DateOnly)])
		}
		entries = append(entries, entry{n, h})
	}
	slices.SortFunc(entries, func(a, b entry) int {
		if c := b.head.archived.Compare(a.head.archived); c != 0 {
			return c
		}
		return strings.Compare(a.name, b.name)
	})
	var b strings.Builder
	b.WriteString("# Archived sessions\n\n" +
		"One line per archived session, newest first: thread file, title, (branch), recap.\n\n")
	for _, e := range entries {
		fmt.Fprintf(&b, "- `%s`", oneLine(e.name))
		if e.head.title != "" {
			b.WriteString(" " + e.head.title)
		}
		if e.head.branch != "" {
			b.WriteString(" (" + e.head.branch + ")")
		}
		if e.head.recap != "" {
			b.WriteString(": " + e.head.recap)
		}
		b.WriteByte('\n')
	}
	uid, gid := agentOwner(privileged)
	return writeInRoot(root, dir+"/"+index, b.String(), 0o640, uid, gid)
}

// dropOtherHistory removes the session's history files other than keep: a drop retried after a written history (the
// log's removal failed) may name it anew, on another day or after a title change, and a grep must not find the
// thread twice. Best effort; root.Remove never follows a link.
func dropOtherHistory(root *os.Root, dir, keep, id string) {
	d, err := root.Open(dir)
	if err != nil {
		return
	}
	names, _ := d.Readdirnames(-1)
	_ = d.Close()
	for _, n := range names {
		if n != keep && strings.HasSuffix(n, "-"+id+".md") && !strings.HasPrefix(n, ".") {
			_ = root.Remove(dir + "/" + n)
		}
	}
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
	field("Archived", at.UTC().Format(historyArchivedFormat))
	field("Session", id)
	if r := strings.TrimSpace(h.Recap); r != "" {
		_, _ = fmt.Fprintf(w, "\n## Recap\n\n%s\n", r)
	}
	_, _ = io.WriteString(w, "\n## Thread\n")
}

// historyHead is what the index shows of a history file, each text on one line; the zero value is a file without a
// readable head.
type historyHead struct {
	title, branch, recap string
	archived             time.Time
}

// historyHeadOf reads the head of the file name in hist. The directory is the agent's: no link is followed, a pipe
// does not block, and only a regular file with one link is read.
func historyHeadOf(hist *os.Root, name string) historyHead {
	f, err := openLeafNoFollow(hist, name, os.O_RDONLY|syscall.O_NONBLOCK)
	if err != nil {
		return historyHead{}
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return historyHead{}
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && st.Nlink > 1 {
		return historyHead{}
	}
	return readHistoryHead(f)
}

// readHistoryHead is writeHistoryHead's counterpart: it reads up to the thread heading.
func readHistoryHead(r io.Reader) historyHead {
	br := bufio.NewReader(io.LimitReader(r, historyHeadReadBytes))
	var h historyHead
	first, _ := headLine(br)
	title, ok := strings.CutPrefix(first, "# ")
	if !ok {
		return h
	}
	h.title = oneLine(title)
	var recap strings.Builder
	inRecap := false
	for recap.Len() <= historyHeadKeepBytes {
		line, ok := headLine(br)
		if !ok || line == "## Thread" {
			break
		}
		if inRecap {
			if line = oneLine(line); line != "" {
				recap.WriteString(line + " ")
			}
			continue
		}
		if line == "## Recap" {
			inRecap = true
		} else if v, ok := strings.CutPrefix(line, "- Branch: "); ok {
			h.branch = oneLine(v)
		} else if v, ok := strings.CutPrefix(line, "- Archived: "); ok {
			h.archived, _ = time.Parse(historyArchivedFormat, strings.TrimSpace(v))
		}
	}
	h.recap = strings.TrimSpace(recap.String())
	if cut := historyRecapMaxBytes; len(h.recap) > cut {
		for cut > 0 && !utf8.RuneStart(h.recap[cut]) {
			cut--
		}
		h.recap = h.recap[:cut] + "…"
	}
	return h
}

// headLine is r's next line, of any length, its first historyHeadKeepBytes kept; false at the end.
func headLine(r *bufio.Reader) (string, bool) {
	var b []byte
	read := false
	for {
		part, more, err := r.ReadLine()
		if err != nil && !read {
			return "", false
		}
		read = true
		b = append(b, part[:min(len(part), historyHeadKeepBytes-len(b))]...)
		if err != nil || !more {
			return strings.ToValidUTF8(string(b), ""), true
		}
	}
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
	entry = clipEntry(entry, half)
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

// clipEntry keeps an entry over limit bytes by its start and its end, so one huge text is cut instead of lost whole;
// the cut falls on rune boundaries.
func clipEntry(entry string, limit int) string {
	const mark = "\n\n_… cut …_\n\n"
	if len(entry) <= limit || limit <= 2*len(mark) {
		return entry
	}
	keep := (limit - len(mark)) / 2
	head, tail := keep, len(entry)-keep
	for head > 0 && !utf8.RuneStart(entry[head]) {
		head--
	}
	for tail < len(entry) && !utf8.RuneStart(entry[tail]) {
		tail++
	}
	return entry[:head] + mark + entry[tail:]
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
		case event.KindPlanResolved:
			var d event.PlanResolved
			if json.Unmarshal(e.Data, &d) != nil || d.Decision == event.PlanDecisionExpired || d.Decision == "" {
				continue
			}
			entry := fmt.Sprintf("\n### Plan %s, %s UTC\n", d.Decision, at)
			if fb := strings.TrimSpace(d.Feedback); fb != "" {
				entry += "\n" + fb + "\n"
			}
			t.add(entry)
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

// messageFrom names who sent a message.user; another session by its id too, which ends its own history file's name.
func messageFrom(d event.UserMessage) string {
	from := "Owner"
	switch d.Origin {
	case event.MessageOriginParentSession:
		from = "From the session that started this one"
	case event.MessageOriginChildReport:
		from = "Report of a started session"
	case event.MessageOriginPeerSession:
		from = "From another session"
	case event.MessageOriginHandoff:
		from = "Handed over from session"
	case event.MessageOriginChat:
		from = "From the Flow chat"
	case event.MessageOriginPlanReply:
		return "Flow, on the owner's answer to the plan" // Flow's line behind a plan answered after its turn ended
	case event.MessageOriginQuestionReply:
		return "Flow, on the owner's answer to the question" // the same for a question answered then
	default:
		return from
	}
	if s := oneLine(d.FromSession); s != "" {
		from += " " + s
	}
	return from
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
