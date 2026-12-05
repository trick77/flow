// Package gitdiff parses git's diff output into per-file facts: the `--raw` entries of `git diff --raw --numstat -p
// -z` and its numstat pairs become file names and change kinds, its unified patch the hunks (bounded by the limits
// below). The functions do no I/O, and the package sits below both flowd's supervisor and the session host, so each
// runs git for its own worktree and hands the output here.
package gitdiff

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"iter"
	"regexp"
	"strconv"
	"strings"

	"github.com/trick77/flow/internal/apitypes"
)

// Bounds: the files listed, the bytes of the file lists and of the whole patch, the lines kept per file. A file past
// the patch budget or its line cap is listed with its counts and truncated set, without (all) hunks; files past
// MaxFiles are left out and the diff is truncated.
const (
	MaxFiles     = 2000
	MaxListBytes = 4 << 20
	MaxPatch     = 4 << 20
	MaxFileLines = 5000
)

// SplitDiff splits `git diff --raw --numstat -p -z` into the `--name-status -z` form of its raw part, its numstat
// part and its patch. The output is raw entries (":modes shas STATUS\0path\0", a second path for a rename or copy),
// one numstat entry per raw entry, a NUL, then the patch (measured). cut: the output ends inside the lists.
func SplitDiff(b []byte) (names, counts, patch []byte, cut bool) {
	field := func(i int) (string, int, bool) {
		j := bytes.IndexByte(b[i:], 0)
		if j < 0 {
			return "", i, false
		}
		return string(b[i : i+j]), i + j + 1, true
	}
	i, n := 0, 0
	for i < len(b) && b[i] == ':' {
		meta, next, ok := field(i)
		if !ok {
			return names, nil, nil, true
		}
		status := meta[strings.LastIndexByte(meta, ' ')+1:]
		paths := 1
		if status != "" && (status[0] == 'R' || status[0] == 'C') {
			paths = 2
		}
		entry := append([]byte(status), 0)
		for range paths {
			p, nx, ok := field(next)
			if !ok {
				return names, nil, nil, true
			}
			entry, next = append(append(entry, p...), 0), nx
		}
		names, i = append(names, entry...), next
		n++
	}
	start := i
	if n > 0 {
		for e := range Numstat(b[start:]) {
			i = start + e.End
			if e.Partial {
				break
			}
			if n--; n == 0 {
				break
			}
		}
		if n > 0 {
			return names, b[start:i], nil, true
		}
	}
	counts = b[start:i]
	if i < len(b) && b[i] == 0 {
		i++
	}
	return names, counts, b[i:], false
}

// ParseNameStatus reads `git diff --name-status -z`: a status, then one path (two for a rename or copy). sections
// is how many "diff --git" sections each file has in the patch: two for a type change (a file turned symlink, or
// back), which git patches as a deletion and an addition (measured), one otherwise. cut: the output was longer than
// its bound, so the last entries are missing.
func ParseNameStatus(b []byte) ([]apitypes.DiffFile, []int, bool) {
	cut := len(b) > MaxListBytes
	f := bytes.Split(bytes.TrimSuffix(b[:min(len(b), MaxListBytes)], []byte{0}), []byte{0})
	out := []apitypes.DiffFile{}
	var sections []int
	for i := 0; i < len(f) && len(f[i]) > 0; {
		status := string(f[i])
		df := apitypes.DiffFile{Hunks: []apitypes.DiffHunk{}}
		n := 1
		if status[0] == 'T' {
			n = 2
		}
		switch status[0] {
		case 'R', 'C':
			if i+2 >= len(f) {
				return out, sections, true
			}
			df.OldPath, df.Path = string(f[i+1]), string(f[i+2])
			df.Change = apitypes.FileChangeKindRenamed
			if status[0] == 'C' {
				df.Change, df.OldPath = apitypes.FileChangeKindAdded, ""
			}
			i += 3
		default:
			if i+1 >= len(f) {
				return out, sections, true
			}
			df.Path = string(f[i+1])
			df.Change = map[byte]apitypes.FileChangeKind{'A': apitypes.FileChangeKindAdded,
				'D': apitypes.FileChangeKindDeleted}[status[0]]
			if df.Change == "" {
				df.Change = apitypes.FileChangeKindModified
			}
			i += 2
		}
		out = append(out, df)
		sections = append(sections, n)
	}
	return out, sections, cut
}

// NumstatEntry is one entry of `git diff --numstat -z`.
type NumstatEntry struct {
	Added, Removed int
	// Binary: git counted no lines ("-" for both).
	Binary bool
	// Path is the file, the new path of a rename; OldPath is set for a rename only.
	Path, OldPath string
	// End is the offset in the listing just past the last NUL-terminated field of the entry.
	End int
	// Partial: the listing ends inside the entry (a field without its NUL, or a rename's paths missing). It is the
	// last entry yielded.
	Partial bool
}

