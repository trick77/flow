package adapterkit

import (
	"regexp"
	"strings"
)

// AcceptancePrompt is the text of an agent that checks what was built against the approved spec.
const AcceptancePrompt = `You check whether what was built is what the owner approved. You get the path of the approved spec and, per repository, a worktree and its range <base>...HEAD. You did not see the work: judge from the spec, the diff and the code, never from a claim in the brief, a commit message or a comment.

- Read the spec whole, then the diff (git -C <worktree> diff <base>...HEAD). Follow each acceptance criterion (AC-<n>) to the code that does it and to the test or place its check names.
- Change nothing: no file, no git write. Start no tests, builds or servers: read the test and say what it covers; the push gate runs it.
- met: you saw the code do it. not_met: missing, partial or wrong. changed: done, but another way than the spec says (a correction of the owner quoted in the brief counts as the spec). not_checked: cannot be told from the code; say what would tell it.
- Extras: behaviour the spec does not ask for. Not tests, refactoring or docs the work needs. At most 5. None is a valid answer.
- No code review, no style remarks, no advice.

Your whole answer is this block, one line per criterion of the spec with its number, in its order:
ACCEPTANCE: <number of criteria>
AC-<n> <met|not_met|changed|not_checked> → <one short sentence for the owner: what you found> → <the one best proof: file:line, its path from the worktree, or a test's name>
EXTRAS: <number>
<k>. <what> → <file:line>`

// Bounds of what is read of a spec's criteria and of an acceptance answer.
const (
	maxCriteria = 20
	maxExtras   = 5
)

// Criterion is one acceptance criterion of a spec: its number as written (AC-3) and its text.
type Criterion struct{ ID, Text string }

// Verdict is an acceptance answer's line for a criterion; Result is one of the prompt's words.
type Verdict struct{ ID, Result, Note, Evidence string }

// Extra is something built the spec does not ask for.
type Extra struct{ What, Where string }

var (
	criteriaHead = regexp.MustCompile(`(?i)^\s*(#{1,6})\s.*\bacceptance criteria\b`)
	anyHead      = regexp.MustCompile(`^\s*(#{1,6})\s`)
	// criterionItem is a criterion's first line, whatever list mark or emphasis stands around its number.
	criterionItem = regexp.MustCompile(`^[\s>*_+\-\[\]x.\d)]*\bAC-(\d+)\b[*_` + "`" + `]*\s*[:.)\-–—]*\s*[*_]*\s*(.*)$`)
	listMark      = regexp.MustCompile(`^(?:[-*+]|\d+[.)])\s+`)

	acceptanceHead = regexp.MustCompile(`^[\s*_#>` + "`" + `]*ACCEPTANCE\s*:`)
	extrasHead     = regexp.MustCompile(`^[\s*_#>` + "`" + `]*EXTRAS\s*:`)
	verdictItem    = regexp.MustCompile(`^[\s*_>` + "`" + `\-]*AC-(\d+)[\s*_:` + "`" + `\-–—]+(not[_ -]met|not[_ -]checked|met|changed)\b[*_` + "`" + `]*\s*(.*)$`)
)

// AcceptanceCriteria reads the criteria of a spec: the AC-<n> lines of its section headed "Acceptance criteria", a
// wrapped one joined, the first of a repeated number. A section so headed without any is passed over; a "# …" line in
// a code block is no heading. Nil for a spec without such lines.
func AcceptanceCriteria(spec string) []Criterion {
	var out []Criterion
	level := 0 // the section's heading level, 0 outside it
	open, fenced := false, false
	seen := map[string]bool{}
	for _, l := range strings.Split(spec, "\n") {
		if t := strings.TrimSpace(l); strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") {
			open, fenced = false, !fenced
			continue
		}
		if m := anyHead.FindStringSubmatch(l); m != nil && !fenced {
			if level > 0 && len(m[1]) <= level {
				if len(out) > 0 {
					return out
				}
				level = 0
			}
			if h := criteriaHead.FindStringSubmatch(l); level == 0 && h != nil {
				level = len(h[1])
			}
			open = false
			continue
		}
		if level == 0 {
			continue
		}
		if m := criterionItem.FindStringSubmatch(l); m != nil {
			id := "AC-" + m[1]
			open = !seen[id] && len(out) < maxCriteria
			if open {
				seen[id] = true
				out = append(out, Criterion{ID: id, Text: strings.TrimSpace(m[2])})
			}
			continue
		}
		t := listMark.ReplaceAllString(strings.TrimSpace(l), "")
		if t == "" {
			open = false
			continue
		}
		if open {
			c := &out[len(out)-1]
			c.Text = strings.TrimSpace(c.Text + " " + t)
		}
	}
	return out
}

// Acceptance reads an answer in AcceptancePrompt's format: its verdicts and extras. Text around the block is ignored, a
// wrapped line joined, "->" taken as an arrow. ok is false when the answer has no ACCEPTANCE: line or no verdict.
func Acceptance(answer string) (list []Verdict, extras []Extra, ok bool) {
	var verdicts, more []string // each "<rest of the line>", wrapped lines joined
	const (
		before = iota
		inVerdicts
		inExtras
	)
	at, open := before, false
	for _, l := range strings.Split(answer, "\n") {
		t := strings.TrimSpace(l)
		switch {
		case acceptanceHead.MatchString(l):
			// The last block counts: an answer may quote the format first.
			at, open, list, verdicts, more = inVerdicts, false, nil, nil, nil
			continue
		case at == before:
			continue
		case extrasHead.MatchString(l):
			at, open = inExtras, false
			continue
		case t == "" || strings.HasPrefix(t, "```"):
			open = false
			continue
		}
		if at == inVerdicts {
			if m := verdictItem.FindStringSubmatch(l); m != nil {
				open = len(list) < maxCriteria
				if open {
					list = append(list, Verdict{ID: "AC-" + m[1],
						Result: strings.NewReplacer(" ", "_", "-", "_").Replace(m[2])})
					verdicts = append(verdicts, m[3])
				}
			} else if criterionItem.MatchString(l) {
				open = false // a criterion without a readable verdict: no part of the one before
			} else if open {
				verdicts[len(verdicts)-1] += " " + t
			}
			continue
		}
		if m := objectionItem.FindStringSubmatch(l); m != nil {
			open = len(more) < maxExtras
			if open {
				more = append(more, m[1])
			}
		} else if open {
			more[len(more)-1] += " " + t
		}
	}
	for i, v := range verdicts {
		list[i].Note, list[i].Evidence = lastArrow(strings.TrimLeft(strings.TrimSpace(v), "→-> "))
	}
	for _, e := range more {
		what, where := lastArrow(e)
		extras = append(extras, Extra{What: what, Where: where})
	}
	return list, extras, len(list) > 0
}

// lastArrow splits s at its last arrow: the proof stands last, and the words before it may hold arrows of their own.
// Without one all of it is words.
func lastArrow(s string) (words, proof string) {
	at, n := strings.LastIndex(s, "→"), len("→")
	if i := strings.LastIndex(s, "->"); i > at {
		at, n = i, len("->")
	}
	if at < 0 {
		return strings.TrimSpace(s), ""
	}
	return strings.TrimSpace(s[:at]), strings.TrimSpace(s[at+n:])
}
