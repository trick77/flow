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
	} {
		got, ok := adapterkit.Objections(c.answer)
		if ok != c.ok || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %q %v, want %q %v", c.name, got, ok, c.want, c.ok)
		}
	}
}

// The text says that there are no tools, checks a plan's waves, and ends with the block its report is read by.
func TestPlanReviewerPrompt(t *testing.T) {
	t.Parallel()
	for _, want := range []string{
		"You have no tools:",
		"units of one wave that share a file or need another's result",
		"units run one after another that could share a wave",
		"\nYour whole answer is this block:\nOBJECTIONS: <n>\n",
	} {
		if !strings.Contains(adapterkit.PlanReviewerPrompt, want) {
			t.Errorf("no %q in %q", want, adapterkit.PlanReviewerPrompt)
		}
	}
}
