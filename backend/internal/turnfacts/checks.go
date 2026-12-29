package turnfacts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/trick77/flow/internal/event"
)

const (
	// CheckRunsDir is where ship leaves one record per gate run, in the worktree's git dir (ship's check.RunsDir).
	CheckRunsDir = "ship/runs"
	// gatedDir holds an empty file per HEAD whose passing, clean record was taken, named by the full SHA; in the
	// worktree's git dir too.
	gatedDir = "flow/gated"
	// maxRecord caps one record read; ship's hold a few KiB, a larger file is not one of them.
	maxRecord = 256 << 10
	// MaxCheckFailures caps a run's failed tests in its event: a run where everything broke names no flaky test, and
	// the event must stay well inside the log's line limit.
	MaxCheckFailures = 100
	// maxCheckText caps a test's name, scope or step.
	maxCheckText = 300
)

// CheckRun is one gate run's record turned into its event, and the file it came from: the caller deletes the file
// once the event is written (RemoveCheckRuns), so a run is neither lost nor written twice.
type CheckRun struct {
	Event event.CheckRan
	Path  string
}

// record is ship's run record as it writes it (ship internal/check.Record).
type record struct {
	Head    string    `json:"head"`
	Dirty   bool      `json:"dirty"`
	Started time.Time `json:"started"`
	Ended   time.Time `json:"ended"`
	Result  string    `json:"result"`
	Steps   []struct {
		Name   string `json:"name"`
		Status string `json:"status"`
	} `json:"steps"`
	Failed []struct {
		Step  string `json:"step"`
		Scope string `json:"scope"`
		Name  string `json:"name"`
	} `json:"failed"`
}

// CheckRuns reads the gate runs ship recorded in the worktree at dir since they were last taken, oldest first. A
// record that does not read as one (cut, foreign, an unknown result) comes back with an empty Event.Repo: the caller
// deletes it unwritten. A passing, clean run's HEAD is marked first, so GateRan still knows it once the record is
// deleted; a run whose mark fails is left out and stays for the next call.
func CheckRuns(ctx context.Context, dir, repo string) ([]CheckRun, error) {
	paths, err := records(ctx, dir)
	if err != nil || len(paths) == 0 {
		return nil, err
	}
	marks, err := gitPath(ctx, dir, "--git-path", gatedDir)
	if err != nil {
		return nil, err
	}
	out := make([]CheckRun, 0, len(paths))
	var errs []error
	for _, p := range paths {
		ev, err := readRecord(p, repo)
		if err != nil {
			ev = event.CheckRan{}
		}
		if passedClean(ev) {
			if err := mark(marks, ev.Head); err != nil {
				errs = append(errs, err)
				continue
			}
		}
		out = append(out, CheckRun{Event: ev, Path: p})
	}
	return out, errors.Join(errs...)
}

// passedClean: the run says its HEAD passes the gate. A dirty one checked something else. The head becomes a file name
// and a record can hold anything: only a full SHA counts.
func passedClean(ev event.CheckRan) bool {
	return ev.Result == event.CheckResultPass && !ev.Dirty && hexRE.MatchString(ev.Head)
}

func mark(dir, head string) error {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, head), nil, 0o600)
}

// GateRan reports whether a passing, clean gate run on head (a full SHA) is on record in the worktree at dir: one of
// ship's records not taken yet, or the mark a taken one left. The records come first: one taken meanwhile has left
// its mark by then.
func GateRan(ctx context.Context, dir, head string) (bool, error) {
	if !hexRE.MatchString(head) {
		return false, nil
	}
	paths, err := records(ctx, dir)
	if err != nil {
		return false, err
	}
	for _, p := range paths {
		if ev, err := readRecord(p, ""); err == nil && ev.Head == head && passedClean(ev) {
			return true, nil
		}
	}
	marks, err := gitPath(ctx, dir, "--git-path", gatedDir)
	if err != nil {
		return false, err
	}
	if _, err = os.Stat(filepath.Join(marks, head)); errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// NoGateRun is what the agent reads when GateRan is false for a pushed HEAD; head names it.
func NoGateRun(head string) string {
	return "HEAD " + head + " was pushed but no gate run is on record here (pushed before the hook was installed, or " +
		"from elsewhere): run `make check` on the committed tree"
}

// records are the paths of ship's records in the worktree at dir, oldest first. Files ship is still writing (a dot
// name, renamed when done) are left alone.
func records(ctx context.Context, dir string) ([]string, error) {
	p, err := gitPath(ctx, dir, "--git-path", CheckRunsDir)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if e.Type().IsRegular() && strings.HasSuffix(e.Name(), ".json") && !strings.HasPrefix(e.Name(), ".") {
			names = append(names, e.Name())
		}
	}
	slices.Sort(names) // ship names them by start in nanoseconds, same width: name order is time order
	for i, n := range names {
		names[i] = filepath.Join(p, n)
	}
	return names, nil
}

func readRecord(path, repo string) (event.CheckRan, error) {
	f, err := os.Open(path) //nolint:gosec // a file in the worktree's own git dir
	if err != nil {
		return event.CheckRan{}, err
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return event.CheckRan{}, err
	}
	if st.Size() > maxRecord {
		return event.CheckRan{}, fmt.Errorf("check run record %s: %d bytes", path, st.Size())
	}
	var r record
	if err := json.NewDecoder(f).Decode(&r); err != nil {
		return event.CheckRan{}, err
	}
	res := event.CheckResult(r.Result)
	if (res != event.CheckResultPass && res != event.CheckResultFail) || r.Started.IsZero() {
		return event.CheckRan{}, fmt.Errorf("check run record %s: result %q", path, r.Result)
	}
	ev := event.CheckRan{Repo: repo, Head: cut(r.Head), Dirty: r.Dirty, Started: r.Started.UTC(), Ended: r.Ended.UTC(),
		Result: res, Steps: []event.CheckStep{}}
	for _, s := range r.Steps {
		st := event.CheckStatus(s.Status)
		if st != event.CheckStatusPass && st != event.CheckStatusFail && st != event.CheckStatusSkipped {
			continue
		}
		ev.Steps = append(ev.Steps, event.CheckStep{Name: cut(s.Name), Status: st})
	}
	for _, x := range r.Failed {
		if len(ev.Failed) == MaxCheckFailures {
			break
		}
		ev.Failed = append(ev.Failed, event.CheckFailure{Step: cut(x.Step), Scope: cut(x.Scope), Name: cut(x.Name)})
	}
	return ev, nil
}

// cut keeps the first maxCheckText bytes, a character split there dropped.
func cut(s string) string {
	if len(s) <= maxCheckText {
		return s
	}
	return strings.ToValidUTF8(s[:maxCheckText], "")
}

// RemoveCheckRuns deletes records once their events are written (or found unreadable). The marks CheckRuns left stay.
func RemoveCheckRuns(runs []CheckRun) error {
	var errs []error
	for _, r := range runs {
		if err := os.Remove(r.Path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
