package decisions

import (
	"regexp"
	"strings"
)

var (
	blankLine = regexp.MustCompile(`\n[ \t]*\n`)
	// blockLine starts a list item, a heading (no "#515 is green"), a table row, a quote or a code fence, or is
	// indented: a list item's later paragraph or code.
	blockLine = regexp.MustCompile("^(?:[-*+•] |\\d+[.)] |#{1,6}\\s|\\||>|```|~~~|\t| {2,})")
	// titleLine is a heading, or nothing but bold text, a colon or not: the way agents write a section's title.
	titleLine = regexp.MustCompile(`^(?:#{1,6}\s.*|\*\*[^*]+\*\*:?|__[^_]+__:?)$`)
	// reportTitle is the title of a section of a finished task's report (wrapUpRules in host/claude) or of what is left
	// after it, the whole of it: a question under another title ("Next step"), or below a bold sentence ("PR #5 is
	// still open"), is the reply's own.
	reportTitle = regexp.MustCompile(`(?i)^(?:what(?:'s|’s| is) |was )?(?:still |noch )?(?:open|offene?[nrs]?|left|` +
		`leftovers?|remaining|follow-?ups?|to-?dos?|later|pending|missing|fehlt|später|ausstehend|rest|restpunkte|` +
		`decisions|entscheide|state|stand|release notes)` +
		`(?: (?:points?|items?|questions?|ends|work|tasks?|punkte?|fragen?|aufgaben|ist))?(?: \([^)]*\))?$`)
	// inert is what may hold a question mark that asks nothing: inline code and addresses.
	inert = regexp.MustCompile("`[^`]*`|https?://[^\\s)>]+")
)

// closingQuestion reports whether a reply ends by asking: its last paragraph is plain prose, stands right below no
// title of a report's section and holds a question mark. A finished task's report ends with a list of what is left, almost never
// empty, and an item put as a question is still a leftover: whatever its wording or language, a list calls nobody.
// Decided here and not by the model, which read such an item as a question to the owner.
func closingQuestion(reply string) bool {
	reply = strings.TrimSpace(strings.ReplaceAll(reply, "\r\n", "\n"))
	parts := blankLine.Split(reply, -1)
	last := strings.Split(parts[len(parts)-1], "\n")
	for _, l := range last {
		if blockLine.MatchString(l) {
			return false
		}
	}
	// Text right below a title is that section's, an "Open" one's say, and no closing word.
	if len(last) > 1 && title(last[0]) || len(parts) > 1 && title(parts[len(parts)-2]) {
		return false
	}
	return strings.ContainsAny(inert.ReplaceAllString(strings.Join(last, "\n"), ""), "?？")
}

// title reports whether a paragraph is the title of a report's section alone.
func title(p string) bool {
	p = strings.TrimSpace(p)
	return !strings.Contains(p, "\n") && titleLine.MatchString(p) && reportTitle.MatchString(strings.Trim(p, "#*_: \t"))
}
