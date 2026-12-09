package gate

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestNormalize(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"make check", "make check"},
		{"  make   check  ", "make check"},
		{"cd /srv/flow-work/x && make check", "make check"},
		{"cd \"/a b\" && make check", "make check"},
		{"cd backend; go test ./...", "go test ./..."},
		{"cd a && cd b && make check", "make check"},
		{"GOFLAGS=-race CGO_ENABLED=1 go test ./...", "go test ./..."},
		{"cd ui && NODE_ENV='test x' npx vitest run", "npx vitest run"},
		{"make check 2>&1 | tail -50", "make check"},
		{"make check 2>&1 | grep -v ok | tail -n 20", "make check"},
		{"go test ./... |& tee out.log", "go test ./..."},
		{"make check | sort", "make check | sort"},
		// A viewer piping only a part of the command stays.
		{"go test ./... | tail -5 && make lint", "go test ./... | tail -5 && make lint"},
		{"go test ./... | tail -5; make lint", "go test ./... | tail -5; make lint"},
		{"go test ./... | grep FAIL || true", "go test ./... | grep FAIL || true"},
		{"make check | tail -5 &", "make check | tail -5 &"},
		{"make check | tail -5\nmake lint", "make check | tail -5 make lint"},
		{"make a && make check | tail -5", "make a && make check"},
		{"make check | grep 'a;b'", "make check"},
		{"make check | tail -5 2>&1", "make check"},
		{"make check || true", "make check || true"},
		{"echo 'a | tail' ", "echo 'a | tail'"},
		{"echo x >| f", "echo x >| f"},
		{"git push", "git push"},
		{"cd x", "cd x"},
		{"", ""},
		{"FOO=1", "FOO=1"},
		{"FOO=1 && make check", "FOO=1 && make check"},
		{"FOO=1 ; make check", "FOO=1 ; make check"},
		{"X=$(go env GOPATH) make build", "X=$(go env GOPATH) make build"},
		{"X=\"$HOME/a b\" make build", "X=\"$HOME/a b\" make build"},
	} {
		if got := Normalize(c.in); got != c.want {
			t.Errorf("Normalize(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	long := Normalize("echo " + strings.Repeat("ä", 300))
	if len(long) > maxKeyCommand || !utf8.ValidString(long) {
		t.Errorf("capped to %d bytes, valid %v", len(long), utf8.ValidString(long))
	}
	if Key("r", "  ") != "" || Key("flow", "cd x && make check") != "flow:make check" {
		t.Errorf("Key: %q %q", Key("r", "  "), Key("flow", "cd x && make check"))
	}
}
