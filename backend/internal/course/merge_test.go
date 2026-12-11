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
	} `json:"out"`
}

// TestMergingFixture checks every case of contract/fixtures/merge.jsonl against Merging; the sidecar holds its
// prefilter to the same file (every case with out must pass it).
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
		if c.Out == nil {
			if ok {
				t.Errorf("%s: matched %+v, want none", c.Case, m)
			}
			continue
		}
		want := Merge{PRMerge: c.Out.PRMerge, PR: c.Out.PR, DefaultPush: c.Out.DefaultPush, NoVerify: c.Out.NoVerify,
			Auto: c.Out.Auto}
		if !ok || m != want {
			t.Errorf("%s: got %+v %v, want %+v", c.Case, m, ok, want)
		}
	}
	if n < 10 {
		t.Fatalf("only %d cases", n)
	}
}
