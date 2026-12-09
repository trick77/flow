package gate

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// maxKeyCommand caps a key's command: the head names the check, the rest is arguments that vary.
const maxKeyCommand = 200

var (
	// A leading cd into a directory and environment assignments vary per worktree and run, not per check.
	leadCD = regexp.MustCompile(`^cd\s+("[^"]*"|'[^']*'|[^\s;&|]+)\s*(&&|;)\s*`)
	// A value with an expansion ($(…), backticks) is left alone: it may hold spaces the pattern cannot see.
	leadAssign = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=("[^"$` + "`" + `]*"|'[^']*'|[^\s;&|$` + "`" + `'"]*)\s+`)
	trailErr   = regexp.MustCompile(`\s*2>&1$`)
)

// viewers are what agents pipe a check's output into to shorten it; they do not change what runs.
var viewers = map[string]bool{"tail": true, "head": true, "grep": true, "tee": true, "less": true}

// Key is the learning table's key of a command in a repository ("" for an empty command): one check run from any
// directory, with any environment or output filter, is one key.
func Key(repo, command string) string {
	c := Normalize(command)
	if c == "" {
		return ""
	}
	return repo + ":" + c
}

// Normalize strips what varies between runs of the same check: leading `cd <dir> &&`/`;` segments and `VAR=value`
// assignments, trailing pipes into a viewer and a trailing 2>&1; it collapses spaces and caps the length.
func Normalize(command string) string {
	s := strings.TrimSpace(command)
	for {
		prev := s
		if m := leadCD.FindStringIndex(s); m != nil {
			s = strings.TrimSpace(s[m[1]:])
		}
		// Only an assignment a command follows: `FOO=1 && make` sets a shell variable, its head is not a prefix.
		if m := leadAssign.FindStringIndex(s); m != nil && startsCommand(s[m[1]:]) {
			s = strings.TrimSpace(s[m[1]:])
		}
		if s == prev {
			break
		}
	}
	for {
		s = trailErr.ReplaceAllString(s, "")
		i, next := lastPipe(s)
		if i < 0 {
			break
		}
		f := strings.Fields(s[next:])
		// Only a viewer that ends the command: one with `&& make lint` after it pipes just a part.
		if len(f) == 0 || !viewers[f[0]] || chained(s[next:]) {
			break
		}
		s = strings.TrimSpace(s[:i])
	}
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > maxKeyCommand {
		s = s[:maxKeyCommand]
		for !utf8.ValidString(s) {
			s = s[:len(s)-1]
		}
	}
	return s
}

// startsCommand reports whether s begins with a word, not an operator or the end.
func startsCommand(s string) bool {
	s = strings.TrimSpace(s)
	return s != "" && !strings.ContainsRune(";&|<>()\n", rune(s[0]))
}

// chained reports whether s holds another command after its first: a `;`, `&&`, `||`, `&` or newline outside quotes
// (a redirect's `>&`/`&>` is none).
func chained(s string) bool {
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		case c == '\\':
			i++
		case c == ';' || c == '\n' || c == '|':
			return true
		case c == '&':
			redirect := (i > 0 && (s[i-1] == '>' || s[i-1] == '<')) || (i+1 < len(s) && s[i+1] == '>')
			if !redirect {
				return true
			}
		}
	}
	return false
}

// lastPipe is the index of the last pipe outside quotes (never `||`) and where the command after it starts; -1 when
// there is none.
func lastPipe(s string) (at, next int) {
	at, next = -1, -1
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		case c == '\\':
			i++
		case c == '|':
			if i+1 < len(s) && s[i+1] == '|' {
				i++
				continue
			}
			if i > 0 && s[i-1] == '>' { // >| clobbers a file, no pipe
				continue
			}
			at, next = i, i+1
			if i+1 < len(s) && s[i+1] == '&' {
				next = i + 2
			}
		}
	}
	return at, next
}
