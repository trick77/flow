package course

import (
	"regexp"
	"slices"
	"strings"

	"github.com/trick77/flow/internal/adapterkit"
)

// segments are adapterkit.Segments of a whole command line without its text (withoutText).
func segments(command string) []string { return adapterkit.Segments(withoutText(command)) }

// textHeredoc is a heredoc whose body the shell takes as it stands: its delimiter quoted, a plain word of its own.
var textHeredoc = regexp.MustCompile("^<<(-?)[ \t]*(?:'([\\w.-]+)'|\"([\\w.-]+)\")([ \t\n;&>]|$)")

// plainExpansion is a substitution whose end is where it looks to be: no quote, comment, nested one or separator but a
// pipe in it.
var plainExpansion = regexp.MustCompile("^(?:\\$\\([\\w ./:=+%@,|$-]*\\)|\\$\\{[\\w:./%#*@=+,-]*\\}|`[\\w ./:=+%@,|$-]*`)")

// compound are the words after which a command's input or output may be another's (do cat <<'E' …; done | sh).
var compound = []string{"if", "then", "elif", "else", "while", "until", "for", "do", "case", "select", "function",
	"coproc", "{", "[[", "!", "time"}

// withoutText takes the bodies out of a command line's heredocs that are text for sure: written or printed by a plain
// cat or tee, or a git commit's message (-m "$(cat <<'EOF' … EOF)"); and a commit's message out of its quotes (-m "…").
// Their lines are no commands, though Segments, which knows no quotes on purpose, reads them as such. It is for a whole
// command line: a piece of one no longer shows who reads the heredoc. With anything in it this does not follow (an unquoted delimiter, a subshell, a compound
// command, a pipe behind the heredoc or the commit, a quote left open) the line stays whole, so in doubt a command is seen that is
// none, never the other way round. One hole is taken: a script written and run in one line passes, as any script does.
func withoutText(command string) string {
	if !strings.Contains(command, "<<") && !strings.Contains(command, "commit") {
		return command
	}
	var out strings.Builder
	kept := 0               // the command up to here is in out, or was taken out
	from, to := -1, -1      // the body behind the current line, from -1: none
	start, word := 0, false // where the simple command at i begins; i is inside a word
	for i := 0; i < len(command); {
		if i == start {
			if strings.HasPrefix(command[i:], "\\\n") {
				i += 2
				start = i
				continue
			}
			if w := leadWord(command[i:]); slices.Contains(compound, w) || strings.HasSuffix(w, "\\") {
				return command
			}
		}
		end := i + 1
		switch c := command[i]; {
		case c == '\n' && i+1 == from:
			out.WriteString(command[kept:from])
			kept = to
			// Behind the delimiter's line, which is no command either.
			end = len(command)
			if j := strings.IndexByte(command[to:], '\n'); j >= 0 {
				end = to + j + 1
			}
			start, word, from = end, false, -1
		case (c == '&' || c == '|') && i > 0 && (command[i-1] == '>' || command[i-1] == '<'),
			c == '&' && strings.HasPrefix(command[i+1:], ">"):
			word = false // of a redirection: >&, >|, &>
		case c == '\n' || c == ';' || c == '&' || c == '|':
			start, word = end, false
		case c == ' ' || c == '\t':
			if start == i {
				start = end
			}
			word = false
		case c == '#' && !word:
			end = len(command)
			if j := strings.IndexByte(command[i:], '\n'); j >= 0 {
				end = i + j
			}
		case strings.HasPrefix(command[i:], "<<<"):
			end, word = i+3, false
		case strings.HasPrefix(command[i:], "<<"):
			if from, to, end = textBody(command, start, i); from < 0 {
				return command
			}
			word = true
		case c == '"' || c == '\'':
			if f, t, e := messageBody(command, start, i); f >= 0 {
				out.WriteString(command[kept:f])
				kept, end = t, e
			} else if e := quotedMessage(command, start, i, word); e >= 0 {
				out.WriteString(command[kept : i+1])
				kept, end = e-1, e
			} else {
				end = tokenEnd(command, i)
			}
			word = true
		case strings.HasPrefix(command[i:], "\\\n"):
			end = i + 2
		default:
			end = tokenEnd(command, i)
			word = c != '<' && c != '>'
		}
		if end < 0 {
			return command
		}
		i = end
	}
	return out.String() + command[kept:]
}

// leadWord is the word s begins with, up to a blank, a separator or a redirection.
func leadWord(s string) string {
	if i := strings.IndexAny(s, " \t\n;&|<>()"); i >= 0 {
		return s[:i]
	}
	return s
}

// tokenEnd is where what begins at i ends: a character, an escaped one, a quoted string, an expansion; -1 for one
// this does not follow.
func tokenEnd(s string, i int) int {
	switch s[i] {
	case '\\':
		return min(i+2, len(s))
	case '\'':
		if j := strings.IndexByte(s[i+1:], '\''); j >= 0 {
			return i + j + 2
		}
		return -1
	case '"':
		for i++; i >= 0 && i < len(s); {
			switch s[i] {
			case '"':
				return i + 1
			case '\\':
				i += 2
			case '$', '`':
				i = expansionEnd(s, i)
			default:
				i++
			}
		}
		return -1
	case '$':
		if strings.HasPrefix(s[i+1:], "'") || strings.HasPrefix(s[i+1:], "\"") {
			return -1
		}
		return expansionEnd(s, i)
	case '`':
		return expansionEnd(s, i)
	case '(', ')':
		return -1
	}
	return i + 1
}

