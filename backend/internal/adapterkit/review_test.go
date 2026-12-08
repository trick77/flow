package adapterkit_test

import (
	"strings"
	"testing"

	"github.com/trick77/flow/internal/adapterkit"
)

// The text says that there are no tools, and ends with the block its report is read by.
func TestPlanReviewerPrompt(t *testing.T) {
	t.Parallel()
	for _, want := range []string{"You have no tools:", "\nYour whole answer is this block:\nOBJECTIONS: <n>\n"} {
		if !strings.Contains(adapterkit.PlanReviewerPrompt, want) {
			t.Errorf("no %q in %q", want, adapterkit.PlanReviewerPrompt)
		}
	}
}
