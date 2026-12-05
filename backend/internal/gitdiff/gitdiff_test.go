package gitdiff

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/apitypes"
)

// SplitDiff takes the lists and the patch of one combined output apart, a rename included.
func TestSplitDiff(t *testing.T) {
	b := ":000000 100644 0000000 3e75765 A\x00n.txt\x00:100644 100644 bca70f3 bca70f3 R100\x00old name\x00y.txt\x00" +
		"1\t0\tn.txt\x000\t0\t\x00old name\x00y.txt\x00\x00diff --git a/n.txt b/n.txt\n"
	names, counts, patch, cut := SplitDiff([]byte(b))
	if string(names) != "A\x00n.txt\x00R100\x00old name\x00y.txt\x00" || cut ||
		string(counts) != "1\t0\tn.txt\x000\t0\t\x00old name\x00y.txt\x00" || string(patch) != "diff --git a/n.txt b/n.txt\n" {
		t.Errorf("names %q counts %q patch %q cut %v", names, counts, patch, cut)
	}
	if _, _, _, cut := SplitDiff([]byte(b[:60])); !cut {
		t.Error("output ending inside the lists is not cut")
	}
}

// Large diffs are bounded: a file past the line cap keeps its counts and is marked truncated.
func TestApplyPatch_bounds(t *testing.T) {
	files := []apitypes.DiffFile{{Path: "a", Hunks: []apitypes.DiffHunk{}}, {Path: "b", Hunks: []apitypes.DiffHunk{}}}
	var p strings.Builder
	p.WriteString("diff --git a/a b/a\n--- a/a\n+++ b/a\n@@ -1,0 +1,6000 @@\n")
	for range 6000 {
		p.WriteString("+x\n")
	}
	p.WriteString("diff --git a/b b/b\n--- a/b\n+++ b/b\n@@ -1 +1 @@ ctx\n-old\n+new\n")
	ApplyPatch(files, []int{1, 1}, []byte(p.String()), false)
	if !files[0].Truncated || len(files[0].Hunks[0].Lines) != MaxFileLines {
		t.Errorf("a: truncated %v, %d lines", files[0].Truncated, len(files[0].Hunks[0].Lines))
	}
	if files[1].Truncated || len(files[1].Hunks) != 1 || files[1].Hunks[0].OldLines != 1 ||
		strings.Join(files[1].Hunks[0].Lines, ",") != "-old,+new" {
		t.Errorf("b %+v", files[1])
	}
	files = []apitypes.DiffFile{{Path: "a", Hunks: []apitypes.DiffHunk{}}, {Path: "b", Hunks: []apitypes.DiffHunk{}}}
	ApplyPatch(files, []int{1, 1}, []byte("diff --git a/a b/a\n@@ -1 +1 @@\n-x\n+y\n"), true)
	if files[0].Truncated == false || files[1].Truncated == false {
		t.Errorf("a cut patch left files unmarked: %+v", files)
	}
}

// Numstat reads counts, binaries and renames, and stops at an entry the listing ends inside, past its last whole field.
func TestNumstat(t *testing.T) {
	b := "1\t2\ta.txt\x00-\t-\tbin\x000\t0\t\x00old\x00new\x003\t4\t\x00o"
	var got []NumstatEntry
	for e := range Numstat([]byte(b)) {
		got = append(got, e)
	}
	want := []NumstatEntry{
		{Added: 1, Removed: 2, Path: "a.txt", End: 10},
		{Binary: true, Path: "bin", End: 18},
		{Path: "new", OldPath: "old", End: 31},
		{Added: 3, Removed: 4, OldPath: "o", End: 36, Partial: true},
	}
	if !slices.Equal(got, want) {
		t.Errorf("entries %+v, want %+v", got, want)
	}
}

// An empty list is an empty slice, not nil, and so is a cut one; a file without hunks (binary, rename or mode only)
// marshals its hunks as an array: the contract has both as required arrays.
func TestParseNameStatus_neverNull(t *testing.T) {
	for _, in := range []string{"", "M\x00", "R100\x00old\x00"} {
		if files, _, _ := ParseNameStatus([]byte(in)); files == nil {
			t.Errorf("%q: nil files", in)
		}
	}
	files, sections, _ := ParseNameStatus([]byte("R100\x00old\x00new\x00M\x00bin\x00"))
	ApplyNumstat(files, []byte("0\t0\t\x00old\x00new\x00-\t-\tbin\x00"))
	ApplyPatch(files, sections, []byte("diff --git a/old b/new\nsimilarity index 100%\ndiff --git a/bin b/bin\n"+
		"Binary files a/bin and b/bin differ\n"), false)
	b, err := json.Marshal(files)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(b), `"hunks":[]`) != 2 || strings.Contains(string(b), "null") {
		t.Errorf("files %s", b)
	}
}
