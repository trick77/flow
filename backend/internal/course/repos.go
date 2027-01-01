package course

import (
	"cmp"
	"maps"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/event"
)

// A session may work in more than one repository: its worktrees, and clones it makes below the session directory.
// Gate, merge and release are kept per repository; every other step once for the session. The session's first
// repository (the first worktree's) keeps them in the Fold's own steps, as before there were others; every other
// repository a command pushes, merges or releases in joins the cycle as an other. With no other in the cycle the
// course is exactly what it was with one repository: no repo field anywhere.

// maxClones bounds the clones a fold knows: beyond it a new one is not tracked (its commands count for the first
// repository).
const maxClones = 16

// maxOthers bounds the repositories beside the first one in a cycle: beyond it a command counts for the first.
const maxOthers = 16

// Target is where a command's segment that merges, pushes or releases runs: its directory ("" unknown) and the
// repository gh names by -R/--repo or a pull request's URL ("" none). Unnamed: gh names a repository that cannot be
// read (an expansion, no owner/name), so neither directory nor Repo says where it acts.
type Target struct {
	Dir     string
	Repo    string
	Unnamed bool
}

// TargetOf is the target of the first segment of command for which act holds, the command started in cwd (""
// unknown): cd segments before it move the directory (absolute, or relative to a known one; a target with $, a
// backtick, ~, * or ?, a bare cd and cd - make it unknown), git -C <dir> moves only its own segment, gh -R/--repo
// names the repository. Unknown too behind what moves the target and is not followed (placedIn, placed.target). false
// when no segment acts. Not a shell.
func TargetOf(cwd, command string, act func(seg string) bool) (Target, bool) {
	ts := targetsOf(cwd, command, act, true)
	if len(ts) == 0 {
		return Target{}, false
	}
	return ts[0], true
}

// targetsOf is the target of every segment for which act holds (the first alone with first), in order.
func targetsOf(cwd, command string, act func(seg string) bool, first bool) []Target {
	var out []Target
	for _, st := range segTargets(cwd, command, act, first) {
		out = append(out, st.t)
	}
	return out
}

// segTarget is a segment of a command line and where it acts.
type segTarget struct {
	seg string
	t   Target
}

// segTargets is targetsOf with each target's segment.
func segTargets(cwd, command string, act func(seg string) bool, first bool) []segTarget {
	var out []segTarget
	for _, p := range placedIn(cwd, command) {
		if !act(p.seg) {
			continue
		}
		if out = append(out, segTarget{p.seg, p.target()}); first {
			return out
		}
	}
	if len(out) > 0 {
		return out
	}
	// One the segments cut apart (hidden) acts in a directory nobody can tell.
	for _, seg := range hidden(command) {
		if act(seg) {
			if out = append(out, segTarget{seg: seg}); first {
				return out
			}
		}
	}
	return out
}

// placed is a command of a line and what the commands before it left: the shell's directory ("" unknown), and whether
// one exported GIT_DIR or GH_REPO.
type placed struct {
	piece, seg     string // with and without what stands in front of the command (pieces, segments)
	dir            string
	gitEnv, ghRepo bool
	gitPath        string // the GIT_DIR exported, as written; "" when it is not known
	moves          bool   // it only moves the shell (movesTo), from dir
}

// placedIn are the commands of a line started in cwd ("" unknown), those that only move the shell left out.
func placedIn(cwd, command string) []placed {
	return slices.DeleteFunc(stepsIn(cwd, command), func(p placed) bool { return p.moves })
}

// stepsIn are the commands of a line started in cwd ("" unknown), in order.
// Once a subshell or substitution closes, the directory is the one before it; unknown when a cd in it moved it and
// where it closes is not sure (parenDepths).
func stepsIn(cwd, command string) []placed {
	var out []placed
	p := placed{}
	if path.IsAbs(cwd) {
		p.dir = path.Clean(cwd)
	}
	s := adapterkit.JoinLines(withoutText(command))
	depth, sure := parenDepths(s)
	var before []string // the directory in front of each open parenthesis
	parens := func(from, to int) {
		for i := from; i < to; i++ {
			switch n := len(before) - 1; {
			case depth[i+1] > depth[i]:
				before = append(before, p.dir)
			case depth[i+1] < depth[i]:
				if p.dir != before[n] && i >= sure {
					p.dir = ""
				} else {
					p.dir = before[n]
				}
				before = before[:n]
			}
		}
	}
	take := func(piece, seg string) []shellWord {
		words := shellWords(seg)
		to, moves := movesTo(p.dir, words)
		step := p
		step.piece, step.seg, step.moves = piece, seg, moves
		out = append(out, step)
		if moves {
			p.dir = to
		}
		return words
	}
	read := 0 // up to where the parentheses are followed
	for _, c := range cuts(s) {
		whole, end := s[c[0]:c[1]], c[1]
		at := end - len(adapterkit.SkipPrefix(whole))
		parens(read, at)
		read = end
		for _, piece := range findPieces(whole) {
			words := take(piece, adapterkit.SkipPrefix(piece))
			if len(words) > 0 && words[0].text == "export" {
				vars := texts(words[1:]) // the name alone exports a value set before
				if v, ok := varIn(vars, "GIT_DIR"); ok || slices.Contains(vars, "GIT_DIR") {
					p.gitEnv, p.gitPath = true, v
				}
				p.ghRepo = p.ghRepo || setsVar(vars, "GH_REPO") || slices.Contains(vars, "GH_REPO")
			}
		}
		parens(at, end)
		// A cd a substitution begins with (out=$(cd …) moves the commands up to its end.
		if i := opensIn(depth, at, end); i >= 0 {
			inner := adapterkit.SkipPrefix(s[i+1 : end])
			if _, moves := movesTo("", shellWords(inner)); moves {
				take(inner, inner)
			}
		}
	}
	return out
}

// opensIn is the last parenthesis in from..to still open at to (depth as parenDepths has it); -1 when there is none.
func opensIn(depth []int, from, to int) int {
	for i := to - 1; i >= from; i-- {
		if depth[i+1] == depth[to] && depth[i] == depth[to]-1 {
			return i
		}
	}
	return -1
}

// target is where the command acts. What names another repository in a way not followed makes that unknown: GIT_DIR,
// --git-dir and env -C the directory, GH_REPO the repository gh takes without -R or a URL.
func (p placed) target() Target {
	front, _ := frontAndCommand(p.piece)
	t := Target{Dir: p.dir}
	if envMovesDir(front) {
		t.Dir = ""
	}
	words := shellWords(p.seg)
	if at := len(words) - len(launched(texts(words))); at < len(words) {
		name := path.Base(words[at].text)
		switch name {
		case "git":
			t.Dir = gitDir(t.Dir, words[at+1:])
		case "gh":
			t.Repo, t.Unnamed = ghRepo(words[at+1:])
		}
		if (name == "gh" || name == "flowd") && t.Repo == "" && (p.ghRepo || setsVar(front, "GH_REPO")) {
			t.Unnamed = true
		}
	}
	if p.gitEnv || setsVar(front, "GIT_DIR") {
		t.Dir = ""
	}
	return t
}

// named is the directory the command's words and environment name for its repository, "" when nobody can tell. Unlike
// target it follows env -C, --git-dir and GIT_DIR: here the host only looks for a repository (CommandDirs).
func (p placed) named() string {
	front, _ := frontAndCommand(p.piece)
	dir, repo, set := envDir(p.dir, front), p.gitPath, p.gitEnv
	if v, ok := varIn(front, "GIT_DIR"); ok {
		repo, set = v, true
	}
	words := shellWords(p.seg)
	if at := len(words) - len(launched(texts(words))); at < len(words) && path.Base(words[at].text) == "git" {
		opts := words[at+1:]
		opts = opts[:gitSubAt(texts(opts))]
		dir = gitMoved(dir, opts)
		if v, ok := gitDirOpt(opts); ok {
			repo, set = v, true
		}
	}
	if set {
		return readDir(dir, repo)
	}
	return dir
}

// pushOrMerge reports whether a command merges or pushes, to whatever branch.
func pushOrMerge(seg string) bool {
	if m, merges := Merging(seg, nil); merges || m.Bare {
		return true
	}
	return slices.ContainsFunc(slices.Concat(pieces(seg), hiddenIn(seg)), func(piece string) bool {
		_, w := frontAndCommand(piece)
		if len(w) == 0 || w[0] != "git" {
			return false
		}
		_, pushes := gitArgs(w[1:], "push")
		return pushes
	})
}

