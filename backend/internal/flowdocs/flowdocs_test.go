package flowdocs

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// repoRoot is the repository, seen from this package: the tests below read its sources, never the embed (empty in
// tests).
const repoRoot = "../../.."

// gap is what may stand between a file's name and its section: spaces, or a line's end with the next line's comment
// marker.
const gap = `(?:[ \t]|\r?\n[ \t]*(?://+|#+|\*|--)?)+`

var (
	// docPath is a doc named by its path in the repository.
	docPath = regexp.MustCompile(`\bdocs/[A-Za-z0-9_/-]+\.md\b`)

	// docSection is a section named in double quotes right after its file: `docs/<name>.md, "Title"`, `<name>.md
	// "Title"`, `docs/<name>.md ("Title")`, the file in backticks or not, a line break anywhere between or inside the
	// title. Quotes there mean a heading. Not checked: a phrase in quotes further on, a second section after the
	// first, and a name without quotes, the form for a paragraph's bold lead (`docs/<name>.md, Lead`).
	docSection = regexp.MustCompile("(?:\\bdocs/)?\\b([A-Za-z0-9_-]+)\\.md`?,?" + gap + `\(?\\?"([^"\\]+)\\?"`)

	gapRun  = regexp.MustCompile(gap)
	heading = regexp.MustCompile(`(?m)^#{1,6} +(?:\d+\. +)?(.+?)[ \t]*$`)
	fenced  = regexp.MustCompile("(?ms)^```.*?^```[ \t]*$")
)

// The set is readable in a build without docs too: only the image build and `make build` copy them in.
func TestFiles_readable(t *testing.T) {
	if _, err := fs.ReadDir(Files(), "."); err != nil {
		t.Fatal(err)
	}
}

// Every docs file named in the repository exists, and every section named right after one is a heading there: a
// reference that misses is noticed by nobody until somebody needs it. Applied migrations are never edited,
// docs/history tells of the repository as it was and docs/ideas/mocks show made-up sessions: all left out.
func TestDocReferences_hit(t *testing.T) {
	headings := map[string]map[string]bool{} // by file name without .md; nil: no such file
	of := func(name string) map[string]bool {
		if set, ok := headings[name]; ok {
			return set
		}
		var set map[string]bool
		if text, err := os.ReadFile(filepath.Join(repoRoot, "docs", name+".md")); err == nil {
			set = map[string]bool{}
			for _, m := range heading.FindAllSubmatch(fenced.ReplaceAll(text, nil), -1) {
				set[string(m[1])] = true
			}
		}
		headings[name] = set
		return set
	}

	sections := 0
	for _, path := range sources(t) {
		text, err := os.ReadFile(filepath.Join(repoRoot, path))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(text, []byte(".md")) || bytes.IndexByte(text, 0) >= 0 {
			continue // nothing named, which spares most files the patterns; or binary
		}
		line := func(at int) int { return 1 + bytes.Count(text[:at], []byte("\n")) }
		for _, m := range docPath.FindAllIndex(text, -1) {
			doc := string(text[m[0]:m[1]])
			if _, err := os.Stat(filepath.Join(repoRoot, doc)); err != nil {
				t.Errorf("%s:%d: %s does not exist", path, line(m[0]), doc)
			}
		}
		for _, m := range docSection.FindAllSubmatchIndex(text, -1) {
			name := string(text[m[2]:m[3]])
			title := gapRun.ReplaceAllString(string(text[m[4]:m[5]]), " ")
			set := of(name)
			if set == nil {
				if !bytes.HasPrefix(text[m[0]:], []byte("docs/")) {
					t.Errorf("%s:%d: %s.md (%q) is no file in docs/", path, line(m[0]), name, title)
				}
				continue // with docs/ in front the loop above has said it
			}
			sections++
			if !set[title] {
				t.Errorf("%s:%d: docs/%s.md has no heading %q", path, line(m[0]), name, title)
			}
		}
	}
	if sections == 0 {
		t.Error("no reference to a section found: the patterns or the paths are wrong")
	}
}

// Every doc can be read in one go by an agent: Claude Code's Read tool refuses a file above 256 KB, and 100 KB keeps
// headroom. events.md is one contract, most of it tables that refer to each other, and stays whole.
func TestDocs_size(t *testing.T) {
	const limit = 100 * 1024
	docs, err := filepath.Glob(filepath.Join(repoRoot, "docs", "*.md"))
	if err != nil {
		t.Fatal(err)
	}
	if len(docs) == 0 {
		t.Fatal("no docs found")
	}
	for _, path := range docs {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if name := filepath.Base(path); name != "events.md" && info.Size() >= limit {
			t.Errorf("docs/%s:1: %d bytes, the limit is %d: split it by area", name, info.Size(), limit)
		}
	}
}

// sources lists the files a reference may stand in, relative to the repository: the source trees and the markdown at
// its root.
func sources(t *testing.T) []string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(repoRoot, "*.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"backend", "ui/src", "sidecar/src", "contract", "deploy", "docs"} {
		err := filepath.WalkDir(filepath.Join(repoRoot, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				switch rel := relative(t, path); {
				case d.Name() == "node_modules", d.Name() == "dist", d.Name() == ".git",
					rel == "backend/internal/store/migrations", rel == "docs/history", rel == "docs/ideas/mocks",
					rel == "backend/internal/flowdocs/docs": // a build's copy of docs/
					return fs.SkipDir
				}
				return nil
			}
			if d.Type().IsRegular() {
				paths = append(paths, path)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for i, path := range paths {
		paths[i] = relative(t, path)
	}
	return paths
}

func relative(t *testing.T, path string) string {
	t.Helper()
	rel, err := filepath.Rel(repoRoot, path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(rel, string(filepath.Separator), "/")
}
