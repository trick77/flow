package sessions

import (
	"context"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/opencode"
)

// storedKey is one key in the fake store: its kind, and for an OpenCode provider key the provider it belongs to.
type storedKey struct {
	kind     apitypes.ApiKeyKind
	provider string
}

type keyList []storedKey

func (k keyList) Keys(context.Context) ([]apitypes.ApiKey, error) {
	var out []apitypes.ApiKey
	for _, s := range k {
		out = append(out, apitypes.ApiKey{ID: string(s.kind) + ":" + s.provider, Kind: s.kind, Provider: s.provider})
	}
	return out, nil
}

// The catalog's answer byte for byte, per set of stored credentials (testdata/agents.golden: one line each). After an
// intended change: AGENTS_UPDATE=1 go test ./internal/sessions/ -run TestListAgents_golden
func TestListAgents_golden(t *testing.T) {
	deepseek := storedKey{kind: apitypes.ApiKeyKindOpencodeProvider, provider: "deepseek"}
	xiaomi := storedKey{kind: apitypes.ApiKeyKindOpencodeProvider, provider: "xiaomi"}
	token := storedKey{kind: apitypes.ApiKeyKindClaudeToken}
	var got strings.Builder
	for _, tc := range []struct {
		keys  Keys
		login bool
	}{
		{nil, false},
		{keyList{token}, false},
		{keyList{deepseek}, false},
		{keyList{xiaomi}, false},
		{keyList{token, xiaomi}, false},
		{keyList{token, deepseek, xiaomi, {kind: apitypes.ApiKeyKindAnthropic}}, true},
	} {
		w := httptest.NewRecorder()
		(&API{Keys: tc.keys, ClaudeSignedIn: func(context.Context) bool { return tc.login }}).
			ListAgents(w, httptest.NewRequest("GET", "/api/agents", nil))
		got.WriteString(strings.TrimSuffix(w.Body.String(), "\n") + "\n")
	}
	const golden = "testdata/agents.golden"
	if os.Getenv("AGENTS_UPDATE") != "" {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(golden, []byte(got.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if got.String() != string(want) {
		t.Errorf("catalog:\n%s\nwant:\n%s", got.String(), want)
	}
}

// Every provider of the contract is described, its default model among its models; every OpenCode model names the
// provider whose key runs it.
func TestProviderSpecs(t *testing.T) {
	for _, p := range apitypes.ProviderValues {
		spec, ok := providerSpecs[p]
		if _, listed := spec.model(spec.DefaultModel); !ok || !listed {
			t.Errorf("%s: described %v, default model %q listed %v", p, ok, spec.DefaultModel, listed)
		}
	}
	if len(providerSpecs) != len(apitypes.ProviderValues) {
		t.Errorf("%d providers described, the contract has %d", len(providerSpecs), len(apitypes.ProviderValues))
	}
	for _, m := range providerSpecs[apitypes.ProviderOpencode].Models {
		if m.Via == "" {
			t.Errorf("%s names no provider", m.ID)
		}
	}
	svc := &Service{}
	if !svc.SyncsConfig("claude") || svc.SyncsConfig("opencode") || svc.SyncsConfig("nope") {
		t.Error("the config syncs before a Claude host, and no other")
	}
}

// Every effort an OpenCode model offers, and its default, has a variant the adapter runs it at.
func TestOpencodeEffortsHaveVariants(t *testing.T) {
	for _, m := range providerSpecs[apitypes.ProviderOpencode].Models {
		if len(m.Efforts) == 0 {
			continue
		}
		for _, e := range append([]apitypes.Effort{m.DefaultEffort}, m.Efforts...) {
			if opencode.Variant(m.ID, event.Effort(e)) == "" {
				t.Errorf("%s offers %q, the adapter has no variant for it", m.ID, e)
			}
		}
	}
}