// movesTo is the directory a command (its words) moves the shell to from dir; false when it is none that moves it.
// Where pushd and popd lead is not followed: unknown.
func movesTo(dir string, words []shellWord) (string, bool) {
	if len(words) == 0 {
		return "", false
	}
	switch words[0].text {
	case "cd":
		return cdTo(dir, words[1:]), true
	case "pushd", "popd":
		return "", true
	}
	return "", false
}

// setsVar: one of words assigns the variable.
func setsVar(words []string, name string) bool {
	_, ok := varIn(words, name)
	return ok
}

// varIn is the value the last of words that assigns the variable gives it ("" for one appended); false when none does.
func varIn(words []string, name string) (value string, ok bool) {
	for _, w := range words {
		if v, is := strings.CutPrefix(w, name+"="); is {
			value, ok = v, true
		} else if strings.HasPrefix(w, name+"+=") {
			value, ok = "", true
		}
	}
	return value, ok
}

// envDir is the directory an env -C <dir> among the words in front of a command runs it in, dir without one.
func envDir(dir string, front []string) string {
	if !envMovesDir(front) {
		return dir
	}
	to := ""
	for i := slices.IndexFunc(front, func(w string) bool { return path.Base(w) == "env" }) + 1; i < len(front); i++ {
		opt, v, attached := strings.Cut(front[i], "=")
		long := shortens(opt, "--chdir", "--c")
		switch {
		case long && attached:
			to = v
		case (long || front[i] == "-C") && i+1 < len(front):
			i++
			to = front[i]
		case strings.HasPrefix(front[i], "-C"):
			to = front[i][2:]
		}
	}
	return readDir(dir, to)
}

// envMovesDir: the words in front of a command hold an env -C <dir>, which runs it there. sudo's -C is no directory.
func envMovesDir(front []string) bool {
	i := slices.IndexFunc(front, func(w string) bool { return path.Base(w) == "env" })
	return i >= 0 && slices.ContainsFunc(front[i+1:], func(w string) bool {
		opt, _, _ := strings.Cut(w, "=")
		return strings.HasPrefix(w, "-C") || shortens(opt, "--chdir", "--c")
	})
}

// parenDepths is, before each byte of s and at its end, how many parentheses are open: a subshell's or a
// substitution's, not one in quotes or a comment. Up to sure a closing one is where it looks to be: none with one left
// over on either side, else to the first case, heredoc, $'…' or unclosed quote.
func parenDepths(s string) (out []int, sure int) {
	out, sure = make([]int, len(s)+1), len(s)
	if at := caseHead.FindStringIndex(s); at != nil {
		sure = at[0]
	}
	var open []byte // the parentheses and double quotes still open, innermost last
	depth, skip, stray := 0, 0, false
	for i := range len(s) {
		out[i] = depth
		if i < skip {
			continue
		}
		quoted := len(open) > 0 && open[len(open)-1] == '"'
		switch c := s[i]; {
		case c == '\\':
			skip = i + 2
		case c == '"' && quoted:
			open = open[:len(open)-1]
		case c == '"':
			open = append(open, c)
		case c == '(' && (!quoted || i > 0 && s[i-1] == '$'):
			open = append(open, c)
			depth++
		case quoted:
		case c == ')' && depth > 0:
			open = open[:len(open)-1]
			depth--
		case c == ')':
			stray = true
		case c == '\'':
			n := strings.IndexByte(s[i+1:], '\'')
			if skip = i + 2 + n; n < 0 || i > 0 && s[i-1] == '$' { // none closes it: the next byte
				sure = min(sure, i)
			}
		case strings.HasPrefix(s[i:], "<<<"):
			skip = i + 3
		case strings.HasPrefix(s[i:], "<<"):
			sure = min(sure, i)
		case c == '#' && (i == 0 || strings.IndexByte(" \t\n;&|(", s[i-1]) >= 0):
			if skip = len(s); strings.IndexByte(s[i:], '\n') >= 0 {
				skip = i + strings.IndexByte(s[i:], '\n')
			}
		}
	}
	out[len(s)] = depth
	if stray || len(open) > 0 {
		sure = 0
	}
	return out, sure
}

// sawDefault keeps a repository's default branch: its own (defs), and among those a push to any of counts as a merge
// when the fold cannot tell the repository (Defaults).
func (f *Fold) sawDefault(repo, def string) {
	if def == "" {
		return
	}
	if _, ok := f.defs[repo]; repo != "" && (ok || len(f.defs) < maxClones+maxDirs) {
		f.defs[repo] = def
	}
	if !slices.Contains(f.Defaults, def) {
		f.Defaults = append(f.Defaults, def)
	}
}

// merging is Merging with each segment's push judged against the default branch of the repository it runs in;
// one the fold cannot place against every default it knows (a push to any of them merges, today's strict reading).
// cwd is where the command started ("": not known). The command printed nothing: it has not run, or was refused
// (mergingIn takes the output of one that ran). A bare push merges when it takes a default branch along: git names the
// branch (headAt); Bare then says that such a push merges.
// guard: the command has not run yet, so a bare push whose branch nobody can tell counts as one of the default. Of one
// that ran, or was refused, no merge is made up.
func (f *Fold) merging(command, cwd string, guard bool) (Merge, bool) {
	return f.mergingIn(f.git, command, cwd, "", guard)
}

// mergingIn is merging with the branches checked out where git says. output is what the command printed ("": it has not
// run): the branch a push names there goes before the one git has checked out.
func (f *Fold) mergingIn(git []Git, command, cwd, output string, guard bool) (Merge, bool) {
	var m Merge
	hid := hidden(command)
	known := func(name string) bool { return f.knownBranch(git, name) }
	heads := f.headsOf(git, hid, known)
	heads.output, heads.guard = output, guard
	others := false // a merge that is no flowd land
	take := func(seg string, t Target, dirs []string) {
		defs := f.Defaults
		if r, ok := f.repoOfTarget(t); ok && f.defs[r] != "" {
			defs = []string{f.defs[r]}
		}
		sm, _ := Merging(seg, defs)
		if sm.Bare && slices.ContainsFunc(dirs, func(d string) bool { return heads.pushesDefault(d, defs) }) {
			m.Bare, sm.DefaultPush = true, true
		}
		m.PRMerge, m.Auto = m.PRMerge || sm.PRMerge, m.Auto || sm.Auto
		m.DefaultPush, m.NoVerify = m.DefaultPush || sm.DefaultPush, m.NoVerify || sm.NoVerify
		m.Land, others = m.Land || sm.Land, others || !sm.Land && (sm.PRMerge || sm.DefaultPush || sm.NoVerify)
		if m.PR == 0 {
			m.PR = sm.PR
		}
		m.Method = cmp.Or(sm.Method, m.Method)
	}
	places, inner := hiddenPlaces(cwd, command, hid)
	for _, st := range segTargets(cwd, command, func(string) bool { return true }, false) {
		if w := commandWords(st.seg); len(w) > 1 && w[0] == "git" {
			if b := branchAfter(w, known); b != "" {
				heads.on[rootOf(git, st.t.Dir)] = b
			}
		}
		take(st.seg, st.t, append([]string{st.t.Dir}, inner...))
	}
	// Beside a flowd land they count too: a merge among them does not run the gate itself.
	if m.Land || !m.PRMerge && !m.DefaultPush && !m.NoVerify {
		for _, piece := range hiddenIn(withoutText(command)) {
			seg := adapterkit.SkipPrefix(piece)
			dirs := slices.Clone(places)
			for i, d := range dirs {
				dirs[i] = placed{piece: piece, seg: seg, dir: d}.target().Dir
			}
			take(seg, Target{}, dirs)
		}
	}
	// What moves the hooks path may stand outside the push's own segment: only the whole line shows it.
	if whole, _ := Merging(command, nil); whole.NoVerify {
		m.NoVerify, others = true, true
	}
	m.Land = m.Land && !others
	return m, m.PRMerge || m.DefaultPush || m.NoVerify
}

