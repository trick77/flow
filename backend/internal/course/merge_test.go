package course

import (
	"bufio"
	"encoding/json"
	"os"
	"testing"
)

const mergeFixture = "../../../contract/fixtures/merge.jsonl"

type mergeCase struct {
	Case     string   `json:"case"`
	Command  string   `json:"command"`
	Defaults []string `json:"defaults"`
	Out      *struct {
		PRMerge     bool `json:"prMerge"`
		PR          int  `json:"pr"`
		DefaultPush bool `json:"defaultPush"`
		NoVerify    bool `json:"noVerify"`
		Auto        bool `json:"auto"`
		Land        bool `json:"land"`
	} `json:"out"`
}

// TestMergingFixture checks every case of contract/fixtures/merge.jsonl against Merging; the sidecar holds its
// prefilter to the same file (every case with out must pass it).
func TestPushedTo(t *testing.T) {
	for _, c := range []struct {
		out, repo string
		ok        bool
	}{
		{"344\n0\nTo https://github.com/trick77/claude-config.git\n   d83ba19..913a9af  HEAD -> master\nin_progress\n", "trick77/claude-config", true},
		{"To git@github.com:trick77/flow.git\n   a..b  agent -> agent\n", "trick77/flow", true},
		{"To ssh://git@github.com/trick77/flow\n", "trick77/flow", true},
		{"To https://x-access-token@github.com/trick77/flow.git/\n", "trick77/flow", true},
		{"To https://github.com/trick77/flow.git\nTo https://github.com/Trick77/Flow\n", "trick77/flow", true},
		{"To https://github.com/trick77/flow.git\nTo https://github.com/trick77/ship.git\n", "", false}, // two places
		{"To /srv/repos/flow.git\n", "", false},
		{"Everything up-to-date\n", "", false},
		{"", "", false},
		{"Pushed To https://github.com/a/b\n", "", false}, // not git's line
	} {
		if repo, ok := PushedTo(c.out); repo != c.repo || ok != c.ok {
			t.Errorf("PushedTo(%q) = %q %v, want %q %v", c.out, repo, ok, c.repo, c.ok)
		}
	}
}

func TestMergingFixture(t *testing.T) {
	f, err := os.Open(mergeFixture)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	n := 0
	for sc.Scan() {
		var c mergeCase
		if err := json.Unmarshal(sc.Bytes(), &c); err != nil {
			t.Fatalf("line %d: %v", n+1, err)
		}
		n++
		m, ok := Merging(c.Command, c.Defaults)
		m.Method = "" // the fixture holds what the guard reads; TestMergingMethod the method
		if c.Out == nil {
			if ok {
				t.Errorf("%s: matched %+v, want none", c.Case, m)
			}
			continue
		}
		want := Merge{PRMerge: c.Out.PRMerge, PR: c.Out.PR, DefaultPush: c.Out.DefaultPush, NoVerify: c.Out.NoVerify,
			Auto: c.Out.Auto, Land: c.Out.Land}
		if !ok || m != want {
			t.Errorf("%s: got %+v %v, want %+v", c.Case, m, ok, want)
		}
	}
	if n < 10 {
		t.Fatalf("only %d cases", n)
	}
}

func TestMergingMethod(t *testing.T) {
	for cmd, want := range map[string]string{
		"gh pr merge 5 --squash --delete-branch": "squash",
		"gh pr merge 5 -s":                       "squash",
		"gh pr merge --rebase 5":                 "rebase",
		"gh pr merge 5 -r":                       "rebase",
		"gh pr merge 5 --merge":                  "merge",
		"gh pr merge 5 -m":                       "merge",
		"gh pr merge 5":                          "",
		"gh pr merge 12 -rd":                     "rebase",
		"gh pr merge 12 -sd":                     "squash",
		"gh pr merge 12 -dm":                     "merge",
		"gh pr merge 12 -dtsubject":              "",
		"gh pr merge 12 -bmsg":                   "",
		"gh pr merge 12 -dRo/r":                  "",
		"gh pr merge 12 -d":                      "",
		"git push origin top:master":             "",
		"flowd land 5":                           "rebase",
		"flowd land 5 --squash":                  "squash",
	} {
		m, _ := Merging(cmd, []string{"master"})
		if m.Method != want {
			t.Errorf("%q: method %q, want %q", cmd, m.Method, want)
		}
	}
}

