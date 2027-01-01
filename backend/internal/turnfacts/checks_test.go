package turnfacts

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/trick77/flow/internal/event"
)

// A HEAD counts as gated by a passing, clean run on it alone, and still does once the host took the record.
func TestGateRan(t *testing.T) {
	main := repo(t)
	write(t, main, "ship.yaml", []byte("gate: {}\n"))
	commit(t, main, "one")
	wt := filepath.Join(t.TempDir(), "wt")
	git(t, main, "worktree", "add", "-q", "-b", "feature", wt)
	sha := head(t, wt)
	runs := filepath.Join(strings.TrimSpace(git(t, wt, "rev-parse", "--absolute-git-dir")), "ship", "runs")
	if err := os.MkdirAll(runs, 0o750); err != nil {
		t.Fatal(err)
	}
	for i, c := range []struct {
		name, record string
		ran          bool
	}{
		{"failed", `{"head":"` + sha + `","started":"2026-12-12T10:00:00Z","result":"fail"}`, false},
		{"dirty", `{"head":"` + sha + `","dirty":true,"started":"2026-12-12T10:00:00Z","result":"pass"}`, false},
		{"another HEAD", `{"head":"` + strings.Repeat("a", len(sha)) + `","started":"2026-12-12T10:00:00Z","result":"pass"}`, false},
		{"passed", `{"head":"` + sha + `","started":"2026-12-12T10:00:00Z","result":"pass"}`, true},
	} {
		if err := os.WriteFile(filepath.Join(runs, string(rune('1'+i))+".json"), []byte(c.record), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := push(t, wt).Ran; got != c.ran {
			t.Errorf("%s, on record: %v", c.name, got)
		}
		taken, err := CheckRuns(context.Background(), wt, "o/r")
		if err != nil || len(taken) != 1 {
			t.Fatalf("%s: taken %+v %v", c.name, taken, err)
		}
		if err := RemoveCheckRuns(taken); err != nil {
			t.Fatal(err)
		}
		if got := push(t, wt).Ran; got != c.ran {
			t.Errorf("%s, taken: %v", c.name, got)
		}
	}
	// A record that cannot be read (a file where its directory belongs) is an error, never a gate run.
	marks, err := gitPath(t.Context(), wt, "--git-path", gatedDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(marks); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marks, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if ran, err := GateRan(t.Context(), wt, sha); err == nil || ran {
		t.Errorf("unreadable record: ran %v, %v, want an error", ran, err)
	}
	if s, err := Push(t.Context(), wt, "main"); err == nil {
		t.Errorf("unreadable record: push state %+v, want an error", s)
	}
}

// ship's records in a linked worktree's git dir read oldest first; a broken one comes back empty, a file ship is
// still writing (dot name) is left alone, and removal deletes exactly the ones read.
func TestCheckRuns(t *testing.T) {
	main := repo(t)
	write(t, main, "a", []byte("1"))
	commit(t, main, "one")
	wt := filepath.Join(t.TempDir(), "wt")
	git(t, main, "worktree", "add", "-q", "-b", "feature", wt)
	ctx := context.Background()
	if runs, err := CheckRuns(ctx, wt, "o/r"); err != nil || len(runs) != 0 {
		t.Fatalf("no records yet: %v %v", runs, err)
	}
	dir := filepath.Join(strings.TrimSpace(git(t, wt, "rev-parse", "--absolute-git-dir")), "ship", "runs")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("é", 400)
	files := map[string]string{
		"1797000000000000002.json": `{"head":"h2","started":"2026-12-12T10:01:00Z","ended":"2026-12-12T10:02:00Z",` +
			`"result":"pass","steps":[{"name":"go test","status":"pass"},{"name":"x","status":"weird"}]}`,
		"1797000000000000001.json": `{"head":"h1","dirty":true,"started":"2026-12-12T10:00:00Z","ended":"2026-12-12T10:00:30Z",` +
			`"result":"fail","steps":[{"name":"go test","status":"fail"}],` +
			`"failed":[{"step":"go test","scope":"p","name":"TestX"},{"step":"go test","scope":"p","name":"` + long + `"}]}`,
		"1797000000000000003.json":  `{"head":"h3","result":"maybe"}`,
		".1797000000000000004.json": `{}`,
	}
	for n, s := range files {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	runs, err := CheckRuns(ctx, wt, "o/r")
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 3 {
		t.Fatalf("%d runs: %+v", len(runs), runs)
	}
	first, second, broken := runs[0].Event, runs[1].Event, runs[2].Event
	if first.Repo != "o/r" || first.Head != "h1" || !first.Dirty || first.Result != event.CheckResultFail ||
		!first.Started.Equal(time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)) || len(first.Failed) != 2 ||
		first.Failed[0] != (event.CheckFailure{Step: "go test", Scope: "p", Name: "TestX"}) {
		t.Fatalf("first: %+v", first)
	}
	if n := first.Failed[1].Name; len(n) > maxCheckText || !strings.HasPrefix(long, n) || n == "" {
		t.Fatalf("long name cut to %d bytes", len(n))
	}
	if second.Head != "h2" || second.Dirty || second.Result != event.CheckResultPass || len(second.Steps) != 1 {
		t.Fatalf("second: %+v", second)
	}
	if broken.Repo != "" {
		t.Fatalf("broken record read as %+v", broken)
	}
	if err := RemoveCheckRuns(runs); err != nil {
		t.Fatal(err)
	}
	left, err := os.ReadDir(dir)
	if err != nil || len(left) != 1 || left[0].Name() != ".1797000000000000004.json" {
		t.Fatalf("left %v %v", left, err)
	}
}
