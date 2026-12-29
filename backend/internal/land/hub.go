package land

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"
)

// ghCLI is GitHub through gh, in the worktree at dir.
type ghCLI struct {
	dir     string
	timeout time.Duration // of each call
}

func (g ghCLI) view(ctx context.Context, pr int) (pull, error) {
	out, err := output(ctx, g.timeout, g.dir, "gh", "pr", "view", strconv.Itoa(pr), "--json",
		"number,state,isDraft,isCrossRepository,headRefName,headRefOid,baseRefName")
	if err != nil {
		return pull{}, err
	}
	var p pull
	if err := json.Unmarshal([]byte(out), &p); err != nil {
		return pull{}, fmt.Errorf("gh pr view: %w", err)
	}
	return p, nil
}

func (g ghCLI) merge(ctx context.Context, pr int, method, head string) error {
	_, err := output(ctx, g.timeout, g.dir, "gh", "pr", "merge", strconv.Itoa(pr), method, "--match-head-commit", head)
	return err
}