func TestFlagValue(t *testing.T) {
	names := []string{"--title", "-t"}
	for _, c := range []struct {
		cmd  string
		want string
		ok   bool
	}{
		{`gh pr create --title "a b" --body x`, "a b", true},
		{`gh pr create --title 'a "b" c'`, `a "b" c`, true},
		{`gh pr create --title=ui:x --fill`, "ui:x", true},
		{`gh pr create --title="a b"`, "a b", true},
		{`gh pr create -t "a b"`, "a b", true},
		{`gh pr create -tab`, "ab", true},
		{`gh pr create --title "say \"hi\" \$5"`, `say "hi" $5`, true},
		{`gh pr create --title "a; b" && echo done`, "a; b", true},
		{`gh pr create --title a\ b`, "a b", true},
		{`gh pr create --title "x" --title "y"`, "y", true},
		{`gh pr create --title "$(git log -1 --format=%s)" --body x`, "", false},
		{`gh pr create --title "fix $NAME"`, "", false},
		{"gh pr create --title `cat t`", "", false},
		{`gh pr create --title $T`, "", false},
		{`gh pr create --title '$T'`, "$T", true},
		{`gh pr create --title "costs 5$"`, "costs 5$", true},
		{`gh pr create --fill`, "", false},
		{`gh pr create --title`, "", false},
		{`gh pr create --fill; gh pr edit --title x`, "", false},
		{`gh pr create --title "open`, "", false},
	} {
		got, ok := flagValue(c.cmd, names...)
		if got != c.want || ok != c.ok {
			t.Errorf("%s: got %q %v, want %q %v", c.cmd, got, ok, c.want, c.ok)
		}
	}
}

func TestReleaseTag(t *testing.T) {
	for cmd, want := range map[string]string{
		"gh release create v1.2.3 --generate-notes":                  "v1.2.3",
		`gh release create --title "Release 1" --notes "x y" v1.2.3`: "v1.2.3",
		"gh -R o/r release create v2.0.0 -t v2":                      "v2.0.0",
		`gh release create "$TAG" --generate-notes`:                  "",
		"gh release create --generate-notes":                         "",
		"gh release create v1.2.3 --draft":                           "",
		"git push origin v0.1.166":                                   "v0.1.166",
		"git push origin refs/tags/v1.4.0":                           "v1.4.0",
		"git tag v1.2.3 && git push origin v1.2.3":                   "v1.2.3",
		"git push origin HEAD:refs/tags/release-7":                   "release-7",
		"git push --follow-tags origin master":                       "",
		"git push origin refs/tags/$V":                               "",
		"gh workflow run Release":                                    "",
		"gh workflow run release.yaml -f version=1.2.3":              "",
		"make release": "",
	} {
		if got := releaseTag(cmd); got != want {
			t.Errorf("%q: got %q, want %q", cmd, got, want)
		}
	}
}

// A push passed clears a failed one only when the command pushed: git push, a push script, a task runner's target.
func TestPushesAny(t *testing.T) {
	for cmd, want := range map[string]bool{
		"git push origin feature":         true,
		"cd w && git -C x push":           true,
		"make push":                       true,
		"npm run push":                    true,
		"./scripts/push.sh":               true,
		"out=$(git push 2>&1)":            true,
		"git stash push -m wip":           false,
		"grep -rn push src":               false,
		"echo git push":                   false,
		"make test && grep push Makefile": false,
	} {
		if got := pushesAny(cmd); got != want {
			t.Errorf("pushesAny(%q) = %v, want %v", cmd, got, want)
		}
	}
}