// hiddenPlaces are the directories a command's hidden segments (hid) may run in: which of them holds which segment
// nobody can tell, so a bare push among them counts in each. inner are those only a hidden cd leads to; none without
// such a push, a cd in a substitution moves nothing outside it.
func hiddenPlaces(cwd, command string, hid []string) (places, inner []string) {
	for _, p := range placedIn(cwd, command) {
		if p.gitEnv {
			p.dir = ""
		}
		if !slices.Contains(places, p.dir) {
			places = append(places, p.dir)
		}
	}
	if !slices.ContainsFunc(hid, func(seg string) bool { m, _ := Merging(seg, nil); return m.Bare }) {
		return places, nil
	}
	for _, seg := range hid {
		words := shellWords(seg)
		for _, d := range slices.Clone(places) {
			if to, moves := movesTo(d, words); moves && !slices.Contains(places, to) {
				places, inner = append(places, to), append(inner, to)
			}
		}
	}
	return places, inner
}

// heads tells which branch a bare push of one command sends.
type heads struct {
	git    []Git
	on     map[string]string // by worktree or clone (rootOf), the branch a switch of the command left checked out
	toAny  bool              // a hidden switch went to a default branch, or to one nobody can tell
	output string
	guard  bool
}

func (f *Fold) headsOf(git []Git, hid []string, known func(name string) bool) *heads {
	h := &heads{git: git, on: map[string]string{}}
	for _, seg := range hid {
		if w := commandWords(seg); len(w) > 1 && w[0] == "git" {
			b := branchAfter(w, known)
			h.toAny = h.toAny || b == anyBranch || slices.Contains(f.Defaults, b)
		}
	}
	return h
}

// pushesDefault reports whether a push of the branch checked out in dir sends one of defs.
func (h *heads) pushesDefault(dir string, defs []string) bool {
	if pushed := pushedBranch.FindAllStringSubmatch(h.output, -1); len(pushed) > 0 {
		return slices.ContainsFunc(pushed, func(m []string) bool { return slices.Contains(defs, m[1]) })
	}
	if h.guard && h.toAny {
		return true
	}
	switch b := h.on[rootOf(h.git, dir)]; {
	case b == anyBranch && h.guard:
		return true
	case b != "" && b != anyBranch:
		return slices.Contains(defs, b)
	}
	if g := headAt(h.git, dir); g != nil {
		return slices.Contains(defs, g.Branch)
	}
	return h.guard || slices.ContainsFunc(h.git, func(g Git) bool { return g.Branch != "" && slices.Contains(defs, g.Branch) })
}

// pushedBranch is git's line for a branch a push updated or made: "   a1..b2  master -> master".
var pushedBranch = regexp.MustCompile(`(?m)^ [ +*].*\S -> (\S+)`)

// headAt is the worktree or clone of git that holds dir, the deepest one; nil when none does.
func headAt(git []Git, dir string) *Git {
	var best *Git
	for i, g := range git {
		if g.Dir != "" && (dir == g.Dir || strings.HasPrefix(dir, g.Dir+"/")) && (best == nil || len(g.Dir) > len(best.Dir)) {
			best = &git[i]
		}
	}
	return best
}

// rootOf is the directory of headAt, dir itself when no worktree or clone holds it.
func rootOf(git []Git, dir string) string {
	if g := headAt(git, dir); g != nil {
		return g.Dir
	}
	return dir
}

// knownBranch: name is a branch for sure: a default one, or one a worktree or clone of git stands on.
func (f *Fold) knownBranch(git []Git, name string) bool {
	return slices.Contains(f.Defaults, name) || slices.ContainsFunc(git, func(g Git) bool { return g.Branch == name })
}

// repoOfTarget is the repository a target acts in (owner/name, the first's included); false when not known.
func (f *Fold) repoOfTarget(t Target) (string, bool) {
	switch {
	case t.Unnamed:
		return "", false
	case t.Repo != "":
		r := f.canonical(t.Repo)
		return r, r != ""
	case t.Dir == "":
		return "", false
	}
	if r := f.repoAt(t.Dir); r != "" {
		return r, true
	}
	if f.inSession(t.Dir) || slices.Contains(f.fig.dirs, t.Dir) {
		return "", false
	}
	return f.mainRepo(), f.mainRepo() != ""
}

// canonical is the session's name of a repository a command names (gh -R takes any case); "" when the session
// knows no such repository.
func (f *Fold) canonical(repo string) string {
	names := []string{f.mainRepo()}
	for _, t := range f.trees {
		names = append(names, t.repo)
	}
	for _, c := range f.clones {
		names = append(names, c.repo)
	}
	for _, o := range f.others {
		names = append(names, o.repo)
	}
	for _, n := range names {
		if n != "" && strings.EqualFold(n, repo) {
			return n
		}
	}
	return ""
}

// guardRepo is the repository the guard checks a command's merge in ("": the first), false when it cannot tell:
// a directory or -R it cannot place, a directory of the session no repository of it holds (the session directory
// itself), or segments that merge in different repositories. A directory outside the session is the first's.
func (f *Fold) guardRepo(cwd, command string, m Merge) (string, bool) {
	ts := targetsOf(cwd, command, f.guardSeg(m), false)
	repo := ""
	for i, t := range ts {
		r := ""
		switch {
		case t.Unnamed:
			return "", false
		case t.Repo != "":
			if r = f.canonical(t.Repo); r == "" {
				return "", false
			}
		case t.Dir == "":
			return "", false
		default:
			if r = f.repoAt(t.Dir); r == "" && (f.inSession(t.Dir) || slices.Contains(f.fig.dirs, t.Dir)) {
				return "", false
			}
		}
		if r == f.mainRepo() {
			r = ""
		}
		if i > 0 && r != repo {
			return "", false
		}
		repo = r
	}
	return repo, len(ts) > 0
}

// cdTo is the directory after cd with args, from dir ("" unknown). Its options (-L, -P, -e, -@, combined) and a --
// before the operand are skipped.
func cdTo(dir string, args []shellWord) string {
	for len(args) > 0 && args[0].readable && len(args[0].text) > 1 && args[0].text[0] == '-' {
		opt := args[0].text
		args = args[1:]
		if opt == "--" {
			break
		}
		if strings.Trim(opt[1:], "LPe@") != "" {
			return "" // an option cd does not have: not read
		}
	}
	if len(args) == 0 || !args[0].readable || args[0].text == "" || args[0].text == "-" ||
		strings.ContainsAny(args[0].text, "$`~*?") {
		return ""
	}
	return join(dir, args[0].text)
}

// join is p read from dir: p itself when absolute, "" when relative to an unknown dir.
func join(dir, p string) string {
	if path.IsAbs(p) {
		return path.Clean(p)
	}
	if dir == "" {
		return ""
	}
	return path.Join(dir, p)
}

// gitDir is the directory git runs in, given its words after git: each -C before the subcommand moves it. Unknown with
// --git-dir, whose repository need not be the one the directory lies in.
func gitDir(dir string, words []shellWord) string {
	opts := words[:gitSubAt(texts(words))]
	if _, ok := gitDirOpt(opts); ok {
		return ""
	}
	return gitMoved(dir, opts)
}

// gitMoved is the directory git's own options move it to from dir, each -C from the one before; "" when one cannot be
// read.
func gitMoved(dir string, opts []shellWord) string {
	for i := 0; i+1 < len(opts); i++ {
		switch {
		case opts[i].text == "-C":
			i++
			if dir = readDir(dir, opts[i].text); dir == "" || !opts[i].readable {
				return ""
			}
		case slices.Contains(gitValued, opts[i].text):
			i++
		}
	}
	return dir
}

// gitDirOpt is the value git's own options give --git-dir; false when it is not among them.
func gitDirOpt(opts []shellWord) (value string, ok bool) {
	for i := 0; i < len(opts); i++ {
		if v, attached := strings.CutPrefix(opts[i].text, "--git-dir="); attached {
			value, ok = v, true
		} else if slices.Contains(gitValued, opts[i].text) {
			if i++; opts[i-1].text == "--git-dir" {
				value, ok = "", true
				if i < len(opts) {
					value = opts[i].text
				}
			}
		}
	}
	return value, ok
}

// readDir is join for a directory as a command names it, "" for one the shell still expands.
func readDir(dir, p string) string {
	if p == "" || strings.ContainsAny(p, "$`~*?") {
		return ""
	}
	return join(dir, p)
}

