package turnfacts

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/trick77/flow/internal/event"
)

// What the owner is shown beside a waiting merge: whether the branch weakened its own checks, removed tests or added a
// dependency. Read from git by fixed rules; it holds nothing (docs/course.md, "Course and merge guard").

const (
	// shipFile is ship's config at the repository's root: the gate.
	shipFile = "ship.yaml"
	// skipPatch in a commit message switches ship's patch gate off (ship: internal/check, SkipPatch).
	skipPatch = "[skip patch-coverage]"
	// riskItems caps the kinds a branch can produce without end: new dependencies and changed checks.
	riskItems = 20
	// riskFiles caps the paths a tests_removed item names.
	riskFiles = 4
	// riskFile is the largest ship.yaml or manifest read, riskPatch the largest diff of the test files
	// and the most read of the fork point's tree and manifests.
	riskFile  = 1 << 20
	riskPatch = 32 << 20
)

var (
	errRiskBase = errors.New("no base to compare with")
	errRiskCut  = errors.New("the test files' diff is too large")
	errRiskTree = errors.New("the fork point's tree or manifests are too large")
)

// RiskKey is the two commits Risk's answer for dir depends on: HEAD, and the one base names now.
func RiskKey(ctx context.Context, dir, base string) (head, at string, err error) {
	if base == "" || strings.HasPrefix(base, "-") {
		return "", "", errRiskBase
	}
	out, err := runGit(ctx, gitCall{dir: dir, limit: 1 << 10, args: []string{"rev-parse", "HEAD^{commit}", base + "^{commit}"}})
	if err != nil {
		return "", "", err
	}
	f := strings.Fields(string(out))
	if len(f) != 2 {
		return "", "", fmt.Errorf("git rev-parse: %d commits, want 2", len(f))
	}
	return f[0], f[1], nil
}

// Risk reads the diff of dir's HEAD against its fork point from base (the worktree's BaseRef, as Push takes it): its
// size and what the rules below find. nil: HEAD has nothing the fork point does not. Each rule stands on its own; an
// error means the range could not be read, and nothing is known.
func Risk(ctx context.Context, dir, base string) (*event.CourseRisk, error) {
	head, at, err := RiskKey(ctx, dir, base)
	if err != nil {
		return nil, err
	}
	out, err := runGit(ctx, gitCall{dir: dir, limit: 1 << 10, args: []string{"merge-base", at, head}})
	if err != nil {
		return nil, err
	}
	fork := strings.TrimSpace(string(out))
	if fork == head {
		return nil, nil
	}
	files, added, removed, err := shortstat(ctx, dir, nil, fork, head)
	if err != nil {
		return nil, err
	}
	items := []event.CourseRiskItem{}
	for _, rule := range []func(context.Context, string, string, string) ([]event.CourseRiskItem, error){
		shipRisks, skippedPatch, removedTests, addedDependencies} {
		found, err := rule(ctx, dir, fork, head)
		if err != nil {
			return nil, err
		}
		items = append(items, found...)
	}
	slices.SortStableFunc(items, func(a, b event.CourseRiskItem) int {
		return cmp.Or(cmp.Compare(kindRank(a.Kind), kindRank(b.Kind)), cmp.Compare(a.Where, b.Where), cmp.Compare(a.Name, b.Name))
	})
	level := event.CourseRiskLevelNone
	if len(items) > 0 {
		level = event.CourseRiskLevelLook
		if kindRank(items[0].Kind) < kindRank(event.CourseRiskKindChecksChanged) { // the serious kinds come first
			level = event.CourseRiskLevelSerious
		}
	}
	seen := map[event.CourseRiskKind]int{}
	kept := []event.CourseRiskItem{}
	for _, it := range items {
		seen[it.Kind]++
		capped := it.Kind == event.CourseRiskKindChecksChanged || it.Kind == event.CourseRiskKindDependencyAdded
		if capped && seen[it.Kind] > riskItems {
			kept[len(kept)-1].More++ // sorted by kind: the last kept is of this one
			continue
		}
		kept = append(kept, it)
	}
	return &event.CourseRisk{Level: level, Files: files, Added: int(added), Removed: int(removed), Items: kept}, nil
}

