// Package harness knows the agent CLIs the sandbox image carries: their ids, the versions this release pins.
package harness

import (
	"strconv"
	"strings"
)

// Harness ids: the inventory's tool names, the API's ids.
const (
	Claude   = "claude"
	OpenCode = "opencode"
)

// Pins are the versions deploy/image/versions.sh puts in the image (CLAUDE_VERSION, OPENCODE_VERSION); TestPins
// fails when they differ.
var Pins = map[string]string{Claude: "2.1.337", OpenCode: "2.4.5"}

// IDs in display order.
var IDs = []string{Claude, OpenCode}

// Older reports whether version v is older than w, both dotted numeric (an optional leading "v", anything after
// the first "-" or "+" ignored). False when either does not parse: an unknown version is never called outdated.
func Older(v, w string) bool {
	a, ok := parse(v)
	if !ok {
		return false
	}
	b, ok := parse(w)
	if !ok {
		return false
	}
	for i := range max(len(a), len(b)) {
		x, y := at(a, i), at(b, i)
		if x != y {
			return x < y
		}
	}
	return false
}

// Outdated reports whether any reported version is older than its pin.
func Outdated(reported map[string]string) bool {
	for id, v := range reported {
		if pin, ok := Pins[id]; ok && Older(v, pin) {
			return true
		}
	}
	return false
}

// parse splits a dotted numeric version; missing parts compare as 0.
func parse(v string) ([]int, bool) {
	v = strings.TrimPrefix(v, "v")
	if i := strings.IndexAny(v, "-+"); i >= 0 {
		v = v[:i]
	}
	if v == "" {
		return nil, false
	}
	parts := strings.Split(v, ".")
	out := make([]int, len(parts))
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return nil, false
		}
		out[i] = n
	}
	return out, true
}

func at(p []int, i int) int {
	if i < len(p) {
		return p[i]
	}
	return 0
}
