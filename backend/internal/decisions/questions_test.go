package decisions

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/decide"
)

// liveEnv set to 1 lets TestOpenDecisionLive call the real model.
const liveEnv = "BACKEND_DECISIONS_LIVE"

// liveClient is the server's own decision model (BACKEND_DECISION_MODEL and llmwire's key for it); without liveEnv the
// test is skipped.
func liveClient(t *testing.T) *decide.Client {
	t.Helper()
	if os.Getenv(liveEnv) != "1" {
		t.Skip(liveEnv + " is not 1")
	}
	client, err := decide.New(os.Getenv("BACKEND_DECISION_MODEL"), nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if client == nil {
		t.Fatal("BACKEND_DECISION_MODEL unset")
	}
	return client
}

// replyCase is a final reply and whether the agent waits for the owner after it.
type replyCase struct {
	name string
	text string
	asks bool
}

// replyCases reads testdata/replies: yes-*.md waits for the owner, no-*.md does not. no-closing-*.md needs the owner,
// or holds a question among its leftovers, but does not end with one: it never reaches the model (closing_test.go).
func replyCases(t *testing.T) []replyCase {
	t.Helper()
	files, err := filepath.Glob("testdata/replies/*.md")
	if err != nil {
		t.Fatal(err)
	}
	var out []replyCase
	yes := 0
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		c := replyCase{name: strings.TrimSuffix(filepath.Base(f), ".md"), text: strings.TrimSpace(string(b))}
		c.asks = strings.HasPrefix(c.name, "yes-")
		if !c.asks && !strings.HasPrefix(c.name, "no-") {
			t.Errorf("%s: want a name starting with yes- or no-", f)
		}
		if c.text == "" {
			t.Errorf("%s is empty", f)
		}
		if c.asks {
			yes++
		}
		out = append(out, c)
	}
	if yes == 0 || yes == len(out) {
		t.Fatalf("%d of %d cases ask the owner, want both kinds", yes, len(out))
	}
	return out
}

// scripted answers each question in turn.
type scripted struct {
	answers []scriptedAnswer
	asked   int
}

type scriptedAnswer struct {
	a   decide.Answer
	err error
}

func (s *scripted) Ask(context.Context, string, string, string, decide.Question, string) (decide.Answer, error) {
	x := s.answers[s.asked]
	s.asked++
	return x.a, x.err
}

// The highest answer is the reading, a sure yes ends the asking, one refused or failed question does not hide a sure
// yes of a later one; without a sure yes a failure is the result.
func TestRead(t *testing.T) {
	t.Parallel()
	p := func(v float64) scriptedAnswer { return scriptedAnswer{a: decide.Answer{Probability: v}} }
	no := scriptedAnswer{a: decide.Answer{Refused: true}}
	down := scriptedAnswer{err: errors.New("503")}
	for name, c := range map[string]struct {
		answers []scriptedAnswer
		want    scriptedAnswer
	}{
		"highest":                {answers: []scriptedAnswer{p(0.1), p(0.6), p(0.2)}, want: p(0.6)},
		"sure yes":               {answers: []scriptedAnswer{p(0.1), p(threshold)}, want: p(threshold)},
		"one refused":            {answers: []scriptedAnswer{no, p(0), p(0.3)}, want: p(0.3)},
		"all refused":            {answers: []scriptedAnswer{no, no, no}, want: no},
		"failed, then sure yes":  {answers: []scriptedAnswer{down, p(0.95)}, want: p(0.95)},
		"failed, no sure answer": {answers: []scriptedAnswer{down, p(0.4), p(0)}, want: down},
	} {
		s := &scripted{answers: c.answers}
		got, err := read(t.Context(), s, "s1", "p1", "x")
		if got != c.want.a || !errors.Is(err, c.want.err) || s.asked != len(c.answers) {
			t.Errorf("%s: %+v, %v after %d questions; want %+v after %d", name, got, err, s.asked, c.want,
				len(c.answers))
		}
	}
}

// TestOpenDecisionLive puts the cases to the real model: only its answers say whether the question's wording holds.
// It costs a fraction of a cent and runs only when asked for (liveEnv): the key alone may be exported for the server,
// and a gate must not hang on the network or on a probability.
func TestOpenDecisionLive(t *testing.T) {
	t.Parallel()
	client := liveClient(t)
	for _, c := range replyCases(t) {
		if !closingQuestion(c.text) {
			continue
		}
		t.Run(c.name, func(t *testing.T) {
			a, err := read(t.Context(), client, "", "", c.text)
			if err != nil || a.Refused {
				t.Fatalf("answer = %+v, %v", a, err)
			}
			t.Logf("probability %.2f", a.Probability)
			if got := a.Probability >= threshold; got != c.asks {
				t.Errorf("probability %.2f: asks the owner %t, want %t", a.Probability, got, c.asks)
			}
		})
	}
}
