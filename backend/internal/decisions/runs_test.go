package decisions

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/decide"
)

// runCase is a scheduled run's reported sentence and whether something of the run stayed undone.
type runCase struct {
	text string
	open bool
}

// runCases reads a file of one sentence per line, each after "yes " or "no ".
func runCases(t *testing.T, file string) []runCase {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var out []runCase
	yes := 0
	for line := range strings.Lines(string(b)) {
		word, text, _ := strings.Cut(strings.TrimSpace(line), " ")
		if word != "yes" && word != "no" || text == "" {
			t.Fatalf("%s: %q, want yes or no and a sentence", file, line)
		}
		if word == "yes" {
			yes++
		}
		out = append(out, runCase{text: text, open: word == "yes"})
	}
	if yes == 0 || yes == len(out) {
		t.Fatalf("%d of %d cases left something open, want both kinds", yes, len(out))
	}
	return out
}

func TestRunCases(t *testing.T) {
	t.Parallel()
	runCases(t, "testdata/runs.txt")
}

// asked keeps what the model was asked.
type asked struct {
	scriptedAnswer
	task, session, project, input string
}

func (a *asked) Ask(_ context.Context, task, sessionID, projectID string, _ decide.Question, input string) (decide.Answer,
	error) {
	a.task, a.session, a.project, a.input = task, sessionID, projectID, input
	return a.a, a.err
}

// Only a sure yes is one; a refusal is none, and a failed call says so.
func TestRunLeftOpen(t *testing.T) {
	t.Parallel()
	down := errors.New("503")
	for name, c := range map[string]struct {
		answer scriptedAnswer
		open   bool
	}{
		"sure":      {scriptedAnswer{a: decide.Answer{Probability: runThreshold}}, true},
		"undecided": {scriptedAnswer{a: decide.Answer{Probability: runThreshold - 0.01}}, false},
		"refused":   {scriptedAnswer{a: decide.Answer{Refused: true, Probability: 1}}, false},
		"failed":    {scriptedAnswer{err: down}, false},
	} {
		m := &asked{scriptedAnswer: c.answer}
		open, p, err := RunLeftOpen(t.Context(), m, "s1", "p1", "It was blocked.")
		if open != c.open || !errors.Is(err, c.answer.err) || !c.answer.a.Refused && p != c.answer.a.Probability {
			t.Errorf("%s: %t, %v, %v", name, open, p, err)
		}
		if m.task != "run_left_open" || m.session != "s1" || m.project != "p1" || m.input != "It was blocked." {
			t.Errorf("%s: asked %+v", name, m)
		}
	}
}

// TestRunLeftOpenLive puts the cases to the real model, as TestOpenDecisionLive does. runCasesEnv names a file of more
// of them, one per line as in testdata/runs.txt: the sentences of real runs, which do not belong in the repository.
func TestRunLeftOpenLive(t *testing.T) {
	t.Parallel()
	if os.Getenv(liveEnv) != "1" {
		t.Skip(liveEnv + " is not 1")
	}
	key := os.Getenv(decide.KeyEnv)
	if key == "" {
		t.Fatal(decide.KeyEnv + " unset")
	}
	client, err := decide.New(key, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	cases := runCases(t, "testdata/runs.txt")
	if f := os.Getenv(runCasesEnv); f != "" {
		cases = append(cases, runCases(t, f)...)
	}
	// A few at once: some hundred calls one after another take minutes.
	slots := make(chan struct{}, 4)
	for _, c := range cases {
		t.Run("", func(t *testing.T) {
			t.Parallel()
			slots <- struct{}{}
			defer func() { <-slots }()
			open, p, err := RunLeftOpen(t.Context(), client, "", "", c.text)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("probability %.2f, want %t: %s", p, c.open, c.text)
			if open != c.open {
				t.Errorf("probability %.2f: left open %t, want %t: %s", p, open, c.open, c.text)
			}
		})
	}
}

const runCasesEnv = "BACKEND_DECISIONS_RUNS"