func kindRank(k event.CourseRiskKind) int { return slices.Index(event.CourseRiskKindValues, k) }

// blobAt is the file p in commit rev; false when rev has none.
func blobAt(ctx context.Context, dir, rev, p string) ([]byte, bool, error) {
	id, err := answer(ctx, gitCall{dir: dir, limit: 1 << 10, args: []string{"rev-parse", "--verify", "-q", rev + ":" + p}})
	if err != nil || id == "" {
		return nil, false, err
	}
	b, err := runGit(ctx, gitCall{dir: dir, limit: riskFile, args: []string{"show", "--no-textconv", id}})
	return b, err == nil, err
}

// shipConfig is what the rules read of ship.yaml by meaning, and keys all of it, to see any other change.
type shipConfig struct {
	Patch float64 `yaml:"patch"`
	Go    struct {
		Floor float64 `yaml:"floor"`
		Race  *bool   `yaml:"race"`
	} `yaml:"go"`
	UI    *shipUI     `yaml:"ui"` // nil without the key: ship then runs no UI check
	Steps []shipStep  `yaml:"steps"`
	Allow []shipAllow `yaml:"allow"`

	keys map[string]any
}

type shipUI struct {
	Floor float64 `yaml:"floor"`
	Lint  string  `yaml:"lint"`
}

type shipStep struct {
	Name string `yaml:"name"`
	Run  string `yaml:"run"`
	Dir  string `yaml:"dir"`
}

type shipAllow struct {
	Rule string `yaml:"rule"`
	Path string `yaml:"path"`
}

// parseShip reads ship.yaml with ship's own defaults (its internal/config, Parse): set before decoding, so an explicit
// 0 or "" wins over them and a null does not.
func parseShip(b []byte) (shipConfig, bool) {
	c := shipConfig{Patch: 75}
	c.Go.Floor = 75
	if len(b) > riskFile || yaml.Unmarshal(b, &c.keys) != nil {
		return shipConfig{}, false
	}
	ui := shipUI{Floor: 75, Lint: "npm run lint"}
	_, hasUI := c.keys["ui"]
	if hasUI {
		own := ui
		c.UI = &own
	}
	if yaml.Unmarshal(b, &c) != nil {
		return shipConfig{}, false
	}
	if hasUI && c.UI == nil { // a bare "ui:"
		c.UI = &ui
	}
	for i := range c.Allow {
		if c.Allow[i].Path != "" {
			c.Allow[i].Path = path.Clean(c.Allow[i].Path) // as ship does: ./Makefile is Makefile
		}
	}
	return c, true
}

// shipRisks compares ship.yaml at both ends. None without one at the fork point (a gate the branch adds weakens
// nothing), and none when an end does not parse: the gate fails on that by itself.
func shipRisks(ctx context.Context, dir, fork, head string) ([]event.CourseRiskItem, error) {
	was, ok, err := blobAt(ctx, dir, fork, shipFile)
	if err != nil || !ok {
		return nil, err
	}
	is, ok, err := blobAt(ctx, dir, head, shipFile)
	if err != nil {
		return nil, err
	}
	if !ok {
		return []event.CourseRiskItem{{Kind: event.CourseRiskKindGateRemoved, Where: shipFile}}, nil
	}
	if bytes.Equal(was, is) {
		return nil, nil
	}
	a, aok := parseShip(was)
	b, bok := parseShip(is)
	if !aok || !bok {
		return nil, nil
	}
	return compareShip(a, b), nil
}

