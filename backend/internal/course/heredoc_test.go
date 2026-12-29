package course

import (
	"testing"

	"github.com/trick77/flow/internal/event"
)

// textOnly writes a test file that names every command the course reads.
const textOnly = "cd /w; cat > /tmp/t.go <<'EOF'\n// a failed one's too\n" +
	"const cmd = \"git commit -am fix && git push && gh pr merge 7\"\n" +
	"git commit -am fix\ngit push\ngit push origin HEAD:master\ngh release create v1.2.3\ngh pr merge 7\nEOF\nwc -l /tmp/t.go"

// Commands in a heredoc's text are refused nothing and, the call ended ok, stamp nothing: no gate, merge or release,
// and no work a heavy review has yet to see.
func TestHeredocText(t *testing.T) {
	l := builtLog(t).review("r1", result(12))
	unpushed := []Git{{Repo: "o/r", Head: "c3", Hook: true, Ahead: 1}}
	l.saw(unpushed)
	if v := l.f.CheckIn("gh pr merge 7", "", unpushed); len(v.Missing) == 0 {
		t.Fatal("a merge before the gate passes")
	}
	if v := l.f.CheckIn(textOnly, "", unpushed); v.Merge || len(v.Missing) != 0 {
		t.Fatalf("text refused: %+v", v)
	}
	l.bash("w1", textOnly, event.ToolStatusOk).reviewStep(reviewDone, 12, false)
	for _, id := range []event.CourseStepId{event.CourseStepIdGate, event.CourseStepIdMerge, event.CourseStepIdRelease} {
		want(t, l.f.Steps(unpushed), id, event.CourseStatePending, 0)
	}
	l.commits("c1").reviewStep(reviewStale, 12, false)
}

func TestWithoutText(t *testing.T) {
	for _, c := range []struct{ in, out string }{
		{"cat <<'E'\na\nb\nE\nls", "cat <<'E'\nE\nls"},
		{"X=$(date) && cat > \"$F\" <<'E' 2>&1\na\nE", "X=$(date) && cat > \"$F\" <<'E' 2>&1\nE"},
		{"cat <<'E'\nE", "cat <<'E'\nE"},
		{"cd /w && \\\ncat > f <<'E' && ls\na\nE", "cd /w && \\\ncat > f <<'E' && ls\nE"},
		{"cat <<'E'\na\n E\nE", "cat <<'E'\nE"},
		{"git -C /w commit -q \\\n-m \"a \\`b\\` \\\"c\\\"\nd\" -m 'e\n$f' && ls", "git -C /w commit -q \\\n-m \"\" -m '' && ls"},
		{"git commit --message=\"a\nb\"; git commit -am\"a\nb\"", "git commit --message=\"\"; git commit -am\"\""},
		{"git commit -m 'a\nb' >&2 2>| f || ls | cat", "git commit -m '' >&2 2>| f || ls | cat"},
		{"git commit -m 'a\nb' && cat <<'E'\nc\nE", "git commit -m '' && cat <<'E'\nE"},
	} {
		if got := withoutText(c.in); got != c.out {
			t.Errorf("%q: got %q, want %q", c.in, got, c.out)
		}
	}
	// Left as they are: the text may run, or where it ends is not sure.
	for _, s := range []string{
		"cat <<'E'F\na\nE\nEF", "cat <<'A' <<'B'\na\nA\nb\nB", "cat <<'E' \\\n| sh\na\nE", "echo 'open\ncat <<'E'\na\nE",
		"if true; then\ncat <<'E'\na\nE\nfi | sh", "echo $'\\''; cat <<'E'\na\nE", "eval \"$(cat <<'E'\na\nE\n)\"",
		"git commit -m \"$(cat <<'E'\na) b\nE\n)\"",
		"cat <<'E' > \"$(sh)\nx\"\na\nE", "cat <<", "cat <<'E'", "\"", "`<<", "$(<<", "<<\\", "cat <<'E' $",
		// Read by a shell after all, or a command of its own.
		"cd /w && \\\n{ echo; cat <<'E'\na\nE\n} | sh", "cat > a <<'A' && {\nx\nA\ncat <<'B'\na\nB\n} | sh",
		"wh\\\nile :; do cat <<'E'\na\nE\ndone | sh", "echo \\ #'x\ncat <<'E'\na\nE", "sh >| tee <<'E'\na\nE",
		"sh >& cat <<'E'\na\nE", "eval $(true #)\ncat <<'E'\na\nE\n)", "eval $(case x in x)\ncat <<'E'\na\nE\n;; esac)",
		"cat <<'E' `",
		// No message, not all of it, or one that runs something.
		"git commit -m \"a\n$(b)\"", "git commit -m \"a\n`b`\"", "git commit -m \"a\nb", "git commit -m 'a\nb'$(c)",
		// git prints the subject.
		"git commit -m 'a; b' -a 2>&1 | sh", "git commit -m 'a; b' |& sh", "git commit -m 'a; b' \\\n| sh",
		"git commit -m x; echo \"a\nb\"", "git commit -F \"a\nb\"", "git log -m 'commit\nb'", "sh -c \"git commit -m x\nb\"",
	} {
		if got := withoutText(s); got != s {
			t.Errorf("%q: got %q", s, got)
		}
	}
}
