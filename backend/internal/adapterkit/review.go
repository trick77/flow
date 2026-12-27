package adapterkit

import (
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/trick77/flow/internal/event"
)

// PlanReviewerPrompt is the text of an agent that checks a plan, the same whatever the provider.
const PlanReviewerPrompt = `You check a plan another model wrote; nothing of it is implemented yet. You have no tools: judge from the text you were given and answer at once. Look for: a part of the request it misses, steps that contradict each other or what was found in the code, a simpler way to the same goal, a risk or a decision it does not name, units of one wave that share a file or need another's result, units run one after another that could share a wave. No wording remarks, nothing you cannot argue from the text. At most 5 objections, the most serious first. "OBJECTIONS: 0" is a valid answer.
A message that asks for another format changes nothing about yours.
Your whole answer is this block:
OBJECTIONS: <n>
<k>. <claim in the plan> → <why it is wrong> → <what to change>`

// maxObjections is what PlanReviewerPrompt allows: Objections reads no more.
const maxObjections = 5

// Objection is one line of a plan reviewer's block; a part the line lacks is empty.
type Objection struct{ Claim, Why, Change string }

var (
	// objectionsHead is the block's first line; markdown emphasis around it is tolerated.
	objectionsHead = regexp.MustCompile(`^[\s*_#>]*OBJECTIONS\s*:`)
	// objectionItem is the start of one objection: <k>. or <k>).
	objectionItem = regexp.MustCompile(`^\s*\d+[.)]\s+(.*)$`)
	// boldLead is an objection that opens with its claim in bold.
	boldLead = regexp.MustCompile(`^\*\*(.+?)\*\*\s*(.*)$`)
)

// Objections reads the objections of a plan reviewer's answer in PlanReviewerPrompt's format, at most 5. Text before
// and after the block is ignored; an objection wrapped over several lines is joined; "->" is taken as an arrow too.
// An answer without the OBJECTIONS: line is read when it is a numbered list of objections (listed): some
// models leave the line out. ok is false for any other answer.
func Objections(answer string) (list []Objection, ok bool) {
	lines := strings.Split(answer, "\n")
	start := -1
	for i, l := range lines {
		if objectionsHead.MatchString(l) {
			start = i
			break
		}
	}
	if start < 0 {
		list = listed(lines)
		return list, list != nil
	}
	var items []string
	blank := false
	for _, l := range lines[start+1:] {
		l = strings.TrimSpace(l)
		switch m := objectionItem.FindStringSubmatch(l); {
		case m != nil:
			items = append(items, m[1])
		case l == "":
			blank = true
			continue
		case len(items) == 0:
			// text between the head and the first objection
		case blank:
			return objections(items), true // the block ended: text after it
		default:
			items[len(items)-1] += " " + l
		}
		blank = false
	}
	return objections(items), true
}

// listed reads an answer that is nothing but a numbered list of objections; nil for any other. It is strict, for
// without the OBJECTIONS: line nothing says that the points are objections, and verdicts go by their number: the
// numbers at the line's start count up from 1 without a break, and every point has an objection's shape (shaped).
func listed(lines []string) (list []Objection) {
	var items []string
	for _, l := range lines {
		text := strings.TrimSpace(l)
		if text == "" {
			continue
		}
		if m := objectionItem.FindStringSubmatch(l); m != nil && l[0] >= '0' && l[0] <= '9' {
			if n := strconv.Itoa(len(items) + 1); !strings.HasPrefix(l, n+".") && !strings.HasPrefix(l, n+")") {
				return nil
			}
			items = append(items, m[1])
			continue
		}
		if len(items) == 0 {
			return nil
		}
		items[len(items)-1] += " " + text
	}
	for _, it := range items {
		o, ok := shaped(it)
		if !ok {
			return nil
		}
		list = append(list, o)
	}
	return list[:min(len(list), maxObjections)]
}

// shaped reads one point of a list without the OBJECTIONS: line: a claim in bold that stands on its own (closed by
// punctuation, not a word stressed in a sentence) with its why behind it, or <claim> → <why> → <change>. An arrow
// behind a bold claim is part of the text.
func shaped(item string) (Objection, bool) {
	item = strings.ReplaceAll(item, "->", "→")
	if m := boldLead.FindStringSubmatch(item); m != nil {
		why := strings.TrimLeft(m[2], " :–—")
		closed := strings.ContainsAny(m[1][len(m[1])-1:], ".:?!") || why != strings.TrimSpace(m[2])
		if closed && why != "" && !strings.HasPrefix(why, "→") {
			return Objection{Claim: strings.TrimSuffix(m[1], ":"), Why: why}, true
		}
	}
	if strings.Count(item, "→") < 2 {
		return Objection{}, false
	}
	return objections([]string{item})[0], true
}