func compareShip(a, b shipConfig) []event.CourseRiskItem {
	var out []event.CourseRiskItem
	add := func(kind event.CourseRiskKind, name string) {
		out = append(out, event.CourseRiskItem{Kind: kind, Where: shipFile, Name: name})
	}
	// told are the keys a rule of their own speaks for; a floor's says nothing when it was raised.
	told := map[string]bool{"go.floor": true, "ui.floor": true, "patch": true, "steps": true}
	floor := func(name string, from, to float64) {
		if to < from {
			out = append(out, event.CourseRiskItem{Kind: event.CourseRiskKindFloorLowered, Where: shipFile, Name: name,
				From: strconv.FormatFloat(from, 'f', -1, 64), To: strconv.FormatFloat(to, 'f', -1, 64)})
		}
	}
	floor("go.floor", a.Go.Floor, b.Go.Floor)
	floor("patch", a.Patch, b.Patch)
	switch {
	case a.UI != nil && b.UI != nil:
		floor("ui.floor", a.UI.Floor, b.UI.Floor)
		if a.UI.Lint != "" && b.UI.Lint == "" {
			add(event.CourseRiskKindCheckOff, "ui.lint")
			told["ui.lint"] = true
		}
	case a.UI != nil:
		add(event.CourseRiskKindCheckOff, "ui")
		told["ui"] = true
	default: // still none, or new: checks the branch adds weaken nothing
		told["ui"] = true
	}
	raceOn := func(c shipConfig) bool { return c.Go.Race == nil || *c.Go.Race }
	if raceOn(a) && !raceOn(b) {
		add(event.CourseRiskKindCheckOff, "go.race")
		told["go.race"] = true
	}
	allowed := map[shipAllow]bool{}
	for _, w := range a.Allow {
		allowed[w] = true
	}
	for _, w := range b.Allow {
		if !allowed[w] {
			allowed[w] = true
			it := event.CourseRiskItem{Kind: event.CourseRiskKindWaiverAdded, Where: shipFile, Name: w.Rule}
			if w.Path != "" {
				it.Files = []string{w.Path}
			}
			out = append(out, it)
			told["allow"] = true
		}
	}
	// Steps by name; ship takes a name twice, so the nth of a name is compared with the nth.
	left := map[string][]shipStep{}
	for _, s := range b.Steps {
		left[s.Name] = append(left[s.Name], s)
	}
	changed := map[string]bool{}
	var gone []shipStep
	for _, s := range a.Steps {
		same := left[s.Name]
		if len(same) == 0 {
			gone = append(gone, s)
			continue
		}
		if left[s.Name] = same[1:]; same[0] != s && !changed[s.Name] {
			changed[s.Name] = true
			add(event.CourseRiskKindChecksChanged, s.Name)
		}
	}
	// A step gone and one added that does the same are a rename.
	added := map[shipStep]int{}
	for _, steps := range left {
		for _, s := range steps {
			added[shipStep{Run: s.Run, Dir: s.Dir}]++
		}
	}
	for _, s := range gone {
		does := shipStep{Run: s.Run, Dir: s.Dir}
		if added[does] > 0 {
			added[does]--
			continue
		}
		add(event.CourseRiskKindStepRemoved, s.Name)
	}
	for _, k := range changedKeys(a.keys, b.keys) {
		if !told[k] {
			add(event.CourseRiskKindChecksChanged, k)
		}
	}
	return out
}

// changedKeys names the keys that differ, those of a mapping one level down ("go.exclude"). A mapping gone or new is
// compared as an empty one, but for ui: naming it alone switches the UI's whole gate on.
func changedKeys(a, b map[string]any) []string {
	union := func(a, b map[string]any) []string {
		m := maps.Clone(a)
		if m == nil {
			m = map[string]any{}
		}
		maps.Copy(m, b)
		return slices.Sorted(maps.Keys(m))
	}
	var out []string
	for _, k := range union(a, b) {
		va, aok := a[k]
		vb, bok := b[k]
		if aok == bok && reflect.DeepEqual(va, vb) {
			continue
		}
		ma, aIsMap := va.(map[string]any)
		mb, bIsMap := vb.(map[string]any)
		if k == "ui" && aok != bok || !aIsMap && va != nil || !bIsMap && vb != nil || len(ma)+len(mb) == 0 {
			out = append(out, k)
			continue
		}
		for _, sub := range union(ma, mb) {
			sa, aok := ma[sub]
			sb, bok := mb[sub]
			if aok != bok || !reflect.DeepEqual(sa, sb) {
				out = append(out, k+"."+sub)
			}
		}
	}
	return out
}