// checkEvery is the guard for a merge whose repository it cannot tell, with more than one in the cycle: every
// repository with unmerged work counts, the first one (session order) that lacks a stamp is the refusal's, named with
// its HEAD so the owner's override of that HEAD lets the next try past it. A repository whose HEAD the owner
// overrode counts for nothing; the session's code review, when a merge lacks it (review), goes to the first repository
// that still counts.
func (f *Fold) checkEvery(m Merge, git []Git, review bool) Verdict {
	main := f.mainRepo()
	unm := f.unmerged(git, "")
	repos := []string{main}
	for _, g := range unm {
		if g.Repo != main && (f.otherOf(g.Repo) != nil || f.known(g.Repo)) && !slices.Contains(repos, g.Repo) {
			repos = append(repos, g.Repo)
		}
	}
	review = review && (m.PRMerge || m.DefaultPush) && f.work(unm)
	for _, r := range repos {
		mine := f.gitOf(unm, r)
		fallback := ""
		if r == main {
			mine, fallback = f.gitOf(unm, ""), f.head()
		}
		head := headOf(mine, fallback)
		if f.overrides[head] {
			continue
		}
		v := Verdict{Head: head, Repo: r, Merge: true}
		if review && (len(ahead(mine)) > 0 || r == main && !slices.ContainsFunc(unm, func(g Git) bool { return g.Ahead > 0 })) {
			v.Missing = append(v.Missing, event.CourseStepIdCodeReview)
			review = false
		}
		gate := gateStep(event.CourseStep{}, mine)
		if gateLacks(m, mine, gate.State) {
			v.Missing = append(v.Missing, event.CourseStepIdGate)
		}
		if len(v.Missing) > 0 {
			return v
		}
	}
	return Verdict{Head: headOf(f.gitOf(unm, ""), f.head()), Merge: true}
}

// cwdAfter is where a shell started in cwd stands after command: its cd segments applied in order; "" when one of
// them cannot be read.
func cwdAfter(cwd, command string) string {
	dir := path.Clean(cwd)
	for _, seg := range segments(command) {
		if words := shellWords(seg); len(words) > 0 && words[0].text == "cd" {
			dir = cdTo(dir, words[1:])
		}
	}
	return dir
}

// ghRepo is the owner/name gh names in its words: by -R/--repo, or by a pull request's URL; "" when none. unnamed:
// one it names cannot be read (built at run time, or not owner/name), so where it acts is not known.
func ghRepo(words []shellWord) (repo string, unnamed bool) {
	name := func(v string, readable bool) {
		if r := ownerName(v); readable && r != "" {
			repo = r
		} else {
			unnamed = true
		}
	}
	group, plain := "", 0 // pr, and how many words that are no flag came before (pr merge <n>)
	for i := 0; i < len(words); i++ {
		w := words[i]
		switch {
		case (w.text == "-R" || w.text == "--repo") && i+1 < len(words):
			i++
			name(words[i].text, words[i].readable)
		case strings.HasPrefix(w.text, "--repo="):
			name(strings.TrimPrefix(w.text, "--repo="), w.readable)
		case strings.HasPrefix(w.text, "-R") && len(w.text) > 2:
			name(w.text[2:], w.readable)
		case ghValued("pr", w.text):
			i++
		case strings.HasPrefix(w.text, "-"):
		case plain < 2:
			if plain == 0 {
				group = w.text
			}
			plain++
		case group != "pr":
		case !w.readable:
			unnamed = true // a pull request given at run time may be a URL of any repository
		default:
			if r, ok := pullURLRepo(w.text); ok {
				name(r, r != "")
			}
		}
	}
	return repo, unnamed
}

// pullURLRepo is owner/name of a pull request URL (https://HOST/OWNER/REPO/pull/N); false when v is no URL. A URL
// not of that shape gives "".
func pullURLRepo(v string) (string, bool) {
	u, err := url.Parse(v)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", false
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 4 || parts[2] != "pull" || parts[0] == "" || parts[1] == "" {
		return "", true
	}
	return parts[0] + "/" + parts[1], true
}

// ownerName is owner/name of a gh repository argument ([HOST/]OWNER/REPO); "" when it is none.
func ownerName(v string) string {
	parts := strings.Split(strings.TrimSuffix(v, ".git"), "/")
	if len(parts) < 2 || len(parts) > 3 {
		return ""
	}
	o, n := parts[len(parts)-2], parts[len(parts)-1]
	if o == "" || n == "" || strings.ContainsAny(o+n, " \t:@") {
		return ""
	}
	return o + "/" + n
}

// Acts on a segment: merging (a gh pr merge or a push to a default branch; a bare push when the command m merges by
// one), pushing through the gate, releasing.
func (f *Fold) mergeSeg(m Merge) func(seg string) bool {
	return func(seg string) bool {
		s, _ := Merging(seg, f.Defaults)
		return s.PRMerge || s.DefaultPush || m.Bare && s.Bare
	}
}
func (f *Fold) guardSeg(m Merge) func(seg string) bool {
	return func(seg string) bool {
		s, ok := Merging(seg, f.Defaults)
		return ok || m.Bare && s.Bare
	}
}
func pushSeg(seg string) bool    { return pushes(seg) }
func releaseSeg(seg string) bool { return Releasing(seg) }

// tree is a worktree's directory and repository (worktree.added).
type tree struct{ path, repo string }

// clone is a repository below the session directory the host found (SawRepo): its toplevel, owner/name and default
// branch.
type clone struct{ dir, repo, def string }

// other is a repository beside the session's first one in the cycle: its own gate, merge and release.
type other struct {
	repo                 string
	gate, merge, release step
	gateKept             *keptGate            // the gate its merge found: kept while git can no longer tell it
	refusedFor           []event.CourseStepId // what its last refusal found missing
	pull                 *event.CoursePull    // its pull request in the cycle
	rel                  *event.CourseRelease // its release in the cycle
	unreleased           bool                 // a merge put its done release back to pending
	pushing              map[string]time.Time // its push calls running, by tool id: start
	pushRead             bool                 // a push of it ended ok and git was not read since
	pushStart, pushEnd   time.Time            // its last push call that ended ok: its start and end
	pushedOk             bool                 // its last push call ended ok, nothing committed since (a replay's kept gate)
}

func (o *other) stepOf(id event.CourseStepId) *step {
	switch id {
	case event.CourseStepIdGate:
		return &o.gate
	case event.CourseStepIdMerge:
		return &o.merge
	case event.CourseStepIdRelease:
		return &o.release
	}
	return nil
}

// repoSteps are the steps kept per repository, in course order.
var repoSteps = []event.CourseStepId{event.CourseStepIdGate, event.CourseStepIdMerge, event.CourseStepIdRelease}

// mainRepo is the session's first repository: its first worktree's, else the first commits.added names.
func (f *Fold) mainRepo() string {
	if len(f.trees) > 0 {
		return f.trees[0].repo
	}
	if len(f.repos) > 0 {
		return f.repos[0]
	}
	return ""
}

// SawRepo takes a repository the host found below the session directory: its toplevel dir, owner/name and default
// branch. A command in it counts for it from now on; a push to its default branch is a merge.
func (f *Fold) SawRepo(dir, repo, defaultBranch string) {
	if !path.IsAbs(dir) || repo == "" {
		return
	}
	dir = path.Clean(dir)
	f.sawDefault(repo, defaultBranch)
	if i := slices.IndexFunc(f.clones, func(c clone) bool { return c.dir == dir }); i >= 0 {
		f.clones[i] = clone{dir, repo, defaultBranch}
		return
	}
	if len(f.clones) < maxClones {
		f.clones = append(f.clones, clone{dir, repo, defaultBranch})
	}
}

// SelfRelease takes whether a repository's own CI releases on every push to its default branch: its release step
// waits in ci after a merge, until a version tag holds the merge (Tagged).
func (f *Fold) SelfRelease(repo string, self bool) {
	if repo == "" {
		return
	}
	if f.self == nil {
		f.self = map[string]bool{}
	}
	if self {
		f.self[repo] = true
	} else {
		delete(f.self, repo)
	}
}

// repoAt is the repository of dir: the worktree or clone it lies in, the deepest one; "" when none.
func (f *Fold) repoAt(dir string) string {
	if dir == "" {
		return ""
	}
	repo, best := "", -1
	in := func(p string) bool { return dir == p || strings.HasPrefix(dir, p+"/") }
	for _, t := range f.trees {
		if in(t.path) && len(t.path) > best {
			repo, best = t.repo, len(t.path)
		}
	}
	for _, c := range f.clones {
		if in(c.dir) && len(c.dir) > best {
			repo, best = c.repo, len(c.dir)
		}
	}
	return repo
}