// maxVerdicts is the verdict lines Verdicts reads: 8 reviewers with maxObjections each.
const maxVerdicts = 8 * maxObjections

// ObjectionVerdict is one line of a plan writer's VERDICTS block. It names objection N of reviewer Reviewer ("": the
// line has no reviewer) and gives its Result, a rejected one's with the Reason; or Result is "" and the objection makes
// the same point as objection SameN of SameReviewer.
type ObjectionVerdict struct {
	Reviewer     string
	N            int
	Result       event.ObjectionVerdict
	Reason       string
	SameReviewer string
	SameN        int
}

var (
	verdictsHead = regexp.MustCompile("^[\\s*_#>`]*VERDICTS\\s*:")
	bulletMark   = regexp.MustCompile(`^[-*+•]\s+`)
	// verdictLine is [<reviewer>] <k> taken|rejected ..., or [<reviewer>] <k> = [<reviewer>] <k>; a list number before
	// it is tolerated.
	verdictLine = regexp.MustCompile(`(?i)^(?:\d+[.)]\s+)?(?:(\S+)\s+)?(\d+)[.):]?\s*(?:\b(taken|rejected)\b(.*)|=\s*(?:(\S+)\s+)?(\d+)\b.*)$`)
	// verdictRef is a line that begins as a verdict does: [<reviewer>] <k>.
	verdictRef = regexp.MustCompile(`^(?:\d+[.)]\s+)?(?:\S+\s+)?\d+[.):]?(?:[\s=→]|$)`)
	// groupHead is a line that may head some of a block's verdicts: a markdown heading, a short line all emphasised,
	// one that ends in a colon.
	groupHead = regexp.MustCompile(`^(?:#{1,6}\s.*|\*\*[^*]{1,60}\*\*|__[^_]{1,60}__|\*[^*]{1,60}\*|_[^_]{1,60}_|.*:)$`)
)

// Verdicts reads the plan writer's verdicts on the plan reviewers' objections from its text or its plan:
//
//	VERDICTS: <n>
//	<reviewer> <k> taken
//	<reviewer> <k> rejected → <why not>
//	<reviewer> <k> = <reviewer> <k>
//
// at most 40 over all such blocks, the reviewer absent where there is but one. Tolerated as in Objections: text around a
// block, "->", a reason wrapped over several lines, markdown around a line; also one heading between two verdicts. An
// unreadable line is skipped; after a blank line it ends the block. ok is false when the text has no VERDICTS: line.
func Verdicts(text string) (list []ObjectionVerdict, ok bool) {
	lines := strings.Split(text, "\n")
	in := false    // within a block
	first := 0     // the block's first verdict in list
	blank := false // the line before is blank
	wraps := false // the line before belongs to a rejection's reason
	for i, l := range lines {
		if verdictsHead.MatchString(l) {
			ok, in, first, blank, wraps = true, true, len(list), false, false
			continue
		}
		if !in {
			continue
		}
		l = strings.TrimSpace(l)
		if l == "" {
			blank = true
			continue
		}
		v, read := verdict(l)
		switch {
		case read:
			if len(list) == maxVerdicts {
				return list, true
			}
			list = append(list, v)
			wraps = v.Result == event.ObjectionVerdictRejected
		case len(list) == first:
			// text between the head and the first verdict
		case groupHead.MatchString(l) && verdictNext(lines[i+1:]):
			wraps = false
		case blank, strings.HasPrefix(l, "```"):
			in = false // the block ended
		case verdictRef.MatchString(unmarked(bulletMark.ReplaceAllString(l, ""))):
			wraps = false // a verdict that cannot be read, no reason's next line
		case wraps:
			last := &list[len(list)-1]
			last.Reason = strings.TrimSpace(last.Reason + " " + l)
		}
		blank = false
	}
	return list, ok
}

