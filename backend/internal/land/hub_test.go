package land

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"
)

// The real gh calls: a merge names the head it is for, else GitHub merges whatever the branch holds by then, and every
// field a landing refuses by arrives.
func TestGhCLI(t *testing.T) {
	bin := t.TempDir()
	args := filepath.Join(bin, "args")
	script := `#!/bin/sh
printf '%s\n' "$@" > "` + args + `"
echo '{"number":7,"state":"OPEN","isDraft":true,"isCrossRepository":true,"headRefName":"pr7","headRefOid":"abc","baseRefName":"dev"}'
`
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o700); err != nil { //nolint:gosec // it must be executable
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	g := ghCLI{dir: t.TempDir(), timeout: 30 * time.Second}
	ctx := waittest.Context(t)

	if err := g.merge(ctx, 7, "--rebase", "abc"); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(args) //nolint:gosec // this test's own file
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"pr", "merge", "7", "--rebase", "--match-head-commit", "abc"}
	if got := strings.Split(strings.TrimSpace(string(b)), "\n"); !slices.Equal(got, want) {
		t.Errorf("gh %q, want %q", got, want)
	}

	p, err := g.view(ctx, 7)
	if err != nil {
		t.Fatal(err)
	}
	if want := (pull{Number: 7, State: "OPEN", Draft: true, Fork: true, Branch: "pr7", Head: "abc", Base: "dev"}); p != want {
		t.Errorf("view %+v, want %+v", p, want)
	}
}