// inSession: dir lies below a session directory (the parent of a worktree).
func (f *Fold) inSession(dir string) bool {
	return dir != "" && slices.ContainsFunc(f.fig.dirs, func(d string) bool { return strings.HasPrefix(dir, d+"/") })
}

// shellCwd is where the agent's shell stands as the log last told: the last shell call's cwd, else the session's.
func (f *Fold) shellCwd() string {
	if f.cwdLost {
		return ""
	}
	if f.lastCwd != "" {
		return f.lastCwd
	}
	return f.fig.cwd
}

// CommandDirs are the directories below the session directory a command started in cwd ("": where the shell stood
// last) names that no worktree or known clone holds: its start, every cd and pushd target, and where each command looks
// for its repository (placed.named). The host looks for a repository in each (SawRepo) before the fold reads the
// command: the strict reading of an unknown target covers only repositories the fold knows. acting are those of them a
// push, to whatever branch, or a merge runs in, "" among them for one nobody can place.
func (f *Fold) CommandDirs(command, cwd string) (dirs, acting []string) {
	if cwd == "" {
		cwd = f.shellCwd()
	}
	unknown := func(d string) bool { return f.inSession(d) && f.repoAt(d) == "" }
	add := func(d string) {
		if unknown(d) && !slices.Contains(dirs, d) {
			dirs = append(dirs, d)
		}
	}
	act := func(d string) {
		if (d == "" || unknown(d)) && !slices.Contains(acting, d) {
			acting = append(acting, d)
		}
	}
	take := func(p placed) {
		if words := shellWords(p.seg); p.moves {
			if words[0].text != "popd" {
				add(cdTo(p.dir, words[1:]))
			}
			return
		}
		d := p.named()
		add(d)
		if p.target().Repo == "" && pushOrMerge(p.seg) {
			act(d)
		}
	}
	if path.IsAbs(cwd) {
		add(path.Clean(cwd))
	}
	steps := stepsIn(cwd, command)
	for _, p := range steps {
		take(p)
	}
	// One the steps cut apart, or hold inside a word, runs where they do.
	moved := false
	for _, piece := range hiddenIn(withoutText(command)) {
		seg := adapterkit.SkipPrefix(piece)
		_, moves := movesTo("", shellWords(seg))
		acts := !moves && pushOrMerge(seg)
		if !moves && !acts {
			continue
		}
		if moved = moved || moves; moved && acts {
			act("") // behind a hidden cd, which may not have moved the steps
		}
		for _, p := range stepsOf(steps, piece) {
			p.piece, p.seg, p.moves = piece, seg, moves
			take(p)
		}
	}
	return dirs, acting
}

// stepsOf are the steps a hidden piece was cut into or stands in; all of them when that does not show.
func stepsOf(steps []placed, piece string) []placed {
	var out []placed
	for _, p := range steps {
		if t := strings.TrimSpace(p.piece); t != "" && (strings.Contains(piece, t) || strings.Contains(t, strings.TrimSpace(piece))) {
			out = append(out, p)
		}
	}
	if out == nil {
		return steps
	}
	return out
}

// Dirs are CommandDirs of a main-thread shell event the fold is about to read: a call's start, or its end with the
// cwd it carries.
func (f *Fold) Dirs(e event.Event) []string {
	if e.ParentTool != "" {
		return nil
	}
	p, err := e.Payload()
	if err != nil {
		return nil
	}
	switch p := p.(type) {
	case *event.ToolStarted:
		if p.Kind == event.ToolKindBash && p.Command != "" {
			dirs, _ := f.CommandDirs(p.Command, "")
			return dirs
		}
	case *event.ToolFinished:
		if cmd, ok := f.bash[p.ToolID]; ok {
			dirs, _ := f.CommandDirs(cmd, p.Cwd)
			return dirs
		}
	}
	return nil
}

// repoOf is the repository a command's acting segment counts for, from cwd ("": where the shell stood last): the one
// -R names, else the one its directory lies in, else the cycle's pull request numbered pr's (0: none), else the
// first. "" stands for the first.
func (f *Fold) repoOf(command, cwd string, act func(string) bool, pr int) string {
	if cwd == "" {
		cwd = f.shellCwd()
	}
	t, ok := TargetOf(cwd, command, act)
	repo := ""
	switch {
	case !ok:
	case t.Repo != "":
		repo = cmp.Or(f.canonical(t.Repo), t.Repo)
	default:
		repo = f.repoAt(t.Dir)
	}
	if repo == "" && pr > 0 {
		repo = f.pullRepoOf(pr)
	}
	if repo == f.mainRepo() {
		return ""
	}
	return repo
}

// pullRepoOf is the repository whose pull request in the cycle has number n; "" the first, or none.
func (f *Fold) pullRepoOf(n int) string {
	if pl := f.sh.pull; pl != nil && pl.Number == n {
		return ""
	}
	for _, o := range f.others {
		if o.pull != nil && o.pull.Number == n {
			return o.repo
		}
	}
	return ""
}

// otherOf is the cycle's entry of a repository beside the first, nil when it is the first or not in the cycle.
func (f *Fold) otherOf(repo string) *other {
	if i := slices.IndexFunc(f.others, func(o *other) bool { return o.repo == repo }); repo != "" && i >= 0 {
		return f.others[i]
	}
	return nil
}

// join puts a repository in the cycle; nil for the first one (its steps are the Fold's own) and beyond maxOthers.
func (f *Fold) join(repo string) *other {
	if repo == "" || repo == f.mainRepo() {
		return nil
	}
	if o := f.otherOf(repo); o != nil {
		return o
	}
	if len(f.others) >= maxOthers {
		return nil
	}
	o := &other{repo: repo, pushing: map[string]time.Time{}}
	for _, id := range repoSteps {
		o.stepOf(id).state = event.CourseStatePending
	}
	f.others = append(f.others, o)
	return o
}

// shown is the cycle's other repositories in step order: worktree repositories in worktree order, then the others
// as they joined.
func (f *Fold) shown() []*other {
	out := slices.Clone(f.others)
	rank := func(o *other) int {
		if i := slices.IndexFunc(f.trees, func(t tree) bool { return t.repo == o.repo }); i >= 0 {
			return i
		}
		return len(f.trees)
	}
	slices.SortStableFunc(out, func(a, b *other) int { return rank(a) - rank(b) })
	return out
}

// gitOf is the git entries a repository's gate is read over: its own; for the first ("") every entry but those of
// the session's other repositories (in the cycle, or a worktree or clone of another).
func (f *Fold) gitOf(git []Git, repo string) []Git {
	if repo == "" {
		main := f.mainRepo()
		return slices.DeleteFunc(slices.Clone(git), func(g Git) bool {
			return g.Repo != main && (f.otherOf(g.Repo) != nil || f.known(g.Repo))
		})
	}
	return slices.DeleteFunc(slices.Clone(git), func(g Git) bool { return g.Repo != repo })
}

// unmerged drops the entries of repositories other than keep whose HEAD is still the one their merge took: they
// have nothing more to merge. Only with more than one repository: one alone is judged as git says.
func (f *Fold) unmerged(git []Git, keep string) []Git {
	if !f.multi() {
		return git
	}
	return slices.DeleteFunc(slices.Clone(git), func(g Git) bool {
		if g.Repo == keep {
			return false
		}
		h, ok := f.mergedHeads[g.Repo]
		return ok && h != "" && h == g.Head
	})
}

// anyUnreleased: a merge put a done release back to pending in some repository, and no new release came for it.
func (f *Fold) anyUnreleased() bool {
	return f.unreleased || slices.ContainsFunc(f.others, func(o *other) bool { return o.unreleased })
}

// anyMerged: the merge is done in some repository of the cycle.
func (f *Fold) anyMerged() bool {
	return f.steps[event.CourseStepIdMerge].state == event.CourseStateDone ||
		slices.ContainsFunc(f.others, func(o *other) bool { return o.merge.state == event.CourseStateDone })
}