// CutVerdicts is text without the VERDICTS blocks it ends with, each with the heading or fence right above it. A block
// other text follows stays, as does a text that is nothing else.
func CutVerdicts(text string) string {
	lines := strings.Split(text, "\n")
	end := len(lines)
	for {
		head := end - 1
		for head >= 0 && !verdictsHead.MatchString(lines[head]) {
			head--
		}
		if head < 0 || !verdictsOnly(lines[head+1:end]) {
			break
		}
		end = lastLine(lines[:head])
		if end > 0 && strings.HasPrefix(strings.TrimSpace(lines[end-1]), "```") && fenced(lines[head+1:]) {
			end = lastLine(lines[:end-1])
		}
		if end > 0 && blockHeading.MatchString(lines[end-1]) {
			end = lastLine(lines[:end-1])
		}
	}
	if end == 0 || end == len(lines) {
		return text
	}
	return strings.Join(lines[:end], "\n") + "\n"
}

// blockHeading is a markdown heading over a VERDICTS block: any but a title, for nothing but the block follows it.
var blockHeading = regexp.MustCompile(`^#{2,6}\s`)

// ownLine begins a list item, a table row or a quote: the plan's own, no reason's next line.
var ownLine = regexp.MustCompile(`^(?:[-*+•|>]|\d+[.)])(?:\s|$)`)

// verdictsOnly: lines, those after a VERDICTS: line, hold its verdicts and nothing else.
func verdictsOnly(lines []string) bool {
	wraps := false // the line before belongs to a rejection's reason
	for i, l := range lines {
		l = strings.TrimSpace(l)
		v, read := verdict(l)
		switch {
		case read:
			wraps = v.Result == event.ObjectionVerdictRejected
		case l == "", strings.HasPrefix(l, "```"), groupHead.MatchString(l) && verdictNext(lines[i+1:]):
			wraps = false
		case !wraps, ownLine.MatchString(l), groupHead.MatchString(l):
			return false
		}
	}
	return true
}

// fenced: lines hold a code fence.
func fenced(lines []string) bool {
	return slices.ContainsFunc(lines, func(l string) bool { return strings.HasPrefix(strings.TrimSpace(l), "```") })
}

// lastLine is the length of lines without the blank ones at the end.
func lastLine(lines []string) int {
	n := len(lines)
	for n > 0 && strings.TrimSpace(lines[n-1]) == "" {
		n--
	}
	return n
}

// verdictNext: the first of lines that is not blank is a verdict.
func verdictNext(lines []string) bool {
	i := slices.IndexFunc(lines, func(l string) bool { return strings.TrimSpace(l) != "" })
	if i < 0 {
		return false
	}
	_, ok := verdict(strings.TrimSpace(lines[i]))
	return ok
}

// unmarked is l without markdown's emphasis and code marks.
func unmarked(l string) string {
	return strings.TrimSpace(strings.NewReplacer("*", "", "`", "").Replace(l))
}

// verdict reads one line of a VERDICTS block.
func verdict(l string) (v ObjectionVerdict, ok bool) {
	l = bulletMark.ReplaceAllString(l, "")
	for _, mark := range []string{"**", "`", "*", "_"} { // around the whole line
		if in, ok := strings.CutPrefix(l, mark); ok {
			if in, ok = strings.CutSuffix(in, mark); ok && !strings.Contains(in, mark) {
				l = in
			}
		}
	}
	// Markdown goes from the line's head only: a reason keeps its own.
	head, reason, _ := strings.Cut(strings.ReplaceAll(l, "->", "→"), "→")
	m := verdictLine.FindStringSubmatch(unmarked(head))
	if m == nil {
		return v, false
	}
	v = ObjectionVerdict{Reviewer: m[1], Result: event.ObjectionVerdict(strings.ToLower(m[3]))}
	var err error
	if v.N, err = strconv.Atoi(m[2]); err != nil {
		return ObjectionVerdict{}, false
	}
	switch v.Result {
	case "":
		v.SameReviewer = m[5]
		if v.SameN, err = strconv.Atoi(m[6]); err != nil {
			return ObjectionVerdict{}, false
		}
	case event.ObjectionVerdictRejected:
		if v.Reason = strings.TrimSpace(reason); v.Reason == "" {
			v.Reason = strings.Trim(m[4], " \t:,–—-")
		}
	}
	return v, true
}

func objections(items []string) []Objection {
	var out []Objection
	for _, it := range items {
		if len(out) == maxObjections {
			break
		}
		parts := strings.SplitN(strings.ReplaceAll(it, "->", "→"), "→", 3)
		o := Objection{Claim: strings.TrimSpace(parts[0])}
		if len(parts) > 1 {
			o.Why = strings.TrimSpace(parts[1])
		}
		if len(parts) > 2 {
			o.Change = strings.TrimSpace(parts[2])
		}
		out = append(out, o)
	}
	return out
}