// skippedPatch finds the first commit whose message switches the patch gate off.
func skippedPatch(ctx context.Context, dir, fork, head string) ([]event.CourseRiskItem, error) {
	out, err := runGit(ctx, gitCall{dir: dir, limit: 64 << 10, args: []string{"log", "--reverse", "--no-show-signature",
		"--no-color", "-F", "--grep=" + skipPatch, "--format=%H %s", fork + ".." + head, "--"}})
	if err != nil {
		return nil, err
	}
	sha, subject, _ := strings.Cut(firstLine(string(out)), " ")
	if len(sha) < 7 {
		return nil, nil
	}
	return []event.CourseRiskItem{{Kind: event.CourseRiskKindPatchSkipped, Where: sha[:7], Name: subject}}, nil
}

var (
	goTestHead = regexp.MustCompile(`^func (Test\w+)\(`)
	uiTestHead = regexp.MustCompile(`^\s*(it|test)(\(|\.each[(<])`)
	riskHunk   = regexp.MustCompile(`^@@ -\d+(?:,(\d+))? \+\d+(?:,(\d+))? @@`)
)

// testHead reports whether line begins a test in file.
func testHead(file, line string) bool {
	if strings.HasSuffix(file, ".go") {
		m := goTestHead.FindStringSubmatch(line)
		return m != nil && m[1] != "TestMain"
	}
	return uiTestHead.MatchString(line)
}

// removedTests counts the test heads the range removes and adds. A test moved or renamed is both, so only more
// removed than added says that tests went.
func removedTests(ctx context.Context, dir, fork, head string) ([]event.CourseRiskItem, error) {
	patch, err := runGit(ctx, gitCall{dir: dir, limit: riskPatch, args: []string{"diff", "-U0", "-M", "--no-ext-diff",
		"--no-textconv", "--text", "--no-color", "--src-prefix=a/", "--dst-prefix=b/", fork, head, "--",
		"*_test.go", "*.test.ts", "*.test.tsx"}})
	if err != nil {
		return nil, err
	}
	if len(patch) > riskPatch {
		return nil, errRiskCut // a count over half the diff would be a false one
	}
	var file string
	var removed, added, minus, plus int
	in := map[string]bool{}
	for raw := range bytes.Lines(patch) {
		line := strings.TrimSuffix(string(raw), "\n")
		// The hunk header's counts tell a removed line "-- a/x" from a file header.
		switch {
		case minus > 0 && line[:min(1, len(line))] == "-":
			minus--
			if testHead(file, line[1:]) {
				removed++
				in[file] = true
			}
		case plus > 0 && line[:min(1, len(line))] == "+":
			plus--
			if testHead(file, line[1:]) {
				added++
			}
		case strings.HasPrefix(line, "--- "):
			file = patchPath(line[4:], "a/")
		case strings.HasPrefix(line, "+++ "):
			if p := patchPath(line[4:], "b/"); p != "/dev/null" {
				file = p
			}
		default:
			if m := riskHunk.FindStringSubmatch(line); m != nil {
				minus, plus = hunkLines(m[1]), hunkLines(m[2])
			}
		}
	}
	if removed <= added {
		return nil, nil
	}
	files := slices.Sorted(maps.Keys(in))
	it := event.CourseRiskItem{Kind: event.CourseRiskKindTestsRemoved, Where: files[0],
		Removed: removed, Added: added, Files: files}
	if len(files) > riskFiles {
		it.Files, it.More = files[:riskFiles], len(files)-riskFiles
	}
	return []event.CourseRiskItem{it}, nil
}

