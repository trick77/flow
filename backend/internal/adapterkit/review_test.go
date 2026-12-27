package adapterkit_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/adapterkit"
)

func TestObjections(t *testing.T) {
	t.Parallel()
	type O = adapterkit.Objection
	for _, c := range []struct {
		name   string
		answer string
		want   []O
		ok     bool
	}{
		{"none", "OBJECTIONS: 0", nil, true},
		{"no block", "The plan looks fine.", nil, false},
		{"two", "OBJECTIONS: 2\n1. a → b → c\n2. d → e → f", []O{{"a", "b", "c"}, {"d", "e", "f"}}, true},
		{"text around", "Here is my answer.\n\n**OBJECTIONS: 1**\n1. a → b → c\n\nThat is all.\n2. not one", []O{{"a", "b", "c"}}, true},
		{"wrapped", "OBJECTIONS: 2\n1. a long\n   claim → why\n   it is → change\n2. x → y → z", []O{{"a long claim", "why it is", "change"}, {"x", "y", "z"}}, true},
		{"blank between items", "OBJECTIONS: 2\n1. a → b → c\n\n2. d → e → f", []O{{"a", "b", "c"}, {"d", "e", "f"}}, true},
		{"ascii arrow", "OBJECTIONS: 1\n1. a -> b -> c", []O{{"a", "b", "c"}}, true},
		{"missing parts", "OBJECTIONS: 2\n1. only a claim\n2. a → b", []O{{Claim: "only a claim"}, {Claim: "a", Why: "b"}}, true},
		{"more arrows", "OBJECTIONS: 1\n1. a → b → c → d", []O{{"a", "b", "c → d"}}, true},
		{"at most 5", "OBJECTIONS: 6\n1. a\n2. b\n3. c\n4. d\n5. e\n6. f", []O{{Claim: "a"}, {Claim: "b"}, {Claim: "c"}, {Claim: "d"}, {Claim: "e"}}, true},
		{"no head", "\n1. **a b.** why, Foo -> Bar\n - U1: x\n 2. y\n\nmore\n\n2) **c** d → e → f\n3. **g**: h", []O{
			{Claim: "a b.", Why: "why, Foo → Bar - U1: x 2. y more"}, {"**c** d", "e", "f"}, {Claim: "g", Why: "h"}}, true},
		{"no head, no objection", "1. The request is covered.\n2. The waves are disjoint.\n\nNo objections.", nil, false},
		{"no head, a word stressed", "1. **U2** and U3 both edit a.go", nil, false},
		{"no head, a list within", "1. **a.** b:\n1. c\n2. d\n\n2. **e.** f", nil, false},
		{"no head, text first", "The plan holds:\n1. a → b → c", nil, false},
	} {
		got, ok := adapterkit.Objections(c.answer)
		if ok != c.ok || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %q %v, want %q %v", c.name, got, ok, c.want, c.ok)
		}
	}
}

