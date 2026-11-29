package adapterkit_test

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"

	"github.com/trick77/flow/internal/adapterkit"
)

// pullRequestFixture holds the cases the sidecar suite reads too: one fixture, so the two adapters cannot drift apart.
const pullRequestFixture = "../../../contract/fixtures/pullrequest.jsonl"

// pullRequestCase is one line of it: out is what the sidecar's pullRequestRef returns for command and output, null
// when the output names no pull request.
type pullRequestCase struct {
	Case    string `json:"case"`
	Command string `json:"command"`
	Output  string `json:"output"`
	Out     *struct {
		Repo   string `json:"repo"`
		Number int    `json:"number"`
	} `json:"out"`
}

// TestPullRequestFixture checks every case of contract/fixtures/pullrequest.jsonl against the Go rule; the sidecar's
// suite checks the same lines against its own.
func TestPullRequestFixture(t *testing.T) {
	data, err := os.ReadFile(pullRequestFixture)
	if err != nil {
		t.Fatal(err)
	}
	named, unnamed := 0, 0
	for _, line := range bytes.Split(data, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var c pullRequestCase
		if err := json.Unmarshal(line, &c); err != nil {
			t.Fatalf("%s: %v", line, err)
		}
		if c.Out == nil {
			unnamed++
		} else {
			named++
		}
		t.Run(c.Case, func(t *testing.T) {
			repo, number, ok := adapterkit.PullRequest(c.Command, c.Output)
			if c.Out == nil {
				if ok {
					t.Fatalf("PullRequest(%q, %q) = %q, %d; want nothing", c.Command, c.Output, repo, number)
				}
				return
			}
			if !ok || repo != c.Out.Repo || number != c.Out.Number {
				t.Fatalf("PullRequest(%q, %q) = %q, %d, %t; want %q, %d", c.Command, c.Output, repo, number, ok,
					c.Out.Repo, c.Out.Number)
			}
		})
	}
	// Both halves of the rule need a case: a command that counts and one that does not.
	if named == 0 || unnamed == 0 {
		t.Errorf("fixture carries %d matching and %d empty cases, want both", named, unnamed)
	}
}
