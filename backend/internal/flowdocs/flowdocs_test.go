package flowdocs

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// The set is never empty and holds the architecture.
func TestFiles(t *testing.T) {
	names, err := fs.Glob(Files(), "*.md")
	if err != nil || len(names) == 0 {
		t.Fatalf("embedded docs %v, %v; want at least one", names, err)
	}
	if !slices.Contains(names, "architecture.md") {
		t.Errorf("embedded docs hold no architecture.md: %v", names)
	}
}

// TestDocsCopyIsTheRepoOne keeps the copy equal to the repo's docs: the same top-level *.md, byte for byte, in both
// directions (a file removed from docs/ must go from the copy too). FLOWDOCS_UPDATE=1 rewrites the copy instead —
// adds, overwrites, removes — as SCHEMADOC_UPDATE and CONTRACTGEN_UPDATE do.
func TestDocsCopyIsTheRepoOne(t *testing.T) {
	const root = "../../../docs"
	want, err := filepath.Glob(filepath.Join(root, "*.md"))
	if err != nil {
		t.Fatal(err)
	}
	repo := map[string][]byte{}
	for _, p := range want {
		b, err := os.ReadFile(p) //nolint:gosec // the repository's own docs
		if err != nil {
			t.Fatal(err)
		}
		repo[filepath.Base(p)] = b
	}
	held, err := fs.Glob(Files(), "*.md")
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv("FLOWDOCS_UPDATE") != "" {
		if err := os.MkdirAll("docs", 0o755); err != nil {
			t.Fatal(err)
		}
		for name, b := range repo {
			if err := os.WriteFile(filepath.Join("docs", name), b, 0o644); err != nil { //nolint:gosec // the copy
				t.Fatal(err)
			}
		}
		for _, name := range held {
			if _, ok := repo[name]; !ok {
				if err := os.Remove(filepath.Join("docs", name)); err != nil {
					t.Fatal(err)
				}
			}
		}
		return
	}
	fix := "run FLOWDOCS_UPDATE=1 go test ./internal/flowdocs/"
	for _, name := range held {
		want, ok := repo[name]
		if !ok {
			t.Errorf("internal/flowdocs/docs/%s is not in docs/: %s", name, fix)
			continue
		}
		got, err := fs.ReadFile(Files(), name)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(want) {
			t.Errorf("internal/flowdocs/docs/%s differs from docs/%s: %s", name, name, fix)
		}
	}
	for name := range repo {
		if !slices.Contains(held, name) {
			t.Errorf("internal/flowdocs/docs/ holds no %s: %s", name, fix)
		}
	}
}