// Numstat walks `git diff --numstat -z`: "added\tremoved\tpath\0", or "added\tremoved\t\0old\0new\0" for a rename;
// "-" counts are a binary file. A field that is no count line is skipped. The walk reads only as far as it is
// iterated, so a listing followed by a patch costs nothing past the entries taken.
func Numstat(b []byte) iter.Seq[NumstatEntry] {
	return func(yield func(NumstatEntry) bool) {
		// field is the field at i, where the next one starts, and whether a NUL ended it (else it runs to the end).
		field := func(i int) (string, int, bool) {
			if j := bytes.IndexByte(b[i:], 0); j >= 0 {
				return string(b[i : i+j]), i + j + 1, true
			}
			return string(b[i:]), len(b), false
		}
		for i := 0; ; {
			f, next, ok := field(i)
			parts := strings.SplitN(f, "\t", 3)
			if len(parts) != 3 {
				if !ok {
					return
				}
				i = next
				continue
			}
			e := NumstatEntry{Path: parts[2], End: i, Partial: !ok}
			if ok {
				e.End = next
			}
			if parts[0] == "-" && parts[1] == "-" {
				e.Binary = true
			} else {
				e.Added, _ = strconv.Atoi(parts[0])
				e.Removed, _ = strconv.Atoi(parts[1])
			}
			if parts[2] == "" && ok { // a rename: old and new path follow
				var oldOK, newOK bool
				if e.OldPath, next, oldOK = field(next); oldOK {
					e.End = next
					if e.Path, next, newOK = field(next); newOK {
						e.End = next
					}
				}
				e.Partial = !newOK
			}
			if !yield(e) || e.Partial {
				return
			}
			i = next
		}
	}
}

// ApplyNumstat sets added/removed and binary from `git diff --numstat -z` (Numstat), in the same order as the name
// list.
func ApplyNumstat(files []apitypes.DiffFile, b []byte) {
	n := 0
	for e := range Numstat(b[:min(len(b), MaxListBytes)]) {
		if n >= len(files) {
			return
		}
		files[n].Added, files[n].Removed, files[n].Binary = e.Added, e.Removed, e.Binary
		n++
	}
}

// RandomHex is a short random name part for a temporary file.
func RandomHex() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Capped keeps the first max bytes written to it and drops the rest, so a command's output is read bounded and the
// command never blocks on a full pipe.
type Capped struct {
	buf bytes.Buffer
	max int
}

// NewCapped is a Capped that keeps at most max bytes.
func NewCapped(max int) *Capped { return &Capped{max: max} }

func (c *Capped) Write(p []byte) (int, error) {
	if room := c.max - c.buf.Len(); room > 0 {
		c.buf.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

// Bytes is what was kept.
func (c *Capped) Bytes() []byte { return c.buf.Bytes() }

// String is what was kept, as a string.
func (c *Capped) String() string { return c.buf.String() }

var hunkHeader = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

// ApplyPatch fills the hunks from the unified patch, its "diff --git" sections taken in the list's order, sections[i]
// of them for file i. cut: the patch was longer than its bound; the file it ended in and every later one are
// truncated (counts kept, hunks not).
func ApplyPatch(files []apitypes.DiffFile, sections []int, patch []byte, cut bool) {
	if cut {
		patch = patch[:min(len(patch), MaxPatch)]
		if i := bytes.LastIndexByte(patch, '\n'); i >= 0 {
			patch = patch[:i+1] // a line cut midway is no line
		}
	}
	n, left := -1, 0
	var lines int
	var hunk *apitypes.DiffHunk
	for line := range strings.Lines(string(patch)) {
		line = strings.TrimSuffix(line, "\n")
		switch {
		case strings.HasPrefix(line, "diff --git "):
			hunk = nil
			if left--; left <= 0 {
				n++
				lines, left = 0, 1
				if n < len(sections) {
					left = sections[n]
				}
			}
			continue
		case n < 0 || n >= len(files):
			continue
		}
		f := &files[n]
		if m := hunkHeader.FindStringSubmatch(line); m != nil {
			if f.Truncated {
				continue
			}
			files[n].Hunks = append(f.Hunks, apitypes.DiffHunk{Header: line, OldStart: atoi(m[1]), OldLines: count(m[2]),
				NewStart: atoi(m[3]), NewLines: count(m[4]), Lines: []string{}})
			hunk = &files[n].Hunks[len(files[n].Hunks)-1]
			continue
		}
		if hunk == nil || f.Truncated || line == "" || !strings.ContainsRune(" +-\\", rune(line[0])) {
			continue
		}
		if lines >= MaxFileLines {
			f.Truncated = true
			continue
		}
		hunk.Lines = append(hunk.Lines, line)
		lines++
	}
	if cut {
		for i := max(n, 0); i < len(files); i++ {
			if !files[i].Binary {
				files[i].Truncated = true
			}
		}
	}
}

func atoi(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

// count is a hunk header's line count: absent means 1.
func count(s string) int {
	if s == "" {
		return 1
	}
	return atoi(s)
}
