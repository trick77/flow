package redact

import (
	"strings"
	"testing"
)

// flowTok has the shape of a Flow API token: flow_ and 52 lowercase base32 characters.
var flowTok = "flow_" + strings.Repeat("a2b3c4d5", 6) + "z7q2"

func TestString(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{
		{"plain", "sandbox flow-abc warm in 3s", "sandbox flow-abc warm in 3s"},
		{"empty", "", ""},
		{"bearer", "Authorization: Bearer abc.DEF-123_x/y+z==", "Authorization: [redacted]"},
		{"bearer any case", "auth bEaReR tok123 done", "auth [redacted] done"},
		{"bearer word alone", "no bearer", "no bearer"},
		{"userinfo", "clone https://x-access-token:s3cr3t@github.com/o/r.git failed",
			"clone https://[redacted]@github.com/o/r.git failed"},
		{"userinfo other scheme", "postgres://user:pw@db:5432/x", "postgres://[redacted]@db:5432/x"},
		{"url without userinfo", "https://github.com/o/r.git", "https://github.com/o/r.git"},
		{"ghp", "token ghp_AbC123xyz end", "token [redacted] end"},
		{"gho", "gho_abc", "[redacted]"},
		{"ghs", "x=ghs_abc-def", "x=[redacted]"},
		{"ghu", "ghu_1", "[redacted]"},
		{"ghr", "ghr_Z9", "[redacted]"},
		{"github_pat", "github_pat_11AAA_bbb", "[redacted]"},
		{"sk-ant", "key sk-ant-api03-AbC_d", "key [redacted]"},
		{"sk deepseek", "key sk-" + strings.Repeat("0123456789abcdef", 2) + " end", "key [redacted] end"},
		{"sk short word", "flag sk-x stays", "flag sk-x stays"},
		{"flow", "token " + flowTok + ", next", "token [redacted], next"},
		{"flow cookie name", "cookie __Host-flow_session missing", "cookie __Host-flow_session missing"},
		{"flow identifier", "counter flow_restart, prefix __Host-flow_", "counter flow_restart, prefix __Host-flow_"},
		{"flow too short", "flow_" + strings.Repeat("a", 51), "flow_" + strings.Repeat("a", 51)},
		{"flow too long", flowTok + "a", flowTok + "a"},
		{"flow upper case", strings.ToUpper(flowTok), strings.ToUpper(flowTok)},
		{"prefix inside a word", "xghp_abc", "xghp_abc"},
		{"bare prefix", "ghp_ alone", "ghp_ alone"},
		{"several", "Bearer a1 and ghp_b2 and https://u:p@h", "[redacted] and [redacted] and https://[redacted]@h"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := String(c.in); got != c.want {
				t.Errorf("String(%q) = %q, want %q", c.in, got, c.want)
			}
		})
	}
}
