package versions

import "testing"

func TestNewer(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"0.1.353", "0.1.350", true},
		{"0.1.10", "0.1.9", true},
		{"v1.0.0", "0.9.9", true},
		{"0.2.0", "v0.1.99", true},
		{"0.1.350", "0.1.350", false},
		{"0.1.349", "0.1.350", false},
		{"0.9.9", "1.0.0", false},
		{"0.2.0-rc.1", "0.1.0", false},
		{"0.1.0", "0.1.0-rc.1", false},
		{"latest", "0.1.0", false},
		{"?", "0.1.0", false},
		{"", "0.1.0", false},
		{"0.1.0", "", false},
		{"2", "1", false},
	} {
		if got := Newer(c.a, c.b); got != c.want {
			t.Errorf("Newer(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

func TestReached(t *testing.T) {
	for _, c := range []struct {
		name, asked, before, running string
		want                         bool
	}{
		{"asked version", "0.2.6", "0.2.5", "0.2.6", true},
		{"asked version, v prefix", "v0.2.6", "0.2.5", "0.2.6", true},
		{"ran it before", "0.2.6", "v0.2.6", "0.2.6", false},
		{"before unknown", "0.2.6", "?", "0.2.6", false},
		{"before missing", "0.2.6", "", "0.2.6", false},
		{"newer", "0.1.350", "0.1.349", "0.1.353", true},
		{"newer ran before", "0.1.350", "0.1.353", "0.1.353", true},
		{"newer, before unknown", "0.1.350", "?", "0.1.353", true},
		{"older", "0.1.350", "0.1.349", "0.1.349", false},
		{"nothing asked", "", "0.1.349", "0.1.353", false},
		{"running unknown", "0.1.350", "0.1.349", "?", false},
	} {
		if got := Reached(c.asked, c.before, c.running); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