// mergedIn takes a merge that ended ok in a repository beside the first: its pass from m, its release back to pending,
// the HEAD the guard let through, else git's, as what it merged.
func (f *Fold) mergedIn(o *other, mg Merge, cmd string, git []Git, m mark, at time.Time) {
	if o == nil {
		return
	}
	if (mg.PRMerge && !mg.Auto) || mg.DefaultPush {
		o.merge.state, o.merge.at, o.merge.pr, o.merge.commit = event.CourseStateDone, at, mg.PR, ""
		o.merge.rounds = max(o.merge.rounds, 1)
		f.addRepoSpan(event.CourseStepIdMerge, o.repo, m, at)
		f.mergedHeadOf(o.repo, git)
		if mg.Land {
			f.landed[o.repo] = &landing{at: at}
		}
		pushed := period{}
		if o.pushedOk {
			pushed = period{o.pushStart, o.pushEnd}
		}
		o.gateKept = f.keptGateOf(o.repo, mg, cmd, git, pushed, period{m.at, at})
		if mg.PRMerge {
			o.pull = mergedPull(o.pull, mg, at)
		}
	}
	if (o.release.state == event.CourseStateDone || dispatchState(o.release.state)) && o.release.at.Before(at) {
		o.unreleased = o.unreleased || o.release.state == event.CourseStateDone
		o.release = step{state: event.CourseStatePending, rounds: o.release.rounds}
		o.rel = nil
	}
}

// dispatchState: the state of a release whose workflow a command dispatched and that is not made: the run still to
// end (ci), or ended without success (failed).
func dispatchState(s event.CourseState) bool {
	return s == event.CourseStateCi || s == event.CourseStateFailed
}

// releaseOutdated takes a release command of a repository (o nil: the first) that a merge overtook: a pass of the
// step's, which stays as that merge or a release since left it. Pending, it waits for a release that holds the merge,
// as when a merge puts a done one back (unreleased), or its run is no longer waited for (dispatched).
func (f *Fold) releaseOutdated(o *other, dispatched bool, m mark, at time.Time) {
	s, unreleased, repo := f.steps[event.CourseStepIdRelease], &f.unreleased, ""
	if o != nil {
		s, unreleased, repo = &o.release, &o.unreleased, o.repo
	}
	if s.state == event.CourseStatePending && !dispatched {
		*unreleased = true
		f.stampDeploy()
	}
	s.rounds = max(s.rounds, 1)
	f.addRepoSpan(event.CourseStepIdRelease, repo, m, at)
}

// dispatched takes a release workflow a command started (o nil: the first repository's): the step waits for run in
// ci, with a pass of its own for the command. One whose tag came while the command ran (takeTag) is made already: it
// stays done, since its command like any dispatched release a tag closes (Tagged).
func (f *Fold) dispatched(o *other, run, tag string, m mark, at time.Time) {
	rel, state, since := &event.CourseRelease{At: m.at, Run: run}, event.CourseStateCi, at
	if tag != "" {
		rel, state, since = ofRun(rel, tag), event.CourseStateDone, m.at
	}
	s, repo := f.steps[event.CourseStepIdRelease], ""
	if o != nil {
		s, repo = &o.release, o.repo
		o.unreleased, o.rel = false, rel
	} else {
		f.unreleased, f.sh.release = false, rel
	}
	s.state, s.at, s.rounds = state, since, max(s.rounds, 1)
	f.addRepoSpan(event.CourseStepIdRelease, repo, m, at)
}

// takeTag is the version tag that closed a repository's release (o nil: the first's) while a release command begun
// at began ran, "" when none did: that release is the command's, so the tag's own pass goes, for the command's to
// stand in its place. A tag from before the command belongs to an earlier release.
func (f *Fold) takeTag(o *other, began time.Time) string {
	s, rel, repo := f.steps[event.CourseStepIdRelease], f.sh.release, ""
	if o != nil {
		s, rel, repo = &o.release, o.rel, o.repo
	}
	if s.state != event.CourseStateDone || rel == nil || !rel.Tagged || rel.At.Before(began) {
		return ""
	}
	f.spans = slices.DeleteFunc(f.spans, func(sp event.CourseSpan) bool {
		return sp.Step == event.CourseStepIdRelease && sp.Repo == repo && sp.At.Equal(rel.At) &&
			sp.End != nil && sp.End.Equal(rel.At)
	})
	return rel.Version
}

// dispatch is the release step and release of the dispatched run that pick names, of the first repository or
// another; nil when none is.
func (f *Fold) dispatch(pick func(run string) bool) (*step, *event.CourseRelease, *other) {
	if r := f.sh.release; r != nil && r.Run != "" && pick(r.Run) {
		return f.steps[event.CourseStepIdRelease], r, nil
	}
	for _, o := range f.others {
		if o.rel != nil && o.rel.Run != "" && pick(o.rel.Run) {
			return &o.release, o.rel, o
		}
	}
	return nil, nil, nil
}

// RunEnded takes the end of a dispatched release's run (course.run): with success the release is done, with any
// other conclusion it failed. False when no release waits for that run.
func (f *Fold) RunEnded(run, conclusion string, at time.Time) bool {
	s, rel, _ := f.dispatch(func(r string) bool { return r == run })
	if s == nil || !f.RunTells(run, conclusion) {
		return false
	}
	switch conclusion {
	case RunAgain:
		s.state, s.at = event.CourseStateCi, at
	case RunSuccess, RunUnread:
		// Done since its command: a deploy the agent started once it saw the run succeed, before the host read it,
		// is this release's.
		s.state, s.at = event.CourseStateDone, rel.At
	default:
		s.state, s.at = event.CourseStateFailed, at
	}
	return true
}

// RunTells reports whether that word on a dispatched release's run would change its step: a run that ended tells a
// release waiting for it, and one that failed when the run succeeded after all (a rerun nobody saw); a run that runs
// again tells a failed one.
func (f *Fold) RunTells(run, conclusion string) bool {
	s, _, _ := f.dispatch(func(r string) bool { return r == run })
	switch {
	case s == nil:
		return false
	case s.state == event.CourseStateCi:
		return conclusion != RunAgain
	case s.state == event.CourseStateFailed:
		return conclusion == RunAgain || conclusion == RunSuccess
	}
	return false
}

// What course.run says beside GitHub's own conclusions of a run that ended without success (failure, cancelled,
// ...), each of which fails the release.
const (
	// RunSuccess: the run made its release, as GitHub names it.
	RunSuccess = "success"
	// RunAgain: the run runs again (no conclusion): a rerun no command of the session showed.
	RunAgain = ""
	// RunUnread: the host could not read the run: nobody can tell, the command counts as one without a run does.
	RunUnread = "unread"
	// RunGaveUp: the run had not ended when the host stopped waiting for it.
	RunGaveUp = "gave_up"
)

// rerun takes a gh run rerun of the run id: a release that failed in it waits for it again, in a new pass.
func (f *Fold) rerun(id string, m mark, at time.Time) {
	s, _, o := f.dispatch(func(r string) bool { return strings.HasSuffix(r, "/"+id) })
	if s == nil || s.state != event.CourseStateFailed {
		return
	}
	s.state, s.at = event.CourseStateCi, at
	repo := ""
	if o != nil {
		repo = o.repo
	}
	f.addRepoSpan(event.CourseStepIdRelease, repo, m, at)
}

// AwaitingRun is the dispatched release runs still to end: the host reads how each ends (RunEnded).
func (f *Fold) AwaitingRun() []string { return f.runsIn(event.CourseStateCi) }

// FailedRun is the dispatched release runs that failed: one may run again without a command of the session showing
// it (a rerun from GitHub's page, of a single job), so the host reads them at a turn's end.
func (f *Fold) FailedRun() []string { return f.runsIn(event.CourseStateFailed) }

// runsIn are the runs of the dispatched releases whose step is in state.
func (f *Fold) runsIn(state event.CourseState) []string {
	var out []string
	if r := f.sh.release; r != nil && r.Run != "" && f.steps[event.CourseStepIdRelease].state == state {
		out = append(out, r.Run)
	}
	for _, o := range f.others {
		if o.rel != nil && o.rel.Run != "" && o.release.state == state && !slices.Contains(out, o.rel.Run) {
			out = append(out, o.rel.Run)
		}
	}
	return out
}

// mergedHeadOf keeps what a repository's merge took: the HEAD the guard let through for it, else the one git says,
// else (a replay has neither) the log's last one before the merge: a later git read could tell newer commits.
func (f *Fold) mergedHeadOf(repo string, git []Git) {
	key := repo
	if key == "" {
		key = f.mainRepo()
	}
	if key == "" {
		return
	}
	h := f.checked[key]
	delete(f.checked, key) // a later merge is let through on its own
	if h == "" {
		if g := ahead(f.gitOf(git, repo)); len(g) > 0 {
			h = g[0].Head
		}
	}
	if h = cmp.Or(h, f.heads[key]); h != "" {
		f.mergedHeads[key] = h
	}
}

