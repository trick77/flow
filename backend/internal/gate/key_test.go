package gate

import (
	"slices"
	"strings"
	"testing"
)

func TestNormalize(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"  make   check  ", "make check"},
		{"cd /srv/flow-work/x && make check", "make check"},
		{"GOFLAGS=-race CGO_ENABLED=1 go test ./...", "go test ./..."},
		{"make check 2>&1 | grep -v ok | tail -n 20", "make check"},
		{"make check | sort", "make check | sort"},
		// A viewer piping only a part of the command stays.
		{"go test ./... | tail -5 && make lint", "go test ./... | tail -5 && make lint"},
		{"echo 'a | tail' ", "echo 'a | tail'"},
		{"npx vitest run > /tmp/v.log 2>&1", "npx vitest run"},
	} {
		if got := Normalize(c.in); got != c.want {
			t.Errorf("Normalize(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	if k := Key("r", "git push -q -u origin steps 2>&1 | tail -3"); k != "r:git push" {
		t.Errorf("push key %q", k)
	}
}

// Chains as agents write them, cut into their commands; quotes, subshells, $(…) and heredocs stay whole.
func TestSegments(t *testing.T) {
	for _, c := range []struct {
		in   string
		want []string // keys without the repo; a leading + marks a listed one
	}{
		{`pkill -f '[v]ite --port 5180'; cd ui && npx vitest run 2>&1 | grep -E "Test Files|FAIL" && cd .. && git commit -q -m "a; b && c"`,
			[]string{"pkill -f '[v]ite --port 5180'", "+npx vitest run", `git commit -q -m "a; b && c"`}},
		{"cat > f.mjs <<'EOF'\nmake check; npx vitest run\nEOF\nmake check", []string{"cat > f.mjs <<'EOF'", "+make check"}},
		{"(cd ui && npx vitest run) && git status", []string{"+npx vitest run", "git status"}},
		{"timeout -k 5 900 go test ./... 2>&1 | tail", []string{"+go test ./..."}},
		{"echo $(make check; true)", []string{"echo $(make check; true)"}},
		{"cd x", nil},
	} {
		var got []string
		for _, s := range segments("r", c.in) {
			k := strings.TrimPrefix(s.key, "r:")
			if s.listed {
				k = "+" + k
			}
			got = append(got, k)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("segments(%q)\n got %q\nwant %q", c.in, got, c.want)
		}
	}
}

func TestListed(t *testing.T) {
	for c, want := range map[string]bool{
		"make check":                   true,
		"make lint":                    false,
		"git push":                     true,
		"go test -race ./internal/...": true,
		"go test ./internal/redact/":   false,
		"npx vitest run":               true,
		"npx vitest run src/a.test.ts": false,
		"npm --prefix ui test":         true,
		"npm test -- src/a.test.ts":    false,
	} {
		if got := listed(c); got != want {
			t.Errorf("listed(%q) = %v", c, got)
		}
	}
}

// The journal names a command by program and subcommand, never an argument that may be a secret.
func TestCommandName(t *testing.T) {
	for c, want := range map[string]string{
		"go test -race ./...":        "go test",
		"export GH_TOKEN=ghp_abc123": "export",
		"GH_TOKEN=ghp_abc123":        "?",
		"mysql -pSECRET db":          "mysql",
		"echo hunter2pass":           "echo",
	} {
		if got := commandName(c); got != want {
			t.Errorf("commandName(%q) = %q, want %q", c, got, want)
		}
	}
}