// expansionEnd is where the expansion at i ends, a $ that is none included; -1 for one that is not plainExpansion. A
// case in it is not: its pattern's parenthesis closes nothing.
func expansionEnd(s string, i int) int {
	if m := plainExpansion.FindString(s[i:]); m != "" && !strings.Contains(m, "case") {
		return i + len(m)
	}
	if s[i] == '`' || strings.HasPrefix(s[i+1:], "(") || strings.HasPrefix(s[i+1:], "{") {
		return -1
	}
	return i + 1 // $NAME, $?
}

// textBody is the body of the heredoc at i, in the simple command begun at start, when it is a plain cat's or tee's:
// from its first line to its delimiter's. end is where the heredoc's own words end; from is -1 for another one.
func textBody(s string, start, i int) (from, to, end int) {
	if w := leadWord(s[start:]); w != "cat" && w != "tee" {
		return -1, -1, -1
	}
	m := textHeredoc.FindStringSubmatchIndex(s[i:])
	if m == nil {
		return -1, -1, -1
	}
	end = i + m[8]
	// The rest of its line hands the text to nobody else and goes on in no other line.
	for at := end; ; {
		if at >= len(s) {
			return -1, -1, -1
		}
		if s[at] == '\n' {
			from = at + 1
			break
		}
		next := tokenEnd(s, at)
		if next < 0 || strings.Contains(s[at:next], "\n") || strings.IndexByte("|\\#", s[at]) >= 0 ||
			strings.HasPrefix(s[at:], "<<") {
			return -1, -1, -1
		}
		at = next
	}
	delim := ""
	for _, g := range []int{4, 6} {
		if m[g] >= 0 {
			delim = s[i+m[g] : i+m[g+1]]
		}
	}
	tabs := m[2] < m[3] // <<-
	for to = from; ; {
		line, _, more := strings.Cut(s[to:], "\n")
		if line == delim || tabs && strings.TrimLeft(line, "\t") == delim {
			return from, to, end
		}
		if !more {
			return -1, -1, -1
		}
		to += len(line) + 1
	}
}

// messageBody is the body of the heredoc a git commit takes its message from, its argument "$(cat <<'EOF' … EOF)"
// beginning at i; end is where the argument does, from -1 when it is none.
func messageBody(s string, start, i int) (from, to, end int) {
	const open = `"$(cat `
	if !strings.HasPrefix(s[i:], open+"<<") {
		return -1, -1, -1
	}
	if _, commits := commitArgs(s[start:i]); !commits {
		return -1, -1, -1
	}
	from, to, line := textBody(s, i+len(`"$(`), i+len(open))
	if from < 0 || strings.TrimSpace(s[line:from]) != "" {
		return -1, -1, -1
	}
	// An old bash (3.2, macOS) ends the substitution at the first parenthesis the text closes and did not open.
	depth := 0
	for _, c := range s[from:to] {
		switch c {
		case '(':
			depth++
		case ')':
			if depth--; depth < 0 {
				return -1, -1, -1
			}
		}
	}
	// Behind the delimiter's line the substitution and the argument end: no other command reads the text.
	_, rest, _ := strings.Cut(s[to:], "\n")
	tail := strings.TrimLeft(rest, " \t\n")
	end = len(s) - len(tail) + len(`)"`)
	if !strings.HasPrefix(tail, `)"`) || piped(s, end) {
		return -1, -1, -1
	}
	return from, to, end
}

// piped: the output of the simple command that goes on at i is another's input, or this does not follow it. git commit
// prints its message's subject: in git commit -m "x; gh pr merge 5" | sh the text runs.
func piped(s string, i int) bool {
	for i >= 0 && i < len(s) {
		switch c := s[i]; {
		case c == '\n' || c == ';' || strings.HasPrefix(s[i:], "||"):
			return false
		case (c == '&' || c == '|') && (s[i-1] == '>' || s[i-1] == '<'), strings.HasPrefix(s[i:], "&>"):
			i++ // of a redirection: >&, >|, &>
		case c == '&':
			return false
		case c == '|':
			return true
		default:
			i = tokenEnd(s, i)
		}
	}
	return i < 0
}

// commitArgs are the arguments so far of the git commit a simple command begins with; false when it is another one.
func commitArgs(s string) ([]string, bool) {
	w := commandWords(adapterkit.SkipPrefix(adapterkit.JoinLines(s)))
	if len(w) < 2 || w[0] != "git" {
		return nil, false
	}
	return gitArgs(w[1:], "commit")
}

// messageFlag is a git commit's flag whose value, the next word, is the message (-m, -qm, --message); attachedFlag
// one with the value in its own word (-m"…", --message="…").
var (
	messageFlag  = regexp.MustCompile("^(?:-[a-zA-Z]*m|--message)$")
	attachedFlag = regexp.MustCompile("^(?:-[a-zA-Z]*m|--message=)$")
)

// quotedMessage is where the quoted string at i ends when it is the whole message of a git commit and runs nothing: no
// expansion in it. inWord: it goes on in a word. -1 for any other string.
func quotedMessage(s string, start, i int, inWord bool) int {
	flag := messageFlag
	if inWord {
		flag = attachedFlag
	}
	args, commits := commitArgs(s[start:i])
	if !commits || len(args) == 0 || !flag.MatchString(args[len(args)-1]) {
		return -1
	}
	end := tokenEnd(s, i)
	if end < 0 || end < len(s) && strings.IndexByte(" \t\n;&|", s[end]) < 0 || piped(s, end) {
		return -1
	}
	if s[i] == '\'' {
		return end
	}
	for j := i + 1; j < end-1; j++ {
		switch s[j] {
		case '\\':
			j++
		case '$', '`':
			return -1
		}
	}
	return end
}
