package opencode

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/event"
)

// secretAsk, then planAsk or planDeny, are the rules every list ends with.
var (
	secretAsk = Rule{Action: "flow_request_secret", Resource: "*", Effect: "ask"}
	planAsk   = Rule{Action: "flow_propose_plan", Resource: "*", Effect: "ask"}
	planDeny  = Rule{Action: "flow_propose_plan", Resource: "*", Effect: "deny"}
)

// allModes is every mode, the empty one included.
var allModes = []event.PermissionMode{event.PermissionModePlan, event.PermissionModeAuto, ""}

func TestRulesFor(t *testing.T) {
	t.Parallel()
	irreversible := WantIrreversibleDenies()
	for _, tc := range []struct {
		mode event.PermissionMode
		want []Rule
	}{
		{event.PermissionModePlan, slices.Concat([]Rule{WantAPIDeny, {Action: "edit", Resource: "*", Effect: "deny"}},
			irreversible, []Rule{secretAsk, planAsk})},
		{event.PermissionModeAuto, slices.Concat([]Rule{WantAPIDeny}, irreversible, []Rule{secretAsk, planDeny})},
		{"", slices.Concat([]Rule{WantAPIDeny}, irreversible, []Rule{secretAsk, planDeny})},
	} {
		t.Run(string(tc.mode), func(t *testing.T) {
			got := rulesFor(tc.mode)
			if got == nil {
				t.Fatal("rules are nil; the create needs a list")
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("rulesFor(%q) = %v, want %v", tc.mode, got, tc.want)
			}
		})
	}
}

// Every list of rules Flow sends ends with the irreversible git denies, then the secret ask and the plan rule, since
// OpenCode lets the later of two matching rules win: the session's asks for a plan in plan mode alone, a child's
// never. The actions are the flow tool server's, built from the name the server is registered under.
func TestRulesEndWithFlowTools(t *testing.T) {
	t.Parallel()
	if secretAction != secretAsk.Action || planAction != planAsk.Action {
		t.Fatalf("actions %q and %q, want %q and %q", secretAction, planAction, secretAsk.Action, planAsk.Action)
	}
	for _, mode := range allModes {
		t.Run(string(mode), func(t *testing.T) {
			plan := planDeny
			if mode == event.PermissionModePlan {
				plan = planAsk
			}
			own := modeRules(mode)
			for _, r := range own {
				if r.Action == secretAction || r.Action == planAction {
					t.Errorf("modeRules(%q) = %v, want no flow tool's rule", mode, own)
				}
			}
			irreversible := WantIrreversibleDenies()
			if got, want := rulesFor(mode), slices.Concat(own, irreversible, []Rule{secretAsk, plan}); !slices.Equal(got, want) {
				t.Errorf("rulesFor(%q) = %v, want %v", mode, got, want)
			}
			if got, want := childRulesFor(mode), slices.Concat(own, irreversible, []Rule{secretAsk, planDeny}); !slices.Equal(got, want) {
				t.Errorf("childRulesFor(%q) = %v, want %v", mode, got, want)
			}
		})
	}
}

// An implementer's list is the mode's own rules, then the git denies, then the irreversible denies, then the secret
// ask and the plan deny: a git deny before a mode's shell ask would lose to it.
func TestImplementerRulesFor(t *testing.T) {
	t.Parallel()
	denies := implementerDenies()
	for _, mode := range allModes {
		want := slices.Concat(modeRules(mode), denies, WantIrreversibleDenies(), []Rule{secretAsk, planDeny})
		if got := implementerRulesFor(mode); !slices.Equal(got, want) {
			t.Errorf("implementerRulesFor(%q) = %v, want %v", mode, got, want)
		}
	}
	if want := WantImplementerDenies(); !slices.Equal(denies, want) {
		t.Errorf("denies %v, want %v", denies, want)
	}
}

// shellEffect is what a rule list decides for one shell command, by the matching the comment on implementerDenies
// measured: "*" is any text, "?" one character, a trailing " *" also matches the bare command, case counts, the last
// matching rule wins, and no match is OpenCode's default, allow.
func shellEffect(rules []Rule, command string) string {
	effect := "allow"
	for _, r := range rules {
		if r.Action != "shell" {
			continue
		}
		p := strings.NewReplacer(`\*`, `.*`, `\?`, `.`).Replace(regexp.QuoteMeta(r.Resource))
		if bare, ok := strings.CutSuffix(p, " .*"); ok {
			p = bare + "( .*)?"
		}
		if regexp.MustCompile(`(?s)^` + p + `$`).MatchString(command) {
			effect = r.Effect
		}
	}
	return effect
}

// What publishes or merges on GitHub is the orchestrator's, as the push and the merge are; the rest of gh stays open.
func TestImplementerRules_gh(t *testing.T) {
	t.Parallel()
	for command, want := range map[string]string{
		"git push origin x":                       "deny",
		"git merge-base a b":                      "allow",
		"gh pr merge 7 --rebase":                  "deny",
		"gh pr":                                   "deny",
		"gh pr -R o/r merge 7":                    "deny",
		"gh -R o/r pr create --fill":              "deny",
		"gh -Ro/r pr merge 7":                     "deny",
		"gh --repo o/r pr merge 7":                "deny",
		"gh --repo=o/r pr merge 7":                "deny",
		"gh release create v1.2.0":                "deny",
		"gh -R o/r release delete v1":             "deny",
		"gh workflow run Release -f bump=patch":   "deny",
		"gh -R o/r workflow run Release":          "deny",
		"gh workflow -R o/r run Release":          "deny",
		"gh workflow --repo=o/r run Release":      "deny",
		"gh workflow list":                        "allow",
		"gh -R o/r workflow view Release":         "allow",
		"gh run view 5 --log":                     "allow",
		"gh issue view 5":                         "allow",
		"gh -R o/r issue list --label pr-blocker": "allow",
	} {
		for _, mode := range allModes {
			if got := shellEffect(implementerRulesFor(mode), command); got != want {
				t.Errorf("mode %q: %q is %s, want %s", mode, command, got, want)
			}
		}
	}
}