// landing is a merge by flowd land that ended then (at). It may have rebased, so what it merged is neither the HEAD the
// guard let through nor the one git said at its start: a git read begun after it tells (bound), and so does the
// commits.added of the turn it ended in, or of the next one when it ended between two. Without it those commits would
// count as new ones after the merge.
type landing struct {
	at    time.Time
	bound bool
}

// bindLanded gives the landings that still lack it the HEAD they merged, from a git read begun at began.
func (f *Fold) bindLanded(git []Git, began time.Time) {
	for repo, l := range f.landed {
		if l.bound || began.Before(l.at) {
			continue
		}
		if g := ahead(f.gitOf(git, repo)); len(g) > 0 {
			f.mergedHeads[repo], l.bound = g[0].Head, true
		}
	}
}

// releasedIn takes a release that ended ok in a repository beside the first.
func (f *Fold) releasedIn(o *other, rel *event.CourseRelease, m mark, at time.Time) {
	o.unreleased = false
	o.release.state, o.release.at = event.CourseStateDone, at
	o.release.rounds = max(o.release.rounds, 1)
	f.addRepoSpan(event.CourseStepIdRelease, o.repo, m, at)
	o.rel = rel
}

// releaseDone is what every release does beyond its own step: the session's deploy is for a release still to come.
func (f *Fold) releaseDone(at time.Time) {
	f.resetBefore(at, event.CourseStepIdDeploy)
	f.forgetDeploys()
}

// addRepoSpan records a pass of a repository's step begun at m and ended at end.
func (f *Fold) addRepoSpan(id event.CourseStepId, repo string, m mark, end time.Time) {
	if i := f.addSpanOf(id, repo, m); i >= 0 {
		e := end
		f.spans[i].End = &e
	}
}

// openRepoSpan begins a pass of a repository's step at m, unless one runs.
func (f *Fold) openRepoSpan(id event.CourseStepId, repo string, m mark) {
	if i := f.lastRepoSpan(id, repo); i >= 0 && f.spans[i].End == nil {
		return
	}
	f.addSpanOf(id, repo, m)
}

// closeRepoSpan ends a repository's open pass of a step.
func (f *Fold) closeRepoSpan(id event.CourseStepId, repo string, at time.Time) {
	if i := f.lastRepoSpan(id, repo); i >= 0 && f.spans[i].End == nil {
		end := at
		f.spans[i].End = &end
	}
}

func (f *Fold) lastRepoSpan(id event.CourseStepId, repo string) int {
	for i := len(f.spans) - 1; i >= 0; i-- {
		if f.spans[i].Step == id && f.spans[i].Repo == repo {
			return i
		}
	}
	return -1
}

// pushStarted takes a push in a repository beside the first: its gate runs.
func (f *Fold) pushStarted(o *other, tool string, here mark) {
	o.pushing[tool] = here.at
	f.openRepoSpan(event.CourseStepIdGate, o.repo, here)
}

// stillToMerge: a repository of the cycle whose merge is not done has commits of its own git last told, other than
// the ones a merge of it took.
func (f *Fold) stillToMerge() bool {
	open := func(repo string, merge step) bool {
		if merge.state == event.CourseStateDone {
			return false
		}
		key := cmp.Or(repo, f.mainRepo())
		return slices.ContainsFunc(ahead(f.gitOf(f.git, repo)), func(g Git) bool {
			h, ok := f.mergedHeads[key]
			return !ok || h != g.Head
		})
	}
	if !f.multi() {
		return false
	}
	if open("", *f.steps[event.CourseStepIdMerge]) {
		return true
	}
	return slices.ContainsFunc(f.others, func(o *other) bool { return open(o.repo, o.merge) })
}

// dropIdle takes a repository out of the cycle that joined it on a guess alone: nothing ran, passed or opened in it.
func (f *Fold) dropIdle(o *other) {
	idle := len(o.pushing) == 0 && !o.pushRead && o.pull == nil && o.rel == nil && len(o.refusedFor) == 0 &&
		!o.unreleased && !slices.ContainsFunc(f.spans, func(s event.CourseSpan) bool { return s.Repo == o.repo })
	for _, id := range repoSteps {
		idle = idle && o.stepOf(id).state == event.CourseStatePending
	}
	if idle {
		f.others = slices.DeleteFunc(f.others, func(x *other) bool { return x == o })
	}
}

// pushMoved gives a running push call to the repository its end's cwd places it in, when its start guessed another
// (where the shell stood last): its running state, and the gate's pass it opened, move over.
func (f *Fold) pushMoved(tool, cmd, cwd string) {
	m, running := f.pushMarks[tool]
	if !running {
		return
	}
	guess := f.pushRepos[tool]
	repo := f.repoOf(cmd, cwd, pushSeg, 0)
	if repo == guess {
		return
	}
	if guess == "" {
		if _, ok := f.pushing[tool]; !ok {
			return
		}
		delete(f.pushing, tool)
		if len(f.pushing) == 0 {
			f.dropSpan(event.CourseStepIdGate, m.seq)
		}
	} else {
		o := f.otherOf(guess)
		if o == nil {
			return
		}
		delete(f.pushRepos, tool)
		delete(o.pushing, tool)
		if len(o.pushing) == 0 {
			f.spans = slices.DeleteFunc(f.spans, func(s event.CourseSpan) bool {
				return s.Step == event.CourseStepIdGate && s.Seq == m.seq && s.Repo == guess
			})
		}
		f.dropIdle(o)
	}
	if o := f.join(repo); o != nil {
		f.pushRepos[tool] = o.repo
		f.pushStarted(o, tool, m)
		return
	}
	f.pushing[tool] = m.at
	if !f.gateOpen() {
		f.addSpan(event.CourseStepIdGate, m)
	}
}

// pushFinished takes the end of a push in a repository beside the first.
func (f *Fold) pushFinished(o *other, tool string, ok bool, at time.Time) {
	if start, running := o.pushing[tool]; running {
		if ok {
			o.pushRead, o.pushStart, o.pushEnd, o.pushedOk = true, start, at, true
		} else {
			o.pushedOk = false // a push call that did not end ok: its pass is not the HEAD's
		}
	}
	delete(o.pushing, tool)
	if len(o.pushing) == 0 {
		f.closeRepoSpan(event.CourseStepIdGate, o.repo, at)
	}
}

// Tagged takes a version tag on origin that holds a repository's merge: its release is done, at at. False when the
// repository is not merged and waiting for one.
func (f *Fold) Tagged(repo, tag string, at time.Time) bool {
	if repo == "" {
		return false
	}
	rel := &event.CourseRelease{At: at, Version: tag, Tagged: true}
	m := mark{f.seq, at}
	if repo == f.mainRepo() {
		if f.steps[event.CourseStepIdMerge].state != event.CourseStateDone ||
			f.steps[event.CourseStepIdRelease].state == event.CourseStateDone {
			return false
		}
		f.unreleased = false
		// A dispatched release is the one its command began: its pass stands for it, and a deploy since the dispatch
		// (which put the deploy back already) is this release's, so nothing is reset again.
		if s := f.steps[event.CourseStepIdRelease]; dispatchState(s.state) && f.sh.release != nil {
			f.sh.release = ofRun(f.sh.release, tag)
			s.state, s.at = event.CourseStateDone, f.sh.release.At
			return true
		}
		f.releaseDone(at)
		f.finishFrom(event.CourseStepIdRelease, m, at)
		f.sh.release = rel
		return true
	}
	o := f.otherOf(repo)
	if o == nil || o.merge.state != event.CourseStateDone || o.release.state == event.CourseStateDone {
		return false
	}
	if dispatchState(o.release.state) && o.rel != nil {
		o.unreleased = false
		o.rel = ofRun(o.rel, tag)
		o.release.state, o.release.at = event.CourseStateDone, o.rel.At
		return true
	}
	f.releaseDone(at)
	f.releasedIn(o, rel, m, at)
	return true
}

// ofRun is a dispatched release once a tag holds its merge: the session's command made it, so it keeps its start and
// its run and gets the tag as its version.
func ofRun(rel *event.CourseRelease, tag string) *event.CourseRelease {
	r := *rel
	r.Version = tag
	return &r
}