// hunkLines is a hunk header's line count: absent means 1.
func hunkLines(s string) int {
	if s == "" {
		return 1
	}
	n, _ := strconv.Atoi(s)
	return n
}

// patchPath is the path of a patch's file header: git ends one that holds a space with a tab, and quotes one with
// control characters.
func patchPath(s, prefix string) string {
	s = strings.TrimSuffix(s, "\t")
	if u, err := strconv.Unquote(s); err == nil {
		s = u
	}
	return strings.TrimPrefix(s, prefix)
}

// addedDependencies compares the direct dependencies of every changed go.mod and package.json: only a new name
// counts, one no manifest of its kind had at the fork point, never a new version, and an npm package's value that names
// a source none of them had for it. A manifest that does not parse at an end is skipped.
func addedDependencies(ctx context.Context, dir, fork, head string) ([]event.CourseRiskItem, error) {
	list, err := runGit(ctx, gitCall{dir: dir, limit: riskFile, args: []string{"diff", "--name-only", "-z", "--no-renames",
		"--diff-filter=AM", fork, head, "--", ":(glob)**/go.mod", ":(glob)**/package.json"}})
	if err != nil {
		return nil, err
	}
	changed := slices.DeleteFunc(splitNUL(list), func(p string) bool { return manifestReader(p) == nil })
	if len(changed) == 0 {
		return nil, nil
	}
	known, broken, err := knownDependencies(ctx, dir, fork)
	if err != nil {
		return nil, err
	}
	var out []event.CourseRiskItem
	for _, p := range changed {
		is, _, err := blobAt(ctx, dir, head, p)
		if err != nil {
			return nil, err
		}
		direct, _, ok := manifestReader(p)(is)
		if !ok || broken[p] {
			continue
		}
		for name, version := range direct {
			had := known[dependencyKey(p, name)]
			swapped := path.Base(p) == "package.json" && npmSource.MatchString(version) && !slices.Contains(had, version)
			if len(had) == 0 || swapped {
				out = append(out, event.CourseRiskItem{Kind: event.CourseRiskKindDependencyAdded, Where: p, Name: name, To: version})
			}
		}
	}
	return out, nil
}

// manifestReader reads the manifest at p; nil when p is none, or an installed package's.
func manifestReader(p string) func([]byte) (direct, all map[string]string, ok bool) {
	switch {
	case slices.Contains(strings.Split(p, "/"), "node_modules"):
		return nil
	case path.Base(p) == "go.mod":
		return goDeps
	case path.Base(p) == "package.json":
		return npmDeps
	}
	return nil
}

// dependencyKey is a dependency by its manifest's kind and its name, a Go module's without the major version: the next
// major is the same module.
func dependencyKey(manifest, name string) string {
	kind := path.Base(manifest)
	if kind == "go.mod" {
		major := goMajor
		if strings.HasPrefix(name, "gopkg.in/") {
			major = gopkgMajor
		}
		name = major.ReplaceAllString(name, "")
	}
	return kind + " " + name
}

var (
	goMajor    = regexp.MustCompile(`/v\d+$`)
	gopkgMajor = regexp.MustCompile(`\.v\d+$`)
	// npmSource matches a package.json value that is no version of the registry's package: an alias, a git host or URL,
	// a tarball, a path; "owner/repo" is GitHub's.
	npmSource = regexp.MustCompile(`(?i)^(npm|file|https?|ssh|git(\+\w+)?|github|gitlab|bitbucket|gist):|^git@|^[\w.~-]*/`)
)