// WantImplementerDenies are the denies an implementer must get, for the external tests too. Those of gh come from the
// code: TestImplementerRules_gh checks what they decide.
func WantImplementerDenies() []Rule {
	var rules []Rule
	for _, c := range []string{"commit", "push", "stash", "reset", "restore", "checkout", "switch", "rebase", "merge",
		"cherry-pick", "revert", "am", "apply", "clean", "pull", "rm", "mv", "config", "worktree", "branch -d",
		"branch -D", "branch -f", "branch -m", "branch -M", "bisect", "read-tree", "checkout-index", "update-ref"} {
		for _, pattern := range []string{"git " + c + " *", "git -C * " + c + " *", "git -c * " + c + " *",
			"git --no-pager " + c + " *"} {
			rules = append(rules, Rule{Action: "shell", Resource: pattern, Effect: "deny"})
		}
	}
	rules = append(rules, Rule{Action: "shell", Resource: "flowd land *", Effect: "deny"},
		Rule{Action: "shell", Resource: "*/flowd land *", Effect: "deny"})
	return append(rules, ghDenies()...)
}

// What cannot be taken back is denied in every list, after every shell rule that allows or asks: a later one would
// win over the deny.
func TestIrreversibleDenies(t *testing.T) {
	t.Parallel()
	denies := irreversibleDenies()
	if want := len(irreversibleGit) * len(irreversibleGitForms); len(denies) != want {
		t.Errorf("%d denies, want %d", len(denies), want)
	}
	for _, r := range denies {
		if r.Action != "shell" || r.Effect != "deny" {
			t.Errorf("rule %+v, want a shell deny", r)
		}
	}
	for _, resource := range []string{"git reset --hard*", "git -C * stash clear*", "git stash pop",
		"git --no-pager checkout -- .", "git restore ."} {
		if !slices.Contains(denies, Rule{Action: "shell", Resource: resource, Effect: "deny"}) {
			t.Errorf("no deny of %q in %v", resource, denies)
		}
	}
	if want := WantIrreversibleDenies(); !slices.Equal(denies, want) {
		t.Errorf("denies %v, want %v", denies, want)
	}
	for _, mode := range allModes {
		for name, rules := range map[string][]Rule{
			"rulesFor":            rulesFor(mode),
			"childRulesFor":       childRulesFor(mode),
			"implementerRulesFor": implementerRulesFor(mode),
		} {
			first := slices.Index(rules, denies[0])
			if first < 0 || len(rules) < first+len(denies) || !slices.Equal(rules[first:first+len(denies)], denies) {
				t.Errorf("%s(%q) = %v, want the irreversible denies in it", name, mode, rules)
				continue
			}
			for _, r := range rules[first+len(denies):] {
				if r.Action == "shell" && r.Effect != "deny" {
					t.Errorf("%s(%q) has %+v after the irreversible denies", name, mode, r)
				}
			}
		}
	}
}

// WantAPIDeny is the deny of serve's own API every list opens with, for the external tests too.
var WantAPIDeny = Rule{Action: "opencode_api", Resource: "*", Effect: "deny"}

// WantIrreversibleDenies are the irreversible git denies every list must carry, for the external tests too.
func WantIrreversibleDenies() []Rule {
	var rules []Rule
	for _, c := range []string{"reset --hard*", "clean -f*", "clean -df*", "clean -xf*", "clean -dxf*", "clean -xdf*",
		"clean -Xf*", "clean -dXf*", "clean --force*", "stash clear*", "stash pop", "stash pop -q", "stash pop --quiet",
		"stash drop", "stash drop -q", "stash drop --quiet", "checkout -- .", "checkout .", "restore .", "restore -- ."} {
		for _, pattern := range []string{"git " + c, "git -C * " + c, "git -c * " + c, "git --no-pager " + c} {
			rules = append(rules, Rule{Action: "shell", Resource: pattern, Effect: "deny"})
		}
	}
	return rules
}

// DeepSeek Flash runs at the variant the effort names, at its provider's default for default and for an effort it has
// no variant for.
func TestVariantFor(t *testing.T) {
	t.Parallel()
	flash := Model{ID: "deepseek-flash", ProviderID: "deepseek"}
	for effort, want := range map[event.Effort]string{
		"":                  "",
		event.EffortDefault: "",
		event.EffortLow:     "low",
		event.EffortMedium:  "",
		event.EffortHigh:    "high",
		event.EffortXhigh:   "",
		event.EffortMax:     "max",
	} {
		if got := variantFor(flash, effort); got != want {
			t.Errorf("variantFor(%+v, %q) = %q, want %q", flash, effort, got, want)
		}
	}
}