// Awaiting is a repository waiting for the tag that holds its merge: owner/name, and when that merge ended (a later
// merge is another wait).
type Awaiting struct {
	Repo   string
	Merged time.Time
	Pin    string // origin's default branch right after that merge (course.pinned); "": not logged
	Self   bool   // its own CI releases it (SelfRelease): the tag comes by itself, soon after the merge
}

// pin is a repository's course.pinned: the commit, and the merge it was read after.
type pin struct {
	commit string
	merged time.Time
}

// pinned takes a course.pinned: it holds for the repository's merge done now.
func (f *Fold) pinned(repo, commit string) {
	merge := (*step)(nil)
	if repo != "" && repo == f.mainRepo() {
		merge = f.steps[event.CourseStepIdMerge]
	} else if o := f.otherOf(repo); o != nil {
		merge = &o.merge
	}
	if merge == nil || merge.state != event.CourseStateDone || commit == "" {
		return
	}
	if len(f.pins) > maxOthers {
		clear(f.pins)
	}
	f.pins[repo] = pin{commit, merge.at}
}

// AwaitingTag is the repositories merged in this cycle and not released: the host looks for the tag that holds their
// merge (Tagged). A release command the fold missed or misread, or one run outside the session, closes the step
// too: the tag on origin is what counts, the command only the fast way to see it.
func (f *Fold) AwaitingTag() []Awaiting {
	var out []Awaiting
	add := func(repo string, merged time.Time) {
		a := Awaiting{Repo: repo, Merged: merged, Self: f.self[repo]}
		if p, ok := f.pins[repo]; ok && p.merged.Equal(merged) {
			a.Pin = p.commit
		}
		out = append(out, a)
	}
	mg := f.steps[event.CourseStepIdMerge]
	if main := f.mainRepo(); main != "" && mg.state == event.CourseStateDone &&
		f.steps[event.CourseStepIdRelease].state != event.CourseStateDone {
		add(main, mg.at)
	}
	for _, o := range f.shown() {
		if o.merge.state == event.CourseStateDone && o.release.state != event.CourseStateDone {
			add(o.repo, o.merge.at)
		}
	}
	return out
}

// ciRelease marks a self-releasing repository's release as such in any state (the UI offers no release command
// for it before the merge either), and shows it as ci once merged and not yet tagged.
func (f *Fold) ciRelease(repo string, merge, release *event.CourseStep) {
	release.SelfRelease = f.self[repo]
	if f.self[repo] && merge.State == event.CourseStateDone && release.State == event.CourseStatePending {
		release.State = event.CourseStateCi
	}
}

// otherSteps is a repository's gate, merge and release as the strip shows them, given what git says now and the code
// review's state as shown (satisfied where the course has no such step).
func (f *Fold) otherSteps(o *other, git []Git, review event.CourseState) []event.CourseStep {
	out := make([]event.CourseStep, 0, len(repoSteps))
	mine := f.gitOf(git, o.repo)
	for _, id := range repoSteps {
		s := *o.stepOf(id)
		cs := event.CourseStep{ID: id, State: s.state, Round: max(s.rounds, 1), Commit: s.commit, Pr: s.pr, Repo: o.repo}
		if !s.at.IsZero() {
			at := s.at
			cs.At = &at
		}
		if id == event.CourseStepIdGate {
			cs = gateStep(cs, mine)
			cs.Repo = o.repo
			gated := len(ahead(mine)) > 0 && cs.State != event.CourseStateOff
			switch {
			case gated && (len(o.pushing) > 0 || o.pushRead):
				started := o.pushStart
				if len(o.pushing) > 0 {
					started = slices.MinFunc(slices.Collect(maps.Values(o.pushing)), time.Time.Compare)
				}
				cs.State, cs.Commit, cs.At = event.CourseStateRunning, "", &started
			case o.merge.state == event.CourseStateDone && o.gateKept.holds(mine):
				cs = o.gateKept.shown(cs)
				cs.Repo = o.repo
			case cs.State == event.CourseStateDone && f.headsKept(mine):
				cs.State, cs.Commit, cs.At = event.CourseStatePending, "", nil
			}
			cs = f.ranGate(cs, o.repo, mine, o.merge.state == event.CourseStateDone, f.heads[o.repo])
			cs.Repo = o.repo
		}
		if id == event.CourseStepIdMerge && s.state == event.CourseStateRefused && f.overrides[headOf(mine, "")] {
			cs.State = event.CourseStateOverridden
		}
		out = append(out, cs)
	}
	f.ciRelease(o.repo, &out[1], &out[2])
	// A refusal read against what it missed, as settled does for the first repository: once nothing it missed is still
	// missing, the merge waits for the next try.
	if out[1].State == event.CourseStateRefused {
		open := false
		for _, id := range o.refusedFor {
			if id == event.CourseStepIdGate && !satisfied(out[0].State) {
				open = true
				if out[0].State == event.CourseStatePending {
					out[0].State = event.CourseStateMissing
				}
			}
			if id == event.CourseStepIdCodeReview && !satisfied(review) {
				open = true
			}
		}
		if !open {
			out[1].State = event.CourseStatePending
		}
	}
	return out
}

// withOthers adds the other repositories' gate, merge and release to the first one's steps, after its release; each
// group names its repository.
func (f *Fold) withOthers(out []event.CourseStep, git []Git) []event.CourseStep {
	main := f.mainRepo()
	at, review := len(out), event.CourseStateNone
	for i := range out {
		if slices.Contains(repoSteps, out[i].ID) {
			out[i].Repo = main
			at = i + 1
		}
		if out[i].ID == event.CourseStepIdCodeReview {
			review = out[i].State
		}
	}
	var more []event.CourseStep
	for _, o := range f.shown() {
		more = append(more, f.otherSteps(o, git, review)...)
	}
	return slices.Insert(out, at, more...)
}

// otherOpen: a refusal of a merge in a repository beside the first stands and missed to, still missing.
func (f *Fold) otherOpen(steps []event.CourseStep, to event.CourseStepId) bool {
	state := func(id event.CourseStepId, repo string) (event.CourseState, bool) {
		i := slices.IndexFunc(steps, func(s event.CourseStep) bool {
			return s.ID == id && (s.Repo == repo || !slices.Contains(repoSteps, id))
		})
		if i < 0 {
			return "", false
		}
		return steps[i].State, true
	}
	for _, o := range f.others {
		if s, ok := state(event.CourseStepIdMerge, o.repo); !ok || s != event.CourseStateRefused ||
			!slices.Contains(o.refusedFor, to) {
			continue
		}
		if s, ok := state(to, o.repo); ok && !satisfied(s) {
			return true
		}
	}
	return false
}

// otherRefused: a repository beside the first has its merge refused.
func (f *Fold) otherRefused() bool {
	return slices.ContainsFunc(f.others, func(o *other) bool { return o.merge.state == event.CourseStateRefused })
}

// Pulls is the cycle's pull request per repository, each naming it, in step order; nil with one repository.
func (f *Fold) Pulls() []event.CoursePull {
	if len(f.others) == 0 {
		return nil
	}
	var out []event.CoursePull
	if pl := f.Pull(); pl != nil {
		pl.Repo = f.mainRepo()
		out = append(out, *pl)
	}
	for _, o := range f.shown() {
		if o.pull != nil {
			pl := *o.pull
			if pl.MergedAt != nil {
				at := *pl.MergedAt
				pl.MergedAt = &at
			}
			pl.Repo = o.repo
			out = append(out, pl)
		}
	}
	return out
}

// Releases is the cycle's release per repository, each naming it, in step order; nil with one repository.
func (f *Fold) Releases() []event.CourseRelease {
	if len(f.others) == 0 {
		return nil
	}
	var out []event.CourseRelease
	if r := f.Release(); r != nil {
		r.Repo = f.mainRepo()
		out = append(out, *r)
	}
	for _, o := range f.shown() {
		if o.rel != nil {
			r := *o.rel
			r.Repo = o.repo
			out = append(out, r)
		}
	}
	return out
}

// mergedPull is pl merged by mg at at: a number it names that is not pl's stands alone.
func mergedPull(pl *event.CoursePull, mg Merge, at time.Time) *event.CoursePull {
	if pl == nil || (mg.PR != 0 && mg.PR != pl.Number) {
		if mg.PR == 0 {
			return pl
		}
		pl = &event.CoursePull{Number: mg.PR}
	}
	end := at
	pl.MergedAt, pl.Method = &end, event.CourseMergeMethod(mg.Method)
	return pl
}
