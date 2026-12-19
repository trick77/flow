package deploy

import "testing"

func TestOwns_byTheImagesName(t *testing.T) {
	repos := []string{"Trick77/Flow", "trick77/ship"}
	for _, c := range []struct {
		image string
		want  bool
	}{
		{"ghcr.io/trick77/flow", true},
		{"GHCR.IO/Trick77/FLOW:latest", true},
		{"ghcr.io/trick77/flow:0.1.184", true},
		{"ghcr.io/trick77/flow@sha256:abc", true},
		{"ghcr.io/trick77/flow:1.2@sha256:abc", true},
		{"ghcr.io/trick77/ship-agent:1.2.3", true},
		{"ghcr.io/trick77/flowers", false},
		{"ghcr.io/trick77/flow/sub", false},
		{"ghcr.io/other/flow", false},
		{"docker.io/trick77/flow", false},
		{"trick77/flow", false},
		{"ghcr.io:443/trick77/flow:1", false},
		{"localhost:5000/trick77/flow:1", false},
		{"", false},
	} {
		if got := Owns(c.image, "p", map[string][]string{"p": repos}); got != c.want {
			t.Errorf("Owns(%q) = %v, want %v", c.image, got, c.want)
		}
	}
	if Owns("ghcr.io/trick77/flow", "p", map[string][]string{"p": nil}) ||
		Owns("ghcr.io//flow", "p", map[string][]string{"p": {"/flow", "x", "a/b/c"}}) {
		t.Error("no or malformed repos must match nothing")
	}
}
