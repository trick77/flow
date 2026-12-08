package contractfixture

import (
	"encoding/json"
	"testing"
)

func TestText(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]Text{
		`[["ab",2],["c",1]]`: "ababc",
		`[]`:                 "",
	} {
		var got Text
		if err := json.Unmarshal([]byte(in), &got); err != nil || got != want {
			t.Errorf("%s = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{`null`, `"a"`, `["a",2]`, `[null]`, `[[]]`, `[["a"]]`, `[["a",1,2]]`, `[[1,1]]`,
		`[[null,1]]`, `[["a",null]]`, `[["a","1"]]`, `[["a",0]]`, `[["a",-1]]`, `[["a",1.5]]`} {
		var got Text
		if err := json.Unmarshal([]byte(in), &got); err == nil {
			t.Errorf("%s = %q, want an error", in, got)
		}
	}
}