// knownDependencies is what the manifests of commit rev name, by dependencyKey, each with the versions they give it,
// and the manifests that do not parse.
func knownDependencies(ctx context.Context, dir, rev string) (known map[string][]string, broken map[string]bool, err error) {
	tree, err := runGit(ctx, gitCall{dir: dir, limit: riskPatch, args: []string{"ls-tree", "-r", "-z", "--full-tree", rev}})
	if err != nil {
		return nil, nil, err
	}
	if len(tree) > riskPatch {
		return nil, nil, errRiskTree
	}
	var paths []string
	var ids bytes.Buffer
	for _, entry := range splitNUL(tree) {
		meta, p, _ := strings.Cut(entry, "\t")
		if f := strings.Fields(meta); len(f) == 3 && f[1] == "blob" && manifestReader(p) != nil {
			paths = append(paths, p)
			ids.WriteString(f[2] + "\n")
		}
	}
	known, broken = map[string][]string{}, map[string]bool{}
	if len(paths) == 0 {
		return known, broken, nil
	}
	blobs, err := runGit(ctx, gitCall{dir: dir, limit: riskPatch, stdin: ids.Bytes(),
		args: []string{"cat-file", "--batch=%(objectsize)"}})
	if err != nil {
		return nil, nil, err
	}
	if len(blobs) > riskPatch {
		return nil, nil, errRiskTree
	}
	for _, p := range paths {
		header, rest, _ := bytes.Cut(blobs, []byte("\n"))
		size, err := strconv.Atoi(string(header))
		if err != nil || size < 0 || size >= len(rest) { // a newline follows the content
			return nil, nil, fmt.Errorf("git cat-file: no content for %s", p)
		}
		_, all, ok := manifestReader(p)(rest[:size])
		blobs = rest[size+1:]
		if !ok {
			broken[p] = true
		}
		for name, version := range all {
			key := dependencyKey(p, name)
			known[key] = append(known[key], version)
		}
	}
	return known, broken, nil
}

// goDeps reads go.mod's modules: the direct ones, and all of them. A replace that points at a module brings that one
// in, one that points at a directory (it has no version) none.
func goDeps(b []byte) (direct, all map[string]string, ok bool) {
	direct, all = map[string]string{}, map[string]string{}
	if len(b) > riskFile {
		return nil, nil, false
	}
	block := ""
	for raw := range bytes.Lines(b) {
		line, comment, _ := strings.Cut(string(raw), "//")
		f := strings.Fields(strings.ReplaceAll(line, "(", " ( "))
		verb := block
		switch {
		case len(f) == 0:
			continue
		case f[0] == ")":
			block = ""
			continue
		case block == "" && len(f) > 1 && f[1] == "(":
			block = f[0]
			continue
		case block == "":
			verb, f = f[0], f[1:]
		}
		if verb == "require" && len(f) >= 2 {
			name := strings.Trim(f[0], "\"`")
			all[name] = f[1]
			if c := strings.TrimSpace(comment); c != "indirect" && !strings.HasPrefix(c, "indirect;") {
				direct[name] = f[1]
			}
		}
		if to := slices.Index(f, "=>"); verb == "replace" && to >= 0 && len(f) == to+3 {
			name := strings.Trim(f[to+1], "\"`")
			all[name], direct[name] = f[to+2], f[to+2]
		}
	}
	return direct, all, true
}

// npmDeps reads package.json's dependencies, devDependencies and optionalDependencies, all of them direct.
func npmDeps(b []byte) (direct, all map[string]string, ok bool) {
	if len(b) == 0 {
		return nil, nil, true
	}
	var m struct {
		Dependencies         map[string]string `json:"dependencies"`
		DevDependencies      map[string]string `json:"devDependencies"`
		OptionalDependencies map[string]string `json:"optionalDependencies"`
	}
	if len(b) > riskFile || json.Unmarshal(b, &m) != nil {
		return nil, nil, false
	}
	all = map[string]string{}
	maps.Copy(all, m.DevDependencies)
	maps.Copy(all, m.Dependencies)
	maps.Copy(all, m.OptionalDependencies) // npm's own order: an optional one wins
	return all, all, true
}
