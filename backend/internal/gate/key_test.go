package gate

import (
	"slices"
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
		{"npx vitest run > /tmp/v.log 2>&1", "npx vitest run"},
		{"make check >/dev/null 2>/tmp/err", "make check"},
		{"go test ./... &> 'out file'", "go test ./..."},
		{"echo a > f | tail -1", "echo a"},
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
		{"make check 2>&1 | tail -30", []string{"+make check"}},
		{`pkill -f '[v]ite --port 5180'; cd ui && npx vitest run 2>&1 | grep -E "Test Files|FAIL" && cd .. && git commit -q -m "a; b && c"`,
			[]string{"pkill -f '[v]ite --port 5180'", "+npx vitest run", `git commit -q -m "a; b && c"`}},
		{"gofmt -l . ; go vet ./... && go test -race -cover ./... || true",
			[]string{"gofmt -l .", "go vet ./...", "+go test -race -cover ./...", "true"}},
		{"git branch -m a b && git push -q -u origin b 2>&1 | grep -i 'ship: check'",
			[]string{"git branch -m a b", "+git push"}},
		{"(npx vite --port 5180 >/tmp/v.log 2>&1 &); for i in $(seq 50); do curl -s x && break; done",
			[]string{"npx vite --port 5180", "for i in $(seq 50)", "do curl -s x", "break", "done"}},
		{"cat > f.mjs <<'EOF'\nmake check; npx vitest run\nEOF\nmake check", []string{"cat > f.mjs <<'EOF'", "+make check"}},
		{"cat <<-END | wc -l\n\tx && y\n\tEND", []string{"cat <<-END | wc -l"}},
		{"cat <<EOF\nno end && make check", []string{"cat <<EOF", "no end", "+make check"}},
		{"grep -c x <<< 'a && b'", []string{"grep -c x <<< 'a && b'"}},
		{"make check |& tail -20", []string{"+make check"}},
		{"(cd ui && npx vitest run) && git status", []string{"+npx vitest run", "git status"}},
		{"(cd ui && npx vitest run) 2>&1 | tail -3", []string{"+npx vitest run"}},
		{"(a) && (b)", []string{"a", "b"}},
		{"(a) (b)", []string{"(a) (b)"}},
		{"# run the agent's suite\nmake check", []string{"+make check"}},
		{"make check # it's the gate\ngit status", []string{"+make check", "git status"}},
		{"echo a#b && echo $#", []string{"echo a#b", "echo $#"}},
		{"grep -c x <<< 'EOF'\nmake check\nEOF\ngit status", []string{"grep -c x <<< 'EOF'", "+make check", "EOF", "git status"}},
		{"time make check", []string{"+make check"}},
		{"timeout -k 5 900 go test ./... 2>&1 | tail", []string{"+go test ./..."}},
		{"env CI=1 nice -n 5 npx vitest run", []string{"+npx vitest run"}},
		{"git push origin --delete old", []string{"git push origin --delete old"}},
		{"npx vitest --version", []string{"npx vitest --version"}},
		{"cd ui && npm run lint && npx tsc -b && npm --prefix ui test", []string{"npm run lint", "npx tsc -b", "+npm --prefix ui test"}},
		{"cd backend\ngo test ./internal/x/ -run TestY", []string{"go test ./internal/x/ -run TestY"}},
		{"sleep 2 & wait", []string{"sleep 2", "wait"}},
		{"make check 2>&1 > log", []string{"+make check"}},
		{"echo $(make check; true)", []string{"echo $(make check; true)"}},
		{"echo 'a \\' && make check", []string{"echo 'a \\'", "+make check"}},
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
		"git pull":                     false,
		"go test ./...":                true,
		"go test -race ./internal/...": true,
		"go test ./internal/redact/":   false,
		"go vet ./...":                 false,
		"npx vitest run":               true,
		"npx vitest run --bail 3":      true,
		"vitest":                       true,
		"pnpm exec vitest run":         true,
		"npx vitest run src/a.test.ts": false,
		"npm test":                     true,
		"npm run test":                 true,
		"npm --prefix ui test":         true,
		"npm -C ui run test":           true,
		"npm run lint":                 false,
		"npm ci":                       false,
		"make":                         false,
		"npm test -- src/a.test.ts":    false,
		"npm --prefix ui test -- -t x": true,
		"npm exec vitest run":          true,
		"npx --prefix ui vitest run":   true,
		"npx eslint .":                 false,
		"npx vitest run --config vitest.config.ts":   true,
		"npx vitest run --dir src/x --bail 1":        true,
		"npx vitest run --config c.ts src/a.test.ts": false,
	} {
		if got := listed(c); got != want {
			t.Errorf("listed(%q) = %v", c, got)
		}
	}
}

// The journal names a command by program and subcommand, never an argument that may be a secret.
func TestCommandName(t *testing.T) {
	for c, want := range map[string]string{
		"go test -race ./...":          "go test",
		"make check":                   "make check",
		"export GH_TOKEN=ghp_abc123":   "export",
		"GH_TOKEN=ghp_abc123":          "?",
		"mysql -pSECRET db":            "mysql",
		"echo ghp_abc123 | gh auth":    "echo",
		"echo hunter2pass":             "echo",
		"sshpass mysecret ssh host":    "sshpass",
		"curl -H 'Authorization: x' u": "curl",
		"npx vitest run":               "npx vitest",
		"":                             "?",
	} {
		if got := commandName(c); got != want {
			t.Errorf("commandName(%q) = %q, want %q", c, got, want)
		}
	}
}
