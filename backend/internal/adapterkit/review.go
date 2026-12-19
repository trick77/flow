package adapterkit

import (
	"regexp"
	"strings"
)

// PlanReviewerPrompt is the text of an agent that checks a plan, the same whatever the provider.
const PlanReviewerPrompt = `You check a plan another model wrote; nothing of it is implemented yet. You have no tools: judge from the text you were given and answer at once. Look for: a part of the request it misses, steps that contradict each other or what was found in the code, a simpler way to the same goal, a risk or a decision it does not name, units of one wave that share a file or need another's result, units run one after another that could share a wave. No wording remarks, nothing you cannot argue from the text. At most 5 objections, the most serious first. "OBJECTIONS: 0" is a valid answer.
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
)

// Objections reads the objections of a plan reviewer's answer in PlanReviewerPrompt's format, at most 5. Text before
// and after the block is ignored; an objection wrapped over several lines is joined; "->" is taken as an arrow too.
// ok is false when the answer has no OBJECTIONS: line.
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
		return nil, false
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
