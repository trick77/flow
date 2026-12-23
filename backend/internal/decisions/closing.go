package decisions

import (
	"regexp"
	"strings"
)

var (
	blankLine = regexp.MustCompile(`\n[ \t]*\n`)
	// blockLine starts a list item, a heading, a table row, a quote or a code fence, or is indented: a list item's
	// later paragraph or code.
	blockLine = regexp.MustCompile("^(?:[-*+•] |\\d+[.)] |#|\\||>|```|~~~|\t| {2,})")
	// boldLine is nothing but bold text, a colon or not: the way agents write a section's title.
	boldLine = regexp.MustCompile(`^(?:\*\*[^*]+\*\*|__[^_]+__):?$`)
	// inert is what may hold a question mark that asks nothing: inline code and addresses.
	inert = regexp.MustCompile("`[^`]*`|https?://[^\\s)>]+")
)

// closingQuestion reports whether a reply ends by asking: its last paragraph is plain prose, stands right below no
// section title and holds a question mark. A finished task's report ends with a list of what is left, almost never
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

// title reports whether a paragraph is a section's title alone.
func title(p string) bool {
	p = strings.TrimSpace(p)
	return !strings.Contains(p, "\n") && (strings.HasPrefix(p, "#") || boldLine.MatchString(p))
}
