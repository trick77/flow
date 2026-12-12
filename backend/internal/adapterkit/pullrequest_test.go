package adapterkit_test

import (
	"testing"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/contractfixture"
)

// pullRequestCase is one line of contract/fixtures/pullrequest.jsonl, which the sidecar suite reads too: out is what
// the sidecar's pullRequestRef returns for command and output, null when the output names no pull request.
type pullRequestCase struct {
	Case    string `json:"case"`
	Command string `json:"command"`
	Output  string `json:"output"`
	Out     *struct {
		Repo   string `json:"repo"`
		Number int    `json:"number"`
	} `json:"out"`
}

// TestPullRequestFixture checks every case of the fixture against the Go rule: one fixture, so the two adapters
// cannot drift apart.
func TestPullRequestFixture(t *testing.T) {
	for _, c := range contractfixture.Lines[pullRequestCase](t, "pullrequest.jsonl") {
		repo, number, ok := adapterkit.PullRequest(c.Command, c.Output)
		switch {
		case c.Out == nil && ok:
			t.Errorf("%s: %q, %d; want nothing", c.Case, repo, number)
		case c.Out != nil && (!ok || repo != c.Out.Repo || number != c.Out.Number):
			t.Errorf("%s: %q, %d, %t; want %q, %d", c.Case, repo, number, ok, c.Out.Repo, c.Out.Number)
		}
	}
}
