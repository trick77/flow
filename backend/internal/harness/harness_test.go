package harness

import (
	"os"
	"regexp"
	"testing"
)

func TestOlder(t *testing.T) {
	for _, c := range []struct {
		v, w string
		want bool
	}{
		{"2.1.332", "2.1.336", true},
		{"2.1.336", "2.1.336", false},
		{"2.10.0", "2.9.9", false},
		{"2.9.9", "2.10.0", true},
		{"v2.4.3", "2.4.4", true},
		{"2.4.3-beta.1", "2.4.4", true},
		{"2.1", "2.1.0", false},
		{"", "2.1.336", false},
		{"2.1.336", "", false},
		{"garbage", "2.1.336", false},
	} {
		if got := Older(c.v, c.w); got != c.want {
			t.Errorf("Older(%q, %q) = %v, want %v", c.v, c.w, got, c.want)
		}
	}
}

func TestOutdated(t *testing.T) {
	if in := map[string]string{OpenCode: "0.0.1"}; !Outdated(in) {
		t.Errorf("Outdated(%v) = false, want true", in)
	}
}

// versionsFile is the image's version pins.
const versionsFile = "../../../deploy/image/versions.sh"

func TestPins(t *testing.T) {
	b, err := os.ReadFile(versionsFile)
	if err != nil {
		t.Fatal(err)
	}
	for id, name := range map[string]string{Claude: "CLAUDE_VERSION", OpenCode: "OPENCODE_VERSION"} {
		m := regexp.MustCompile(`(?m)^` + name + `=(.*)$`).FindSubmatch(b)
		if m == nil {
			t.Errorf("%s: no %s line", versionsFile, name)
			continue
		}
		if got := string(m[1]); got != Pins[id] {
			t.Errorf("%s %s = %q, Pins[%q] = %q", versionsFile, name, got, id, Pins[id])
		}
	}
}
