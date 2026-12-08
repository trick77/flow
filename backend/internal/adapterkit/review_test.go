package adapterkit_test

import (
	"strings"
	"testing"

	"github.com/trick77/flow/internal/adapterkit"
)

// Each text asks for the files not read, then for the end block its report is read by.
func TestReviewPrompts(t *testing.T) {
	t.Parallel()
	for block, prompt := range map[string]string{
		"\nOBJECTIONS: <n>\n": adapterkit.PlanReviewerPrompt,
		"\nFINDINGS: <n>\n":   adapterkit.ReviewerPrompt,
	} {
		block = "\nA file you could not read: name it in your report.\nEnd with exactly this block:" + block
		if !strings.Contains(prompt, block) {
			t.Errorf("no %q in %q", block, prompt)
		}
	}
}
