package supervisor

import (
	"context"
	"log/slog"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

func TestProviderEnv(t *testing.T) {
	for _, tc := range []struct {
		name    string
		keys    map[string]string
		want    string
		skipped []string
	}{
		{
			name: "sorted",
			keys: map[string]string{"OPENROUTER_API_KEY": "r", "ANTHROPIC_AUTH_TOKEN": "a", "DEEPSEEK_API_KEY": "d"},
			want: "ANTHROPIC_AUTH_TOKEN=\"a\"\nDEEPSEEK_API_KEY=\"d\"\nOPENROUTER_API_KEY=\"r\"\n",
		},
		{
			name: "quoted",
			keys: map[string]string{"MISTRAL_API_KEY": `sk-"$ quoted`},
			want: `MISTRAL_API_KEY="sk-\"\$ quoted"` + "\n",
		},
		{
			name: "skipped",
			keys: map[string]string{
				"lower_case": "x", "WITH=EQUALS": "x", "EMPTY_KEY": "",
				"ANTHROPIC_API_KEY": "x", "CLAUDE_CODE_OAUTH_TOKEN": "x", "OPENCODE_PASSWORD": "x", "BACKEND_ADDR": "x",
				"GROQ_API_KEY": "g",
			},
			want: "GROQ_API_KEY=\"g\"\n",
			skipped: []string{"ANTHROPIC_API_KEY", "BACKEND_ADDR", "CLAUDE_CODE_OAUTH_TOKEN", "EMPTY_KEY",
				"OPENCODE_PASSWORD", "WITH=EQUALS", "lower_case"},
		},
		{name: "empty", keys: map[string]string{}},
		{name: "nil"},
	} {
		content, skipped := providerEnv(tc.keys)
		if content != tc.want {
			t.Errorf("%s: content %q, want %q", tc.name, content, tc.want)
		}
		if !slices.Equal(skipped, tc.skipped) {
			t.Errorf("%s: skipped %v, want %v", tc.name, skipped, tc.skipped)
		}
	}
}

// providers.env follows the set flowd holds: rewritten when the set renders something else, removed with the last
// key, untouched when the file already holds what the set renders.
func TestWriteProviders(t *testing.T) {
	s, _, logged := credSupervisor(t)
	ctx := context.Background()
	path := s.p(layout.ProviderEnv)
	const one, two, withheld = "sk-or-one", "sk-ds-one", "sk-never-logged"

	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 1, ProviderKeys: map[string]string{"OPENROUTER_API_KEY": one,
		"DEEPSEEK_API_KEY": two}})
	changed, has, err := s.writeProviders()
	if err != nil || !changed || !has {
		t.Fatalf("first write: changed %v, has %v, err %v", changed, has, err)
	}
	b, err := os.ReadFile(path)
	want := "DEEPSEEK_API_KEY=\"" + two + "\"\nOPENROUTER_API_KEY=\"" + one + "\"\n"
	if err != nil || string(b) != want {
		t.Fatalf("providers.env %q, %v, want %q", b, err, want)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Errorf("providers.env mode %v", fi.Mode())
	}

	// The same keys under a new revision: the file already holds them.
	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 2, ProviderKeys: map[string]string{"DEEPSEEK_API_KEY": two,
		"OPENROUTER_API_KEY": one}})
	if changed, has, err := s.writeProviders(); err != nil || changed || !has {
		t.Errorf("same keys: changed %v, has %v, err %v", changed, has, err)
	}

	// One value replaced.
	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 3, ProviderKeys: map[string]string{"OPENROUTER_API_KEY": "sk-or-new",
		"DEEPSEEK_API_KEY": two}})
	if changed, has, err := s.writeProviders(); err != nil || !changed || !has {
		t.Errorf("other value: changed %v, has %v, err %v", changed, has, err)
	}
	if b, _ := os.ReadFile(path); !strings.Contains(string(b), "sk-or-new") ||
		strings.Contains(string(b), one) {
		t.Errorf("replaced value: %q", b)
	}

	// A name that may not be a provider key never reaches the file; the log names it, and no value of any of these keys.
	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 4, ProviderKeys: map[string]string{"lower_case": withheld,
		"OPENCODE_PASSWORD": withheld, "GROQ_API_KEY": "sk-groq-one"}})
	if changed, has, err := s.writeProviders(); err != nil || !changed || !has {
		t.Errorf("with a skipped name: changed %v, has %v, err %v", changed, has, err)
	}
	if b, _ := os.ReadFile(path); string(b) != "GROQ_API_KEY=\"sk-groq-one\"\n" {
		t.Errorf("with a skipped name: %q", b)
	}
	out := logged.String()
	if !strings.Contains(out, "lower_case") || !strings.Contains(out, "OPENCODE_PASSWORD") {
		t.Errorf("log names no skipped key: %q", out)
	}
	for _, value := range []string{one, two, "sk-or-new", withheld, "sk-groq-one"} {
		if strings.Contains(out, value) {
			t.Errorf("log holds a key's value %q: %q", value, out)
		}
	}

	// No keys left: the file goes, and stays gone.
	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 5})
	if changed, has, err := s.writeProviders(); err != nil || !changed || has {
		t.Errorf("no keys: changed %v, has %v, err %v", changed, has, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("providers.env left: %v", err)
	}
	if changed, has, err := s.writeProviders(); err != nil || changed || has {
		t.Errorf("no keys again: changed %v, has %v, err %v", changed, has, err)
	}
}

// opencode.env holds a password made once and kept: a flowd restarted over the same tmpfs reads the same one, and a
// file no longer in the form flowd writes is replaced.
func TestOpenCodePassword(t *testing.T) {
	s, _, _ := credSupervisor(t)
	root := s.o.Root
	path := s.p(layout.OpenCodeEnv)
	hexOnly := regexp.MustCompile(`^[0-9a-f]{64}$`)

	pw, err := s.openCodePassword()
	if err != nil || !hexOnly.MatchString(pw) {
		t.Fatalf("first call: %q, %v", pw, err)
	}
	b, err := os.ReadFile(path)
	if err != nil || string(b) != "OPENCODE_PASSWORD="+pw+"\n" {
		t.Fatalf("opencode.env %q, %v", b, err)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Errorf("opencode.env mode %v", fi.Mode())
	}
	if again, err := s.openCodePassword(); err != nil || again != pw {
		t.Errorf("second call: %q, %v, want %q", again, err, pw)
	}

	// flowd restarted: a new supervisor over the same tmpfs reads the same password.
	restarted := New(Options{Root: root, Run: ExecRunner{}, Log: slog.New(slog.DiscardHandler)})
	if got, err := restarted.openCodePassword(); err != nil || got != pw {
		t.Errorf("after a restart: %q, %v, want %q", got, err, pw)
	}

	// A file in no form flowd writes (a truncated write, a hand edit) is replaced.
	if err := os.WriteFile(path, []byte("garbage\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := s.openCodePassword()
	if err != nil || !hexOnly.MatchString(got) || got == pw {
		t.Fatalf("after garbage: %q, %v", got, err)
	}
	if b, _ := os.ReadFile(path); string(b) != "OPENCODE_PASSWORD="+got+"\n" {
		t.Errorf("replaced opencode.env %q", b)
	}
}