func TestVerdicts(t *testing.T) {
	t.Parallel()
	type V = adapterkit.ObjectionVerdict
	for _, c := range []struct {
		name string
		text string
		want []V
		ok   bool
	}{
		{"no block", "All objections judged: 1 taken.", nil, false},
		{"plain", "VERDICTS: 2\nrv1 1 taken\nrv2 3 rejected → the owner asked for it",
			[]V{{Reviewer: "rv1", N: 1, Result: "taken"}, {Reviewer: "rv2", N: 3, Result: "rejected", Reason: "the owner asked for it"}}, true},
		{"ascii arrow", "VERDICTS: 1\nrv1 2 rejected -> no", []V{{Reviewer: "rv1", N: 2, Result: "rejected", Reason: "no"}}, true},
		{"same point", "VERDICTS: 1\nrv1 2 = rv2 1", []V{{Reviewer: "rv1", N: 2, SameReviewer: "rv2", SameN: 1}}, true},
		{"no reviewer", "VERDICTS: 3\n1 Taken\n2. rejected → no\n3 = 1",
			[]V{{N: 1, Result: "taken"}, {N: 2, Result: "rejected", Reason: "no"}, {N: 3, SameN: 1}}, true},
		{"text around", "Both answered.\n\n**VERDICTS: 1**\n\n1 taken\n\nNow the plan.\n2 taken", []V{{N: 1, Result: "taken"}}, true},
		{"unreadable line", "VERDICTS: 3\n1 taken\n2 maybe\n3 taken", []V{{N: 1, Result: "taken"}, {N: 3, Result: "taken"}}, true},
		{"markdown", "VERDICTS: 2\n- `rv1 1` **rejected** → keep `foo`\n- `rv1 2 taken`",
			[]V{{Reviewer: "rv1", N: 1, Result: "rejected", Reason: "keep `foo`"}, {Reviewer: "rv1", N: 2, Result: "taken"}}, true},
		{"wrapped reason in a fence", "```\nVERDICTS: 1\n1 rejected → too\n  long\n```\nNow the plan.",
			[]V{{N: 1, Result: "rejected", Reason: "too long"}}, true},
		{"unreadable line after a reason", "VERDICTS: 2\nrv1 1 rejected → owner asked for it\n- **rv1 2** partly taken → only the test\nand more",
			[]V{{Reviewer: "rv1", N: 1, Result: "rejected", Reason: "owner asked for it"}}, true},
		{"two blocks", "VERDICTS: 1\nrv1 1 taken\n\nThe other one.\n\nVERDICTS: 1\nrv2 1 taken",
			[]V{{Reviewer: "rv1", N: 1, Result: "taken"}, {Reviewer: "rv2", N: 1, Result: "taken"}}, true},
		{"grouped", "VERDICTS: 3\nrv1 1 rejected → no\n**MiMo**\nrv2 1 taken\n\n### GLM\n\nrv3 1 taken\n\n**Plan**\nIt stands.\nrv3 2 taken",
			[]V{{Reviewer: "rv1", N: 1, Result: "rejected", Reason: "no"}, {Reviewer: "rv2", N: 1, Result: "taken"},
				{Reviewer: "rv3", N: 1, Result: "taken"}}, true},
	} {
		got, ok := adapterkit.Verdicts(c.text)
		if ok != c.ok || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %+v %v, want %+v %v", c.name, got, ok, c.want, c.ok)
		}
	}
}

// The text ends with the block its report is read by.
func TestPlanReviewerPrompt(t *testing.T) {
	t.Parallel()
	for _, want := range []string{
		"\nYour whole answer is this block:\nOBJECTIONS: <n>\n",
	} {
		if !strings.Contains(adapterkit.PlanReviewerPrompt, want) {
			t.Errorf("no %q in %q", want, adapterkit.PlanReviewerPrompt)
		}
	}
}

func TestCutVerdicts(t *testing.T) {
	t.Parallel()
	const plan = "# Plan\n\n1. a\n2. b\n"
	for _, c := range []struct{ name, text, want string }{
		{"no block", plan, plan},
		{"at the end", plan + "\nVERDICTS: 3\nrv1 1 taken\nrv1 2 = rv2 1\nrv2 1 rejected → too\n  long\n", plan},
		{"under a heading, in a fence", plan + "\n## Verdicts\n\n```\nVERDICTS: 1\nrv1 1 taken\n```\n", plan},
		{"grouped", plan + "\n**VERDICTS: 2**\n\nrv1 1 rejected → no\n### GLM\n\n- rv2 1 taken", plan},
		{"two blocks", plan + "\nVERDICTS: 1\nrv1 1 taken\n\nVERDICTS: 1\nrv2 1 taken\n", plan},
		{"a plan's own fence before it", "```\nx\n```\n\nVERDICTS: 1\n1 taken\n", "```\nx\n```\n"},
		{"text after it", "VERDICTS: 1\n1 taken\n\nU1: a", "VERDICTS: 1\n1 taken\n\nU1: a"},
		{"a section right after a reason", "a\nVERDICTS: 1\n1 rejected → no\n## Units\n", "a\nVERDICTS: 1\n1 rejected → no\n## Units\n"},
		{"units right after a reason", "a\nVERDICTS: 1\n1 rejected → no\n- U1: a.go\n", "a\nVERDICTS: 1\n1 rejected → no\n- U1: a.go\n"},
		{"a bold heading right after a reason", "a\nVERDICTS: 1\n1 rejected → no\n**Units**\nU1", "a\nVERDICTS: 1\n1 rejected → no\n**Units**\nU1"},
		{"nothing else", "VERDICTS: 1\n1 taken", "VERDICTS: 1\n1 taken"},
	} {
		if got := adapterkit.CutVerdicts(c.text); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}
