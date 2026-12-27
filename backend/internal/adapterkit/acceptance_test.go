package adapterkit_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/adapterkit"
)

func TestAcceptanceCriteria(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		spec string
		want []adapterkit.Criterion
	}{
		"none":            {"# Plan\n\nAC-1: not in a section", nil},
		"section, no ids": {"## Acceptance criteria\n- it works", nil},
		"list": {"# Plan\n## Acceptance criteria\n\n- AC-1: The toggle is kept (check: theme.test.ts)\n- **AC-2:** Two\n  lines\n" +
			"  - Check: look\n\n1. **AC-3** Three\n\ntext after\n## Units\n- AC-4: not one",
			[]adapterkit.Criterion{{ID: "AC-1", Text: "The toggle is kept (check: theme.test.ts)"},
				{ID: "AC-2", Text: "Two lines Check: look"}, {ID: "AC-3", Text: "Three"}}},
		"bare lines, a repeated number, a subheading": {"### 4. Acceptance Criteria\nAC-1 – One\nAC-1: again\n#### Later\nAC-2. Two",
			[]adapterkit.Criterion{{ID: "AC-1", Text: "One"}, {ID: "AC-2", Text: "Two"}}},
		"a comment in a code block": {"## Acceptance criteria\n- AC-1: One\n  ```sh\n  # run it\n# at the margin\n  ```\n- AC-2: Two",
			[]adapterkit.Criterion{{ID: "AC-1", Text: "One"}, {ID: "AC-2", Text: "Two"}}},
		"a section without any first": {"## Changes to the acceptance criteria\nTwo are new.\n## Acceptance criteria\n- AC-1: One",
			[]adapterkit.Criterion{{ID: "AC-1", Text: "One"}}},
	} {
		if got := adapterkit.AcceptanceCriteria(c.spec); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
	}
	long := "## Acceptance criteria\n" + strings.Repeat("- AC-1: x\n", 3)
	for i := range 40 {
		long += "- AC-" + strings.Repeat("1", i+2) + ": x\n"
	}
	if n := len(adapterkit.AcceptanceCriteria(long)); n != 20 {
		t.Errorf("%d criteria kept, want 20", n)
	}
}

func TestAcceptance(t *testing.T) {
	t.Parallel()
	list, extras, defects, ok := adapterkit.Acceptance("I read it.\n\n**ACCEPTANCE: 5**\n" +
		"AC-1 met → The toggle is stored → ui/theme.ts:12\n" +
		"- AC-2 not_met -> No test\n  covers it -> none\n" +
		"AC-3: **changed** → Stored in the session → a.go:1\n" +
		"AC-4 not checked → Needs a phone\n" +
		"AC-5 perhaps → x\n" +
		"EXTRAS: 1\n1. A reset button → ui/theme.ts:40\n" +
		"**DEFECTS: 2**\n1. The hint is cut\n  at 390 px → /s/.scratch/acceptance/a.png\n2. A gap\n\nagentId: x")
	want := []adapterkit.Verdict{
		{ID: "AC-1", Result: "met", Note: "The toggle is stored", Evidence: "ui/theme.ts:12"},
		{ID: "AC-2", Result: "not_met", Note: "No test covers it", Evidence: "none"},
		{ID: "AC-3", Result: "changed", Note: "Stored in the session", Evidence: "a.go:1"},
		{ID: "AC-4", Result: "not_checked", Note: "Needs a phone"}, // AC-5 has no readable verdict: left out
	}
	if !ok || !reflect.DeepEqual(list, want) {
		t.Errorf("verdicts %+v ok %v", list, ok)
	}
	if !reflect.DeepEqual(extras, []adapterkit.Extra{{What: "A reset button", Where: "ui/theme.ts:40"}}) {
		t.Errorf("extras %+v", extras)
	}
	if !reflect.DeepEqual(defects, []adapterkit.Extra{
		{What: "The hint is cut at 390 px", Where: "/s/.scratch/acceptance/a.png"}, {What: "A gap"}}) {
		t.Errorf("defects %+v", defects)
	}
	for _, bad := range []string{"", "All good.", "ACCEPTANCE: 2\nboth are fine", "AC-1 met → no head"} {
		if _, _, _, ok := adapterkit.Acceptance(bad); ok {
			t.Errorf("%q read as an answer", bad)
		}
	}
	// Arrows of the note's own stay in it.
	if l, _, _, _ := adapterkit.Acceptance("ACCEPTANCE: 1\nAC-1 met → Cycles light → dark, p->next → ui/theme.ts:12"); len(l) != 1 ||
		l[0].Note != "Cycles light → dark, p->next" || l[0].Evidence != "ui/theme.ts:12" {
		t.Errorf("arrows in the note: %+v", l)
	}
	// The format quoted first: the last block is the answer.
	if l, _, _, _ := adapterkit.Acceptance("ACCEPTANCE: 1\nAC-1 met → a\n\nACCEPTANCE: 1\nAC-1 not_met → b"); len(l) != 1 || l[0].Result != "not_met" {
		t.Errorf("two blocks: %+v", l)
	}
}
